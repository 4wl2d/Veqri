package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	idleFor    = 10 * time.Minute       // an unused session stays open this long
	saveEvery  = 300 * time.Millisecond // progress reaches the database this often
	stopWithin = 10 * time.Second       // an agent that ignores a stop is closed
	busyPause  = time.Second            // before offering a text to a busy agent again
	// settleFor is how long the end of a turn is doubted after a follow-up was
	// added to it: the agent may have taken the text as the next turn.
	settleFor = 3 * time.Second
)

// worker holds the open session of one task. Only its own goroutine changes the
// task while the session is open; others leave a mark in one of the channels.
type worker struct {
	s      *Service
	task   proto.Task // as it was when the worker was made, State is kept current
	thread string
	dir    string

	poke  chan struct{} // there may be a new text or an answered question
	stop  chan struct{} // the owner cancelled the task
	leave chan struct{} // another task waits for the folder
	sent  chan delivery // the result of session.Send
	quiet chan struct{} // session.Interrupt has returned

	session agent.Session // written with Service.mu held

	busy     bool // the task is running or waiting
	turn     bool // the agent has confirmed that a turn is going on
	sending  bool // session.Send has not returned yet
	joining  bool // that Send began during a turn
	joined   bool // a follow-up was added to this turn
	refused  bool // the agent takes no text before the end of the turn
	stopping bool // the owner cancelled, the agent has not stopped yet
	hushing  bool // session.Interrupt has not returned yet
	fresh    bool // the conversation is new although the task is not
	over     *ending

	activity string
	entries  []*entry          // not saved yet
	partial  *entry            // the message the agent is writing
	message  string            // the last whole message of the turn
	requests map[string]string // the agent's request ids and ours

	save, settle, retry, force, idle <-chan time.Time
}

type entry struct {
	seq  int64 // 0 until it is stored
	at   time.Time
	kind proto.LogKind
	text string
}

type delivery struct {
	ids []string
	err error
}

// ending is how a turn ended.
type ending struct {
	state proto.TaskState
	text  string // the result or the error
}

func newWorker(s *Service) *worker {
	return &worker{
		s:        s,
		poke:     make(chan struct{}, 1),
		stop:     make(chan struct{}, 1),
		leave:    make(chan struct{}, 1),
		sent:     make(chan delivery, 1),
		quiet:    make(chan struct{}, 1),
		requests: map[string]string{},
	}
}

func drain(c chan struct{}) {
	select {
	case <-c:
	default:
	}
}

func (w *worker) run(ctx context.Context) {
	defer w.s.release(w)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !w.open(ctx, cancel) {
		return
	}
	defer func() {
		go func() { // a session may wait for its last events to be read
			for range w.session.Events() {
			}
		}()
		if err := w.session.Close(); err != nil {
			w.s.log.Warn("cannot close a session", "agent", w.task.Agent, "error", err)
		}
	}()
	w.deliver(ctx)
	for w.step(ctx) {
	}
}

// open starts the session. It reports false when there is nothing to work with.
func (w *worker) open(ctx context.Context, cancel func()) bool {
	provider := w.s.provider(w.task.Agent)
	if provider == nil {
		w.end(ctx, proto.TaskFailed, w.s.say("Этого агента больше нет.", "This agent is gone."))
		return false
	}
	if _, err := w.s.projects.Dir(ctx, w.task.ProjectID); err != nil {
		if ctx.Err() == nil {
			w.end(ctx, proto.TaskFailed, w.explain(err))
		}
		return false
	}
	type opened struct {
		session agent.Session
		err     error
	}
	result := make(chan opened, 1)
	resume := w.thread
	go func() {
		session, err := provider.Open(ctx, agent.Options{Dir: w.dir, Resume: resume})
		if errors.Is(err, agent.ErrGone) && resume != "" {
			resume = ""
			session, err = provider.Open(ctx, agent.Options{Dir: w.dir})
		}
		result <- opened{session, err}
	}()
	var o opened
	select {
	case o = <-result:
	case <-w.stop:
		cancel()
		if o = <-result; o.session != nil {
			_ = o.session.Close()
		}
		return false
	}
	if o.err != nil {
		if ctx.Err() == nil { // else the core is shutting down and the task keeps its place
			w.fail(ctx, o.err)
		}
		return false
	}
	w.fresh = resume == ""
	w.s.mu.Lock()
	w.session, w.idle = o.session, time.After(idleFor)
	drain(w.stop) // nothing was sent yet, so Cancel has done all there is to do
	w.s.mu.Unlock()
	return true
}

