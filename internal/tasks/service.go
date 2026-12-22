// Package tasks runs coding agents on the owner's projects. A task is one
// conversation with one agent in one project folder. What the owner asked for is
// stored before anybody hears that it was accepted, and it reaches an agent at
// most once: after a crash the owner decides whether to go on.
package tasks

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

type Options struct {
	Store    *store.Store
	Bus      core.Bus
	Settings core.Settings
	Agents   []agent.Provider
	Alerts   core.Alerts
	Log      *slog.Logger
}

type Service struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings
	agents   []agent.Provider
	alerts   core.Alerts
	log      *slog.Logger
	projects *Projects
	wake     chan struct{} // the queue may have moved

	mu     sync.Mutex
	live   map[string]*worker         // by task id
	seen   map[string]time.Time       // which end of a task the owner has looked at
	called map[string]bool            // tasks with a pop-up that may still wait
	status map[proto.AgentID]*checked // nil before the first check
}

type checked struct{ err error }

var (
	_ core.Tasks    = (*Service)(nil)
	_ core.Module   = (*Service)(nil)
	_ core.HomePart = (*Service)(nil)
	_ core.Tooler   = (*Service)(nil)
	_ core.Runner   = (*Service)(nil)
	_ core.Projects = (*Projects)(nil)
)

const (
	checkEvery  = 10 * time.Minute
	checkWithin = 30 * time.Second
	retryAfter  = 5 * time.Second
)

// SQL conditions on a row of tasks.
const (
	active  = "state IN ('queued', 'running', 'waiting')"
	waiting = "EXISTS (SELECT 1 FROM task_requests WHERE task_id = tasks.id AND closed_at IS NULL)"
)

func New(o Options) *Service {
	s := &Service{
		store: o.Store, bus: o.Bus, settings: o.Settings, agents: o.Agents, alerts: o.Alerts, log: o.Log,
		projects: &Projects{store: o.Store, bus: o.Bus, settings: o.Settings},
		wake:     make(chan struct{}, 1),
		live:     map[string]*worker{},
		seen:     map[string]time.Time{},
		called:   map[string]bool{},
		status:   map[proto.AgentID]*checked{},
	}
	s.register()
	return s
}

func (s *Service) Projects() *Projects { return s.projects }

func (s *Service) say(ru, en string) string { return s.projects.say(ru, en) }

func (s *Service) fail(code proto.Code, ru, en string) error { return s.projects.fail(code, ru, en) }

func (s *Service) provider(id proto.AgentID) agent.Provider {
	for _, p := range s.agents {
		if p.ID() == id {
			return p
		}
	}
	return nil
}

func (s *Service) label(id proto.AgentID) string {
	if p := s.provider(id); p != nil {
		return p.Label()
	}
	return string(id)
}

// Run starts queued tasks and looks after the running ones until ctx ends.
func (s *Service) Run(ctx context.Context) error {
	if err := s.recover(ctx); err != nil {
		return err
	}
	var running sync.WaitGroup
	defer running.Wait()
	running.Go(func() { s.checkAll(ctx) })
	check := time.NewTicker(checkEvery)
	defer check.Stop()
	s.moveQueue()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-check.C:
			running.Go(func() { s.checkAll(ctx) })
		case <-s.wake:
			if err := s.dispatch(ctx, &running); err != nil && ctx.Err() == nil {
				s.log.Error("cannot start queued tasks", "error", err)
				time.AfterFunc(retryAfter, s.moveQueue)
			}
		}
	}
}

func (s *Service) moveQueue() { signal(s.wake) }

// signal leaves a mark in a channel that holds one.
func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// recover ends what an earlier run of the core left behind. Tasks that no agent
// has seen yet stay in the queue.
func (s *Service) recover(ctx context.Context) error {
	now := store.Millis(time.Now())
	var broken []proto.Task
	err := s.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE task_requests SET closed_at = ? WHERE closed_at IS NULL", now); err != nil {
			return err
		}
		var err error
		if broken, err = queryTasks(ctx, tx, "t.state IN ('running', 'waiting')"); err != nil {
			return err
		}
		for _, task := range broken {
			if err := s.remind(ctx, tx, task.ID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET state = 'interrupted', activity = '', error = ?, ended_at = ?, updated_at = ?
WHERE state IN ('running', 'waiting')`, s.say(
			"Работа прервалась: VEQRI перезапустился. Скажите «продолжай», и агент закончит.",
			"The work was cut short: VEQRI was restarted. Say “go on” and the agent will finish."), now, now)
		return err
	})
	if err != nil {
		return err
	}
	for _, task := range broken {
		task.State = proto.TaskInterrupted
		s.changed(task.ID)
		s.alert(ctx, task, task.Title)
	}
	return nil
}

// reminder is the origin of the text that remind leaves, one in each task.
const reminder = "reminder:"

// remind makes the agent of a broken task hear again what it was asked for, in front
// of the owner's next words. An agent reads what is added to a turn only between
// two steps, so what was sent during a long command may be lost.
func (s *Service) remind(ctx context.Context, tx *sql.Tx, taskID string) error {
	asked, n, err := sentTexts(ctx, tx, taskID)
	if err != nil || n < 2 { // the first one is where the conversation begins
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO task_inbox(id, task_id, origin, text, created_at) VALUES (?, ?, ?, ?, ?)",
		ids.New(), taskID, reminder+taskID, s.say("Работа прервалась. Я просил:", "The work was cut short. I had asked:")+"\n"+asked+"\n\n"+
			s.say("Посмотри, что уже сделано в папке. Теперь:", "See what is already done in the folder. Now:"), store.Millis(time.Now()))
	return err
}

// sentTexts returns what the owner has asked for in a task, one text in a line.
func sentTexts(ctx context.Context, tx *sql.Tx, taskID string) (texts string, n int, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(group_concat(text, char(10) ORDER BY rowid), ''), COUNT(*)
FROM task_inbox WHERE task_id = ? AND sent_at IS NOT NULL AND origin <> ?`, taskID, reminder+taskID).Scan(&texts, &n)
	return texts, n, err
}

