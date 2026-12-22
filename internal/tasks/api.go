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
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	longestText  = 64 << 10 // bytes
	keepLog      = 400      // entries of one task
	shownLog     = 60
	longestEntry = 2000 // characters
	shownResult  = 4000 // characters
	resultPage   = 16 << 10
	recentTasks  = 20
	answerWithin = 15 * time.Second
)

func (s *Service) register() {
	s.bus.Topic("tasks", func(ctx context.Context, _ string) (any, error) {
		tasks, err := s.List(ctx)
		return proto.Tasks{Tasks: tasks}, err
	})
	s.bus.Topic("task:", func(ctx context.Context, name string) (any, error) {
		detail, err := s.Detail(ctx, strings.TrimPrefix(name, "task:"))
		if err == nil {
			s.look(detail.Task)
		}
		return detail, err
	})
	s.bus.Topic("projects", func(ctx context.Context, _ string) (any, error) {
		projects, err := s.projects.List(ctx)
		return proto.Projects{Projects: projects, Agents: s.Agents(ctx)}, err
	})
	s.settings.OnChange(func(proto.Settings) { s.bus.Changed("projects") }) // in another language

	once := s.bus.HandleOnce
	handle(s, once, "tasks.start", func(ctx context.Context, body proto.TaskStart) (any, error) {
		id, err := s.Start(ctx, body)
		return proto.TaskID{TaskID: id}, err
	})
	handle(s, once, "tasks.follow", func(ctx context.Context, body proto.TaskFollow) (any, error) {
		return proto.TaskID{TaskID: body.TaskID}, s.Follow(ctx, body)
	})
	handle(s, once, "tasks.answer", func(ctx context.Context, body proto.TaskAnswer) (any, error) {
		return struct{}{}, s.Answer(ctx, body)
	})
	handle(s, once, "tasks.cancel", func(ctx context.Context, body proto.TaskID) (any, error) {
		return struct{}{}, s.Cancel(ctx, body.TaskID)
	})
	handle(s, once, "tasks.dismiss", func(ctx context.Context, body proto.TaskID) (any, error) {
		return struct{}{}, s.dismiss(ctx, body.TaskID)
	})
	handle(s, s.bus.Handle, "tasks.result", func(ctx context.Context, body proto.TaskResultPage) (any, error) {
		return s.result(ctx, body)
	})
}

func handle[T any](s *Service, on func(string, core.Handler), op string, do func(context.Context, T) (any, error)) {
	on(op, func(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
		var value T
		if json.Unmarshal(body, &value) != nil {
			return nil, s.fail(proto.BadRequest, "Запрос непонятен.", "The request is not clear.")
		}
		return do(ctx, value)
	})
}

func origin(ctx context.Context) string {
	if id := core.Origin(ctx); id != "" {
		return id
	}
	return ids.New()
}

func (s *Service) checkText(text string) (string, error) {
	text = strings.TrimSpace(strings.ToValidUTF8(text, ""))
	switch {
	case text == "":
		return "", s.fail(proto.BadRequest, "Скажите, что сделать.", "Say what to do.")
	case len(text) > longestText:
		return "", s.fail(proto.BadRequest, "Текст слишком длинный. Сократите его.", "The text is too long. Make it shorter.")
	}
	return text, nil
}

func (s *Service) unknown() error {
	return s.fail(proto.NotFound, "Такой задачи нет.", "There is no such task.")
}

// Start implements core.Tasks. The task is stored when it returns; the same
// Origin(ctx) returns the same task.
func (s *Service) Start(ctx context.Context, start proto.TaskStart) (string, error) {
	from := origin(ctx)
	var id string
	err := s.store.DB().QueryRowContext(ctx, "SELECT id FROM tasks WHERE origin = ?", from).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	text, err := s.checkText(start.Text)
	if err != nil {
		return "", err
	}
	if s.provider(start.Agent) == nil {
		return "", s.fail(proto.BadRequest, "Такого агента нет.", "There is no such agent.")
	}
	if _, err := s.projects.Dir(ctx, start.ProjectID); err != nil {
		return "", err
	}
	var labels []string
	for _, p := range s.agents {
		labels = append(labels, p.Label())
	}
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		found, err := listProjects(ctx, tx, "id = ? AND removed_at IS NULL", start.ProjectID)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return s.projects.unknown()
		}
		now := store.Millis(time.Now())
		result, err := tx.ExecContext(ctx, `INSERT INTO tasks(id, origin, agent, project_id, title, state, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, 'queued', ?, ?) ON CONFLICT(origin) DO NOTHING`,
			ids.New(), from, start.Agent, start.ProjectID, titleOf(text, found[0], labels), now, now)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT id FROM tasks WHERE origin = ?", from).Scan(&id); err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n == 0 {
			return err // the same request came twice at once
		}
		_, err = receive(ctx, tx, id, from, text)
		return err
	})
	if err != nil {
		return "", err
	}
	s.changed(id)
	s.bus.Changed("projects")
	s.moveQueue()
	return id, nil
}