func (w *worker) explain(err error) string {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Message
	}
	return err.Error()
}

// step waits for the next thing to happen. It reports false when the session is
// to be closed.
func (w *worker) step(ctx context.Context) bool {
	select {
	case <-ctx.Done():
	case event, ok := <-w.session.Events():
		if ctx.Err() != nil {
			break
		}
		if !ok {
			switch {
			case w.over != nil:
				w.finish(ctx)
			case w.stopping:
				w.end(ctx, proto.TaskCancelled, "")
			case w.busy:
				w.fail(ctx, errors.New(w.s.say("Агент неожиданно закрылся.", "The agent closed unexpectedly.")))
			}
			return false
		}
		w.handle(ctx, event)
	case result := <-w.sent:
		if ctx.Err() == nil {
			return w.delivered(ctx, result)
		}
	case <-w.poke:
		w.flush(ctx)
		w.deliver(ctx)
	case <-w.stop:
		w.interrupt(ctx)
	case <-w.quiet:
		w.hushing = false
		w.deliver(ctx)
	case <-w.force:
		w.end(ctx, proto.TaskCancelled, "")
		return false
	case <-w.leave:
		return w.busy
	case <-w.idle:
		return w.busy
	case <-w.save:
		w.flush(ctx)
	case <-w.settle:
		w.finish(ctx)
		w.deliver(ctx)
	case <-w.retry:
		w.retry, w.refused = nil, false
		w.deliver(ctx)
	}
	if ctx.Err() != nil {
		// The next run of the core finds the task running and calls it interrupted.
		w.flush(ctx)
		return false
	}
	return true
}

// deliver offers the texts that wait in the inbox to the agent. They are marked
// as sent first: a crash may lose them, see remind, but never repeats them.
func (w *worker) deliver(ctx context.Context) {
	// What is sent before a stop has gone through would be stopped too.
	if w.sending || w.refused || w.stopping || w.hushing || len(w.stop) > 0 || ctx.Err() != nil {
		return
	}
	text, taken, err := w.take(ctx)
	if err != nil {
		w.s.log.Error("cannot read the inbox", "task", w.task.ID, "error", err)
		w.refused, w.retry = true, time.After(retryAfter)
		return
	}
	if len(taken) == 0 {
		return
	}
	if !w.busy {
		w.busy, w.idle, w.message, w.activity = true, nil, "", w.s.activity("", "")
		w.moved(proto.TaskRunning)
		w.dirty()
	}
	if !w.turn {
		w.over, w.settle = nil, nil // the last turn is really over: this text begins the next
	}
	w.sending, w.joining = true, w.turn
	go func() { w.sent <- delivery{taken, w.session.Send(ctx, text)} }()
}