// dispatch gives every free folder to the first task that waits for it.
func (s *Service) dispatch(ctx context.Context, running *sync.WaitGroup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue, err := s.queue(ctx)
	if err != nil {
		return err
	}
	var taken []string
	for _, next := range queue {
		if overlaps(taken, next.dir) {
			continue
		}
		taken = append(taken, next.dir)
		free := true
		for _, w := range s.live {
			switch {
			case w.task.ID == next.task.ID:
				signal(w.poke)
				free = false
			case overlaps([]string{w.dir}, next.dir):
				signal(w.leave)
				free = false
			}
		}
		if free {
			s.live[next.task.ID] = next
			running.Go(func() { next.run(ctx) })
		}
	}
	return nil
}

// queue returns a worker for every queued task, in the order of the texts that
// wait for an agent.
func (s *Service) queue(ctx context.Context) ([]*worker, error) {
	rows, err := s.store.DB().QueryContext(ctx, `SELECT `+taskColumns+`, t.thread, p.dir
FROM tasks t JOIN projects p ON p.id = t.project_id JOIN task_inbox i ON i.task_id = t.id AND i.sent_at IS NULL
WHERE t.state = 'queued' GROUP BY t.id ORDER BY MIN(i.rowid)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queue []*worker
	for rows.Next() {
		w := newWorker(s)
		if err := scanTask(rows, &w.task, &w.thread, &w.dir); err != nil {
			return nil, err
		}
		queue = append(queue, w)
	}
	return queue, rows.Err()
}

// overlaps reports whether an agent in dir could touch the files of one of the
// other folders.
func overlaps(others []string, dir string) bool {
	for _, other := range others {
		if strings.HasPrefix(dir+"/", other+"/") || strings.HasPrefix(other+"/", dir+"/") {
			return true
		}
	}
	return false
}

// session returns the worker of a task and, once it is open, its session.
func (s *Service) session(taskID string) (*worker, agent.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.live[taskID]
	if w == nil {
		return nil, nil
	}
	return w, w.session
}

// release forgets a worker whose session is closed.
func (s *Service) release(w *worker) {
	s.mu.Lock()
	delete(s.live, w.task.ID)
	s.mu.Unlock()
	s.moveQueue()
}

// changed tells the clients about a task whose state or place in the lists is new.
func (s *Service) changed(taskID string) {
	for _, topic := range []string{"task:" + taskID, "tasks", "modules", "now"} {
		s.bus.Changed(topic)
	}
}

// alert shows a pop-up when no glasses are connected to see the change.
func (s *Service) alert(ctx context.Context, task proto.Task, text string) {
	if s.bus.Online(proto.RoleGlasses) {
		s.recallAlert(task.ID)
		return
	}
	s.mu.Lock()
	s.called[task.ID] = true
	s.mu.Unlock()
	if err := s.alerts.Raise(ctx, "task:"+task.ID, s.news(task), shorten(oneLine(text), 160)); err != nil {
		s.log.Warn("cannot raise an alert", "error", err)
	}
}

// recallAlert takes back a pop-up about something the owner knows or that is over. It
// may wait for half an hour before the Even App fetches it.
func (s *Service) recallAlert(taskID string) {
	s.mu.Lock()
	called := s.called[taskID]
	delete(s.called, taskID)
	s.mu.Unlock()
	if !called {
		return
	}
	if err := s.alerts.Raise(context.Background(), "task:"+taskID, "", ""); err != nil {
		s.log.Warn("cannot take an alert back", "error", err)
	}
}

func (s *Service) checkAll(ctx context.Context) {
	var checks sync.WaitGroup
	for _, p := range s.agents {
		checks.Go(func() { _ = s.check(ctx, p) }) // Agents tells the reason
	}
	checks.Wait()
}

// check asks an agent whether it can work and remembers the answer.
func (s *Service) check(ctx context.Context, p agent.Provider) error {
	limited, cancel := context.WithTimeout(ctx, checkWithin)
	defer cancel()
	err := p.Check(limited)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	last := s.status[p.ID()]
	s.status[p.ID()] = &checked{err}
	s.mu.Unlock()
	if last == nil || (last.err == nil) != (err == nil) || err != nil && err.Error() != last.err.Error() {
		s.bus.Changed("projects")
		if err != nil {
			s.log.Info("an agent is not ready", "agent", p.ID(), "error", err)
		}
	}
	return err
}

// Agents tells which agents can work, and what to do about the others.
func (s *Service) Agents(context.Context) []proto.AgentStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := make([]proto.AgentStatus, len(s.agents))
	for i, p := range s.agents {
		all[i] = proto.AgentStatus{ID: p.ID(), Label: p.Label()}
		switch known := s.status[p.ID()]; {
		case known == nil:
			all[i].Problem = s.say("Проверяю, готов ли он.", "Checking whether it is ready.")
		case known.err != nil:
			all[i].Problem = s.problem(p, known.err)
		default:
			all[i].Ready = true
		}
	}
	return all
}