// receive puts the owner's text into the inbox and the log of a task. It reports
// false for a text that is already there.
func receive(ctx context.Context, tx *sql.Tx, taskID, from, text string) (bool, error) {
	now := time.Now()
	result, err := tx.ExecContext(ctx, `INSERT INTO task_inbox(id, task_id, origin, text, created_at)
VALUES (?, ?, ?, ?, ?) ON CONFLICT(origin) DO NOTHING`, ids.New(), taskID, from, text, store.Millis(now))
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE projects SET used_at = ? WHERE id = (SELECT project_id FROM tasks WHERE id = ?)",
		store.Millis(now), taskID); err != nil {
		return false, err
	}
	return true, writeLog(ctx, tx, taskID, &entry{at: now, kind: proto.LogYou, text: shorten(text, longestEntry)})
}

// Follow implements core.Tasks. It steers a running task and continues an ended
// one in the same conversation.
func (s *Service) Follow(ctx context.Context, follow proto.TaskFollow) error {
	text, err := s.checkText(follow.Text)
	if err != nil {
		return err
	}
	from := origin(ctx)
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		var removed bool
		err := tx.QueryRowContext(ctx, `SELECT p.removed_at IS NOT NULL FROM tasks t JOIN projects p ON p.id = t.project_id
WHERE t.id = ?`, follow.TaskID).Scan(&removed)
		if errors.Is(err, sql.ErrNoRows) {
			return s.unknown()
		}
		if err != nil {
			return err
		}
		if removed {
			return s.fail(proto.NotFound, "Проекта этой задачи больше нет в списке.", "The project of this task is not on the list any more.")
		}
		fresh, err := receive(ctx, tx, follow.TaskID, from, text)
		if err != nil || !fresh {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET state = 'queued', activity = '', result = '', error = '', ended_at = NULL,
dismissed_at = NULL, updated_at = ? WHERE id = ? AND NOT `+active, store.Millis(time.Now()), follow.TaskID)
		return err
	})
	if err != nil {
		return err
	}
	s.changed(follow.TaskID)
	s.bus.Changed("projects")
	s.moveQueue()
	if w, _ := s.session(follow.TaskID); w != nil {
		signal(w.poke)
	}
	return nil
}

// Answer implements core.Tasks. The first answer counts, a second one is expired.
func (s *Service) Answer(ctx context.Context, answer proto.TaskAnswer) error {
	expired := s.fail(proto.Expired, "На этот вопрос уже ответили, или задача закончилась.",
		"This question was answered already, or the task has ended.")
	var taskID string
	var request proto.AgentRequest
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		var body string
		var closed sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT task_id, body, closed_at FROM task_requests WHERE id = ?", answer.RequestID).
			Scan(&taskID, &body, &closed)
		if errors.Is(err, sql.ErrNoRows) {
			return s.fail(proto.NotFound, "Такого вопроса нет.", "There is no such question.")
		}
		if err != nil {
			return err
		}
		if closed.Valid {
			return expired
		}
		if err := json.Unmarshal([]byte(body), &request); err != nil {
			return err
		}
		if !fits(request, answer) {
			return s.fail(proto.BadRequest, "Такой ответ не подходит. Ответьте на каждый вопрос.",
				"This answer does not fit. Answer every question.")
		}
		if answer.Choice == agent.ChoiceStop {
			if err := dropUnsent(ctx, tx, taskID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE task_requests SET closed_at = ?, choice = ? WHERE id = ?",
			store.Millis(time.Now()), answer.Choice, answer.RequestID)
		return err
	})
	if err != nil {
		return err
	}
	w, session := s.session(taskID)
	if session == nil {
		return expired
	}
	defer signal(w.poke)
	// The answer is stored as given, so the agent gets it even if the glasses go
	// away in the middle.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerWithin)
	defer cancel()
	err = session.Answer(ctx, request.ID, answer.Choice, answer.Answers)
	if err == nil {
		return nil
	}
	s.log.Warn("the agent did not take an answer", "task", taskID, "error", err)
	if errors.Is(err, agent.ErrNotOpen) {
		return expired
	}
	// The agent still waits, so the question comes back.
	if _, err := s.store.DB().ExecContext(context.WithoutCancel(ctx), `UPDATE task_requests SET closed_at = NULL, choice = NULL
WHERE id = ? AND EXISTS (SELECT 1 FROM tasks WHERE id = task_id AND `+active+")", answer.RequestID); err != nil {
		s.log.Error("cannot reopen a question", "task", taskID, "error", err)
	}
	return s.fail(proto.Unavailable, "Агент не принял ответ. Попробуйте ещё раз.", "The agent did not take the answer. Try again.")
}

// fits reports whether the agent offered this choice and, for a question, whether
// every part of it is answered.
func fits(request proto.AgentRequest, answer proto.TaskAnswer) bool {
	if !slices.ContainsFunc(request.Choices, func(c proto.RequestChoice) bool { return c.Key == answer.Choice }) {
		return false
	}
	if answer.Choice != agent.ChoiceAnswer {
		return true
	}
	if len(answer.Answers) != len(request.Questions) {
		return false
	}
	for _, question := range request.Questions {
		at := slices.IndexFunc(answer.Answers, func(a proto.QuestionAnswer) bool { return a.ID == question.ID })
		if at < 0 {
			return false
		}
		given := answer.Answers[at]
		free := strings.TrimSpace(given.Text) != ""
		if free && !question.Free || len(given.Options) > 1 && !question.Multi || !free && len(given.Options) == 0 {
			return false
		}
		for _, key := range given.Options {
			if !slices.ContainsFunc(question.Options, func(o proto.QuestionOption) bool { return o.Key == key }) {
				return false
			}
		}
	}
	return true
}

// dropUnsent forgets follow-ups that wait for a busy agent when the owner stops
// it. The text that began the task stays: without it a continuation means nothing.
func dropUnsent(ctx context.Context, tx *sql.Tx, taskID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE task_inbox SET sent_at = ? WHERE task_id = ? AND sent_at IS NULL
AND EXISTS (SELECT 1 FROM task_inbox WHERE task_id = ? AND sent_at IS NOT NULL)`, store.Millis(time.Now()), taskID, taskID)
	return err
}

// Cancel implements core.Tasks. Cancelling an ended task does nothing.
func (s *Service) Cancel(ctx context.Context, taskID string) error {
	// With the lock the state and the signal belong together: a stop never hits a
	// turn that begins later.
	s.mu.Lock()
	defer s.mu.Unlock()
	var state proto.TaskState
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id = ?", taskID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return s.unknown()
		}
		if err != nil || !state.Active() {
			return err
		}
		if err := dropUnsent(ctx, tx, taskID); err != nil {
			return err
		}
		now := store.Millis(time.Now())
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET state = 'cancelled', activity = '', ended_at = ?, updated_at = ?
WHERE id = ? AND state = 'queued'`, now, now, taskID)
		return err
	})
	if err != nil || !state.Active() {
		return err
	}
	w := s.live[taskID]
	// A queued task has a worker while its session opens or is idle. Only the
	// first has something to stop.
	if w != nil && (state != proto.TaskQueued || w.session == nil) {
		signal(w.stop)
	}
	if state == proto.TaskQueued {
		s.changed(taskID)
	}
	return nil
}

// dismiss takes an ended task off the lists until it goes on.
func (s *Service) dismiss(ctx context.Context, taskID string) error {
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		var state proto.TaskState
		err := tx.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id = ?", taskID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return s.unknown()
		}
		if err != nil {
			return err
		}
		if state.Active() {
			return s.fail(proto.Busy, "Задача ещё идёт. Сначала остановите её.", "The task still goes on. Stop it first.")
		}
		_, err = tx.ExecContext(ctx, "UPDATE tasks SET dismissed_at = ? WHERE id = ?", store.Millis(time.Now()), taskID)
		return err
	})
	if err != nil {
		return err
	}
	s.bus.Changed("tasks")
	s.bus.Changed("now")
	return nil
}

// look notes that the owner has a task on the screen: once it has ended there,
// the home screen does not mention it.
func (s *Service) look(task proto.Task) {
	s.recallAlert(task.ID)
	if task.EndedAt == nil {
		return
	}
	s.mu.Lock()
	known := s.seen[task.ID].Equal(*task.EndedAt)
	s.seen[task.ID] = *task.EndedAt
	s.mu.Unlock()
	if !known {
		s.bus.Changed("now")
	}
}

const taskColumns = `t.id, t.agent, t.project_id, p.name, t.title, t.state, t.activity, t.created_at, t.updated_at, t.ended_at`

// scanTask reads taskColumns and what follows them.
func scanTask(row interface{ Scan(...any) error }, task *proto.Task, more ...any) error {
	var created, updated int64
	var ended sql.NullInt64
	if err := row.Scan(append([]any{&task.ID, &task.Agent, &task.ProjectID, &task.Project, &task.Title, &task.State,
		&task.Activity, &created, &updated, &ended}, more...)...); err != nil {
		return err
	}
	task.CreatedAt, task.UpdatedAt, task.EndedAt = store.Time(created), store.Time(updated), store.NullTime(ended)
	return nil
}

// queryTasks returns tasks; rest is a condition and may go on with an order.
func queryTasks(ctx context.Context, db querier, rest string, args ...any) ([]proto.Task, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+taskColumns+" FROM tasks t JOIN projects p ON p.id = t.project_id WHERE "+rest, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []proto.Task{}
	for rows.Next() {
		var task proto.Task
		if err := scanTask(rows, &task); err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

// List implements core.Tasks: waiting, running and queued tasks, then the most
// recent ones that the owner has not taken off the list.
func (s *Service) List(ctx context.Context) ([]proto.Task, error) {
	return queryTasks(ctx, s.store.DB(), active+` OR t.id IN
(SELECT id FROM tasks WHERE NOT `+active+` AND dismissed_at IS NULL ORDER BY ended_at DESC LIMIT ?)
ORDER BY CASE state WHEN 'waiting' THEN 0 WHEN 'running' THEN 1 WHEN 'queued' THEN 2 ELSE 3 END,
COALESCE(t.ended_at, t.created_at) DESC, t.rowid DESC`, recentTasks)
}

// Detail implements core.Tasks.
func (s *Service) Detail(ctx context.Context, taskID string) (proto.TaskDetail, error) {
	var detail proto.TaskDetail
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, "SELECT "+taskColumns+`, t.result, t.error,
(SELECT COUNT(*) FROM task_requests WHERE task_id = t.id AND closed_at IS NULL)
FROM tasks t JOIN projects p ON p.id = t.project_id WHERE t.id = ?`, taskID)
		err := scanTask(row, &detail.Task, &detail.Result, &detail.Error, &detail.WaitingRequests)
		if errors.Is(err, sql.ErrNoRows) {
			return s.unknown()
		}
		if err != nil {
			return err
		}
		if detail.Log, err = readLog(ctx, tx, taskID, shownLog); err != nil {
			return err
		}
		if detail.WaitingRequests == 0 {
			return nil
		}
		detail.Request, err = s.request(ctx, tx, detail.Task)
		return err
	})
	detail.ResultLength = utf8.RuneCountInString(detail.Result)
	if detail.ResultLength > shownResult {
		detail.Result = string([]rune(detail.Result)[:shownResult])
	}
	return detail, err
}

// request returns the oldest question of a task that waits for an answer.
func (s *Service) request(ctx context.Context, tx *sql.Tx, task proto.Task) (*proto.AgentRequest, error) {
	var id, body string
	var created int64
	if err := tx.QueryRowContext(ctx, `SELECT id, body, created_at FROM task_requests
WHERE task_id = ? AND closed_at IS NULL ORDER BY rowid LIMIT 1`, task.ID).Scan(&id, &body, &created); err != nil {
		return nil, err
	}
	request := &proto.AgentRequest{}
	if err := json.Unmarshal([]byte(body), request); err != nil {
		return nil, err
	}
	// The stored body has the agent's own id, which may repeat between sessions.
	request.ID, request.TaskID, request.CreatedAt = id, task.ID, store.Time(created)
	localise(s.settings.Get().Lang, s.label(task.Agent), request)
	return request, nil
}

// Log returns every step of a task that is kept.
func (s *Service) Log(ctx context.Context, taskID string) ([]proto.LogEntry, error) {
	return readLog(ctx, s.store.DB(), taskID, keepLog)
}

func readLog(ctx context.Context, db querier, taskID string, limit int) ([]proto.LogEntry, error) {
	rows, err := db.QueryContext(ctx, "SELECT seq, at, kind, text FROM task_log WHERE task_id = ? ORDER BY seq DESC LIMIT ?", taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	log := []proto.LogEntry{}
	for rows.Next() {
		var e proto.LogEntry
		var at int64
		if err := rows.Scan(&e.Seq, &at, &e.Kind, &e.Text); err != nil {
			return nil, err
		}
		e.At = store.Time(at)
		log = append(log, e)
	}
	slices.Reverse(log)
	return log, rows.Err()
}

// result returns a part of the last answer. Offsets count characters, like the
// first part in Detail.
func (s *Service) result(ctx context.Context, page proto.TaskResultPage) (proto.TextPage, error) {
	var text string
	err := s.store.DB().QueryRowContext(ctx, "SELECT result FROM tasks WHERE id = ?", page.TaskID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return proto.TextPage{}, s.unknown()
	}
	if err != nil {
		return proto.TextPage{}, err
	}
	all := []rune(text)
	if page.Offset < 0 || page.Offset > len(all) {
		return proto.TextPage{}, s.fail(proto.BadRequest, "Такой страницы нет.", "There is no such page.")
	}
	rest := string(all[page.Offset:])
	if len(rest) <= resultPage {
		return proto.TextPage{Text: rest}, nil
	}
	end := resultPage
	for !utf8.RuneStart(rest[end]) {
		end--
	}
	next := page.Offset + utf8.RuneCountInString(rest[:end])
	return proto.TextPage{Text: rest[:end], Next: &next}, nil
}