// take marks the waiting texts as sent and returns them as one. A cancelled task
// keeps its texts until the owner goes on with it.
func (w *worker) take(ctx context.Context) (text string, taken []string, err error) {
	ctx = context.WithoutCancel(ctx)
	var parts []string
	err = w.s.store.Tx(ctx, func(tx *sql.Tx) error {
		if w.fresh {
			recap, err := w.recap(ctx, tx)
			if err != nil {
				return err
			}
			if recap != "" {
				parts = append(parts, recap)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, text FROM task_inbox WHERE task_id = ? AND sent_at IS NULL
AND EXISTS (SELECT 1 FROM tasks WHERE id = task_id AND `+active+`) ORDER BY rowid`, w.task.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, part string
			if err := rows.Scan(&id, &part); err != nil {
				return err
			}
			taken, parts = append(taken, id), append(parts, part)
		}
		if err := rows.Err(); err != nil || len(taken) == 0 {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE task_inbox SET sent_at = ? WHERE task_id = ? AND sent_at IS NULL",
			store.Millis(time.Now()), w.task.ID); err != nil || w.busy {
			return err
		}
		return reopen(ctx, tx, w.task.ID)
	})
	return strings.Join(parts, "\n\n"), taken, err
}

// recap tells a new conversation what happened in the lost one.
func (w *worker) recap(ctx context.Context, tx *sql.Tx) (string, error) {
	asked, n, err := sentTexts(ctx, tx, w.task.ID)
	if err != nil || n == 0 {
		return "", err
	}
	recap := w.s.say("Прежний разговор об этой задаче не сохранился. Раньше я просил:",
		"The earlier conversation about this task is lost. I had asked:") + "\n" + asked
	var last string
	err = tx.QueryRowContext(ctx, "SELECT text FROM task_log WHERE task_id = ? AND kind = 'agent' ORDER BY seq DESC LIMIT 1", w.task.ID).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if last != "" {
		recap += "\n\n" + w.s.say("Последнее, что ты ответил:", "Your last answer was:") + "\n" + last
	}
	return recap + "\n\n" + w.s.say("Посмотри, что уже сделано в папке. Теперь:", "See what is already done in the folder. Now:"), nil
}

func reopen(ctx context.Context, tx *sql.Tx, taskID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET state = 'running', activity = '', result = '', error = '', ended_at = NULL,
dismissed_at = NULL, updated_at = ? WHERE id = ?`, store.Millis(time.Now()), taskID)
	return err
}

// delivered handles the result of session.Send.
func (w *worker) delivered(ctx context.Context, result delivery) bool {
	w.sending = false
	switch {
	case result.err == nil:
		w.fresh = false
		w.keepThread(ctx)
		w.joined = w.joined || w.joining
		w.turn = w.over == nil
	case w.stopping:
		// The owner does not want it any more.
	case errors.Is(result.err, agent.ErrBusy):
		if err := w.giveBack(ctx, result.ids); err != nil {
			w.s.log.Error("cannot keep a follow-up", "task", w.task.ID, "error", err)
		}
		if w.over == nil {
			w.refused = true
			if !w.joining { // the agent is busy with something of its own
				w.retry = time.After(busyPause)
			}
		}
	case w.joining:
		w.s.log.Warn("the agent did not take a follow-up", "task", w.task.ID, "error", result.err)
		w.note(proto.LogNote, w.s.say("Агент не принял последнее сообщение. Повторите его позже.",
			"The agent did not take the last message. Repeat it later."))
	case w.over == nil:
		w.fail(ctx, result.err)
		return false
	}
	if w.over != nil {
		w.settleOrFinish(ctx)
	} else if w.stopping {
		w.hush(ctx)
	}
	return true
}

// keepThread stores the conversation for later. One that has not taken any text
// is not worth resuming: the agent would not know what the task is.
func (w *worker) keepThread(ctx context.Context) {
	if w.thread == "" || w.fresh {
		return
	}
	if _, err := w.s.store.DB().ExecContext(context.WithoutCancel(ctx), "UPDATE tasks SET thread = ? WHERE id = ?", w.thread, w.task.ID); err != nil {
		w.s.log.Error("cannot store a thread", "task", w.task.ID, "error", err)
	}
}

func (w *worker) giveBack(ctx context.Context, taken []string) error {
	ctx = context.WithoutCancel(ctx)
	return w.s.store.Tx(ctx, func(tx *sql.Tx) error {
		for _, id := range taken {
			if _, err := tx.ExecContext(ctx, "UPDATE task_inbox SET sent_at = NULL WHERE id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
}

// interrupt asks the agent to stop and gives it a little time.
func (w *worker) interrupt(ctx context.Context) {
	if !w.busy || w.stopping {
		return
	}
	w.stopping = true
	w.force = time.After(stopWithin)
	w.activity = w.s.say("Останавливаю", "Stopping")
	if _, err := w.s.store.DB().ExecContext(context.WithoutCancel(ctx),
		"UPDATE task_requests SET closed_at = ? WHERE task_id = ? AND closed_at IS NULL", store.Millis(time.Now()), w.task.ID); err != nil {
		w.s.log.Error("cannot close the questions of a task", "task", w.task.ID, "error", err)
	}
	w.flush(ctx)
	if !w.sending { // else there may be no turn to stop yet
		w.hush(ctx)
	}
}

func (w *worker) hush(ctx context.Context) {
	w.hushing = true
	go func() {
		defer signal(w.quiet)
		ctx, cancel := context.WithTimeout(ctx, stopWithin)
		defer cancel()
		if err := w.session.Interrupt(ctx); err != nil && ctx.Err() == nil {
			w.s.log.Warn("cannot interrupt the agent", "task", w.task.ID, "error", err)
		}
	}()
}

func (w *worker) handle(ctx context.Context, event agent.Event) {
	switch event.Kind {
	case agent.EventThread:
		w.thread = event.Text
		w.keepThread(ctx)
	case agent.EventActivity:
		w.alive(ctx)
		w.act(w.s.activity(event.Log, event.Text))
	case agent.EventTool:
		w.alive(ctx)
		w.act(w.s.say("Использует ", "Uses ") + shorten(oneLine(event.Text), 60))
	case agent.EventLog:
		if w.settle != nil { // a step may end late, so this proves no new turn
			w.settle = time.After(settleFor)
		}
		w.note(event.Log, event.Text)
	case agent.EventDelta:
		w.alive(ctx)
		w.write(event.Text)
	case agent.EventMessage:
		w.alive(ctx)
		w.message = event.Text
		if w.partial == nil {
			w.note(proto.LogAgent, event.Text)
			return
		}
		w.partial.text = shorten(event.Text, longestEntry)
		w.keep(w.partial)
		w.partial = nil
	case agent.EventRequest:
		w.alive(ctx)
		w.ask(ctx, event.Request)
	case agent.EventWithdraw:
		if _, err := w.s.store.DB().ExecContext(context.WithoutCancel(ctx),
			"UPDATE task_requests SET closed_at = ? WHERE id = ? AND closed_at IS NULL", store.Millis(time.Now()), w.requests[event.Text]); err != nil {
			w.s.log.Error("cannot close a question", "task", w.task.ID, "error", err)
		}
		delete(w.requests, event.Text)
		w.flush(ctx)
	case agent.EventDone:
		text := event.Text
		if text == "" {
			text = w.message
		}
		w.ended(ctx, ending{proto.TaskDone, text})
	case agent.EventStopped:
		w.ended(ctx, ending{state: proto.TaskCancelled})
	case agent.EventFailed:
		w.ended(ctx, ending{proto.TaskFailed, event.Text})
	}
}

// alive notes that the agent is at work. It may begin a turn by itself,
// for example when a command it left in the background has finished.
func (w *worker) alive(ctx context.Context) {
	if w.busy {
		w.turn, w.over, w.settle = true, nil, nil
		return
	}
	if w.task.State != proto.TaskDone {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := w.s.store.Tx(ctx, func(tx *sql.Tx) error { return reopen(ctx, tx, w.task.ID) }); err != nil {
		w.s.log.Error("cannot reopen a task", "task", w.task.ID, "error", err)
		return
	}
	w.busy, w.turn, w.idle = true, true, nil
	w.moved(proto.TaskRunning)
}

func (w *worker) act(activity string) {
	if w.busy && !w.stopping {
		w.activity = activity
		w.dirty()
	}
}

// note adds a finished step to the log.
func (w *worker) note(kind proto.LogKind, text string) {
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	if kind == "" {
		kind = proto.LogNote
	}
	w.keep(&entry{at: time.Now(), kind: kind, text: shorten(text, longestEntry)})
}

// write shows the answer while it grows.
func (w *worker) write(delta string) {
	if w.partial == nil {
		if strings.TrimSpace(delta) == "" {
			return
		}
		w.partial = &entry{at: time.Now(), kind: proto.LogAgent}
		w.act(w.s.activity(proto.LogAgent, ""))
	}
	if utf8.RuneCountInString(w.partial.text) < longestEntry {
		w.partial.text += delta
		if text := []rune(w.partial.text); len(text) > longestEntry {
			w.partial.text = string(text[:longestEntry])
		}
		w.keep(w.partial)
	}
}

func (w *worker) keep(e *entry) {
	if !slices.Contains(w.entries, e) {
		w.entries = append(w.entries, e)
	}
	w.dirty()
}

func (w *worker) dirty() {
	if w.save == nil {
		w.save = time.After(saveEvery)
	}
}

// ask stores a question of the agent and shows it.
func (w *worker) ask(ctx context.Context, request *proto.AgentRequest) {
	if request == nil || !w.busy || w.stopping || w.requests[request.ID] != "" {
		return
	}
	body, err := json.Marshal(request)
	if err == nil {
		id := ids.New()
		w.requests[request.ID] = id
		_, err = w.s.store.DB().ExecContext(context.WithoutCancel(ctx),
			"INSERT INTO task_requests(id, task_id, body, created_at) VALUES (?, ?, ?, ?)",
			id, w.task.ID, string(body), store.Millis(time.Now()))
	}
	if err != nil {
		w.s.log.Error("cannot store a question", "task", w.task.ID, "error", err)
		return
	}
	w.flush(ctx)
	text := request.Detail
	if text == "" && len(request.Questions) > 0 {
		text = request.Questions[0].Text
	}
	w.s.alert(ctx, w.task, text)
}

// flush writes the progress of the task. A task waits while a question is open.
func (w *worker) flush(ctx context.Context) {
	w.save = nil
	state := w.task.State
	err := w.store(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if !w.busy {
			return nil
		}
		return tx.QueryRowContext(ctx, `UPDATE tasks SET updated_at = ?,
state = CASE WHEN `+waiting+` THEN 'waiting' ELSE 'running' END,
activity = CASE WHEN `+waiting+` THEN ? ELSE ? END WHERE id = ? RETURNING state`, store.Millis(time.Now()),
			w.s.say("Ждёт вашего ответа", "Waits for your answer"), w.activity, w.task.ID).Scan(&state)
	})
	if err != nil {
		w.s.log.Error("cannot save the progress of a task", "task", w.task.ID, "error", err)
		w.dirty()
		return
	}
	if state != w.task.State {
		w.moved(state)
		return
	}
	w.s.bus.Changed("task:" + w.task.ID)
	w.s.bus.Changed("tasks")
}

// store writes the new log entries together with more. It finishes also when ctx
// has ended, so that nothing is lost on the way out.
func (w *worker) store(ctx context.Context, more func(context.Context, *sql.Tx) error) error {
	ctx = context.WithoutCancel(ctx)
	var added []*entry
	err := w.s.store.Tx(ctx, func(tx *sql.Tx) error {
		for _, e := range w.entries {
			if e.seq == 0 {
				added = append(added, e)
			}
			if err := writeLog(ctx, tx, w.task.ID, e); err != nil {
				return err
			}
		}
		return more(ctx, tx)
	})
	if err != nil {
		for _, e := range added {
			e.seq = 0
		}
		return err
	}
	w.entries = nil
	return nil
}

// writeLog stores an entry, or its new text, and drops the oldest ones.
func writeLog(ctx context.Context, tx *sql.Tx, taskID string, e *entry) error {
	if e.seq != 0 {
		_, err := tx.ExecContext(ctx, "UPDATE task_log SET text = ? WHERE task_id = ? AND seq = ?", e.text, taskID, e.seq)
		return err
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO task_log(task_id, seq, at, kind, text)
SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ? FROM task_log WHERE task_id = ? RETURNING seq`,
		taskID, store.Millis(e.at), e.kind, e.text, taskID).Scan(&e.seq); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM task_log WHERE task_id = ? AND seq <= ?", taskID, e.seq-keepLog)
	return err
}

// ended handles the end of a turn.
func (w *worker) ended(ctx context.Context, how ending) {
	if !w.busy && (w.task.State != proto.TaskDone || how.state != proto.TaskDone || how.text == "") {
		return // nothing new about a task that has ended
	}
	if w.stopping && how.state == proto.TaskFailed {
		how = ending{state: proto.TaskCancelled} // that is how some turns end when interrupted
	}
	w.turn, w.refused, w.retry, w.partial = false, false, nil, nil
	w.over = &how
	if !w.sending { // else delivered comes back to it
		w.settleOrFinish(ctx)
	}
}

func (w *worker) settleOrFinish(ctx context.Context) {
	joined := w.joined
	w.joined = false
	if joined && w.over.state == proto.TaskDone && !w.stopping {
		w.settle = time.After(settleFor)
		return
	}
	w.finish(ctx)
	w.deliver(ctx)
}

func (w *worker) finish(ctx context.Context) {
	how := *w.over
	if how.state == proto.TaskFailed {
		w.fail(ctx, errors.New(how.text))
		return
	}
	w.end(ctx, how.state, how.text)
}

// fail ends the task with an error and tells what to do about it.
func (w *worker) fail(ctx context.Context, reason error) {
	text := shorten(oneLine(reason.Error()), 400)
	if errors.Is(reason, agent.ErrInUse) {
		text = w.s.say("Эта задача открыта в приложении Codex. Закройте её там.", "This task is open in the Codex app. Close it there.")
	} else if p := w.s.provider(w.task.Agent); p != nil {
		if err := w.s.check(ctx, p); err != nil && ctx.Err() == nil {
			text = w.s.problem(p, err)
		}
	}
	w.end(ctx, proto.TaskFailed, strings.TrimSpace(text+"\n"+
		w.s.say("Скажите «продолжай», чтобы попробовать ещё раз.", "Say “go on” to try again.")))
}

// end stores how the task ended. Nobody would come back to this, so it goes on
// until there is room on the disk again.
func (w *worker) end(ctx context.Context, state proto.TaskState, text string) {
	for {
		stored, err := w.conclude(ctx, state, text)
		if err == nil {
			state = stored
			break
		}
		w.s.log.Error("cannot store the end of a task", "task", w.task.ID, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryAfter):
		}
	}
	w.busy, w.turn, w.stopping, w.over, w.message = false, false, false, nil, ""
	w.save, w.settle, w.force, w.idle = nil, nil, nil, time.After(idleFor)
	clear(w.requests)
	w.moved(state)
	if state == proto.TaskDone || state == proto.TaskFailed {
		if text == "" {
			text = w.task.Title
		}
		w.s.alert(ctx, w.task, text)
	}
	w.s.moveQueue()
}

// conclude returns the state that was stored. When a text of the owner has come
// meanwhile, the task goes on instead of ending.
func (w *worker) conclude(ctx context.Context, state proto.TaskState, text string) (proto.TaskState, error) {
	result, failure := text, ""
	if state == proto.TaskFailed {
		result, failure = "", text
	}
	w.s.mu.Lock() // see Cancel
	defer w.s.mu.Unlock()
	err := w.store(ctx, func(ctx context.Context, tx *sql.Tx) error {
		now := store.Millis(time.Now())
		if _, err := tx.ExecContext(ctx, "UPDATE task_requests SET closed_at = ? WHERE task_id = ? AND closed_at IS NULL", now, w.task.ID); err != nil {
			return err
		}
		if state != proto.TaskFailed {
			var more bool
			if err := tx.QueryRowContext(ctx, `SELECT MIN(sent_at IS NOT NULL) = 0 AND MAX(sent_at IS NOT NULL) = 1
FROM task_inbox WHERE task_id = ?`, w.task.ID).Scan(&more); err != nil {
				return err
			}
			if more {
				state = proto.TaskQueued
			}
		} else if w.busy { // it broke in the middle
			if err := w.s.remind(ctx, tx, w.task.ID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET state = ?, activity = '', result = ?, error = ?,
ended_at = CASE WHEN ? = 'queued' THEN NULL ELSE ? END, updated_at = ? WHERE id = ?`,
			state, result, failure, state, now, now, w.task.ID)
		return err
	})
	if err == nil {
		drain(w.stop) // it was meant for this turn
	}
	return state, err
}

// moved notes a new state and tells the clients.
func (w *worker) moved(state proto.TaskState) {
	w.task.State = state
	if state == proto.TaskRunning || state == proto.TaskCancelled {
		w.s.recallAlert(w.task.ID) // the question is closed
	}
	w.s.changed(w.task.ID)
}
