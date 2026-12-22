package tasks

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/agenttest"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

func TestTaskFromStartToResult(t *testing.T) {
	inRig(t, func(r *rig) {
		answer, err := r.do("request-1", "tasks.start", proto.TaskStart{
			Agent: proto.Claude, ProjectID: r.lamp.ID, Text: "Клод, в проекте лэмп почини падение. И добавь тест."})
		if err != nil {
			t.Fatal(err)
		}
		tasks, err := r.List(r.ctx)
		if err != nil || len(tasks) != 1 || answer != `{"taskId":"`+tasks[0].ID+`"}` {
			t.Fatalf("answer = %s, tasks = %+v, %v", answer, tasks, err)
		}
		id := tasks[0].ID
		if tasks[0].Title != "Почини падение" || tasks[0].Project != "lamp" {
			t.Fatalf("task = %+v", tasks[0])
		}
		session := r.claude.Last()
		if session.Options.Dir == "" || session.Options.Talk != nil || session.Options.Resume != "" {
			t.Fatalf("options = %+v", session.Options)
		}
		r.play(r.claude, agent.Event{Kind: agent.EventActivity, Log: proto.LogCommand, Text: "make\n test"})
		if d := r.want(id, proto.TaskRunning); d.Activity != "Выполняет make test" {
			t.Fatalf("activity = %q", d.Activity)
		}
		r.play(r.claude, agent.Event{Kind: agent.EventLog, Log: proto.LogCommand, Text: "make test"},
			agent.Event{Kind: agent.EventDelta, Text: "Почи"}, agent.Event{Kind: agent.EventDelta, Text: "нил"})
		if d := r.detail(id); d.Activity != "Пишет ответ" || texts(d.Log) !=
			"you Клод, в проекте лэмп почини падение. И добавь тест.\ncommand make test\nagent Починил" {
			t.Fatalf("activity = %q, log = %s", d.Activity, texts(d.Log))
		}
		r.play(r.claude, agent.Event{Kind: agent.EventMessage, Text: "Починил, тест есть."}, agent.Event{Kind: agent.EventDone, Text: "Починил, тест есть."})
		d := r.want(id, proto.TaskDone)
		if d.Result != "Починил, тест есть." || d.ResultLength != 19 || d.EndedAt == nil || d.Activity != "" ||
			!strings.HasSuffix(texts(d.Log), "make test\nagent Починил, тест есть.") {
			t.Fatalf("detail = %+v", d)
		}
	})
}

func TestStartIsRepeatable(t *testing.T) {
	inRig(t, func(r *rig) {
		ctx := core.WithOrigin(r.ctx, "plan-7")
		start := proto.TaskStart{Agent: proto.Codex, ProjectID: r.lamp.ID, Text: "обнови описание"}
		found := make([]string, 8)
		var all sync.WaitGroup
		for i := range found {
			all.Go(func() {
				id, err := r.Start(ctx, start)
				if err != nil {
					t.Error(err)
				}
				found[i] = id
			})
		}
		all.Wait()
		synctest.Wait()
		if len(slices.Compact(found)) != 1 {
			t.Fatalf("ids = %q", found)
		}
		if sent := r.codex.Last().Sent(); len(r.codex.Sessions()) != 1 || !slices.Equal(sent, []string{"обнови описание"}) {
			t.Fatalf("sent = %q", sent)
		}
		follow := proto.TaskFollow{TaskID: found[0], Text: "и картинки"}
		for range 2 {
			if err := r.Follow(core.WithOrigin(r.ctx, "plan-8"), follow); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		if sent := r.codex.Last().Sent(); len(sent) != 2 {
			t.Fatalf("sent = %q", sent)
		}
	})
}

func TestBadStart(t *testing.T) {
	inRig(t, func(r *rig) {
		for name, c := range map[string]struct {
			start proto.TaskStart
			code  proto.Code
		}{
			"no text":    {proto.TaskStart{Agent: proto.Codex, ProjectID: r.lamp.ID, Text: " \n"}, proto.BadRequest},
			"long text":  {proto.TaskStart{Agent: proto.Codex, ProjectID: r.lamp.ID, Text: strings.Repeat("а", longestText)}, proto.BadRequest},
			"no agent":   {proto.TaskStart{Agent: "gemini", ProjectID: r.lamp.ID, Text: "x"}, proto.BadRequest},
			"no project": {proto.TaskStart{Agent: proto.Codex, ProjectID: "nope", Text: "x"}, proto.NotFound},
		} {
			if _, err := r.Start(r.ctx, c.start); code(err) != c.code {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := r.Follow(r.ctx, proto.TaskFollow{TaskID: "nope", Text: "x"}); code(err) != proto.NotFound {
			t.Errorf("follow: %v", err)
		}
		if err := r.Cancel(r.ctx, "nope"); code(err) != proto.NotFound {
			t.Errorf("cancel: %v", err)
		}
		if _, err := r.Detail(r.ctx, "nope"); code(err) != proto.NotFound {
			t.Errorf("detail: %v", err)
		}
		if _, err := r.bus.ops["tasks.start"](r.ctx, core.Client{}, []byte(`{"text":7}`)); code(err) != proto.BadRequest {
			t.Errorf("start: %v", err)
		}
		if tasks, _ := r.List(r.ctx); len(tasks) != 0 {
			t.Errorf("tasks = %+v", tasks)
		}
	})
}

func TestOneSessionInAFolder(t *testing.T) {
	inRig(t, func(r *rig) {
		first := r.begin(proto.Claude, r.lamp, "первое")
		second := r.begin(proto.Codex, r.lamp, "второе")
		third := r.begin(proto.Claude, r.lamp, "третье")
		other := r.begin(proto.Codex, r.orbit, "в другом проекте")
		r.want(first, proto.TaskRunning)
		r.want(second, proto.TaskQueued)
		r.want(third, proto.TaskQueued)
		r.want(other, proto.TaskRunning)

		inner := r.add(r.claude.Last().Options.Dir + "/inner")
		nested := r.begin(proto.Codex, inner, "внутри")
		r.want(nested, proto.TaskQueued)

		r.play(r.claude, agenttest.Says("готово")...)
		r.want(first, proto.TaskDone)
		r.want(second, proto.TaskRunning)
		r.want(third, proto.TaskQueued)
		if !r.claude.Sessions()[0].Closed() {
			t.Fatal("the idle session keeps the folder")
		}
		r.play(r.codex, agenttest.Says("готово")...)
		r.want(second, proto.TaskDone)
		r.want(third, proto.TaskRunning)
		r.play(r.claude, agenttest.Says("готово")...)
		r.want(nested, proto.TaskRunning)
	})
}

func TestFollowSteersARunningTask(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.follow(id, "и добавь тест")
		if sent := r.codex.Last().Sent(); len(sent) != 2 || sent[1] != "и добавь тест" {
			t.Fatalf("sent = %q", sent)
		}
		r.codex.Last().Emit(agenttest.Says("всё вместе")...)
		r.pass(settleFor + time.Second)
		r.want(id, proto.TaskDone)
	})
}

// An agent may take a follow-up as a turn of its own.
func TestFollowThatBecomesTheNextTurn(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		r.follow(id, "и добавь тест")
		r.play(r.claude, agenttest.Says("починил")...)
		r.want(id, proto.TaskRunning)
		r.play(r.claude, agent.Event{Kind: agent.EventDelta, Text: "пишу тест"})
		r.pass(time.Minute)
		r.want(id, proto.TaskRunning)
		if raised := r.alerts.take(); len(raised) != 0 {
			t.Fatalf("raised = %q", raised)
		}
		r.play(r.claude, agenttest.Says("тест есть")...)
		if d := r.want(id, proto.TaskDone); d.Result != "тест есть" {
			t.Fatalf("result = %q", d.Result)
		}
		// Much later the agent wakes up by itself.
		r.pass(time.Minute)
		r.play(r.claude, agent.Event{Kind: agent.EventMessage, Text: "сборка в фоне закончилась"})
		r.want(id, proto.TaskRunning)
		r.play(r.claude, agent.Event{Kind: agent.EventDone})
		if d := r.want(id, proto.TaskDone); d.Result != "сборка в фоне закончилась" {
			t.Fatalf("result = %q", d.Result)
		}
		r.play(r.claude, agent.Event{Kind: agent.EventFailed, Text: "late"}, agent.Event{Kind: agent.EventDone})
		if d := r.want(id, proto.TaskDone); d.Result != "сборка в фоне закончилась" {
			t.Fatalf("result = %q", d.Result)
		}
	})
}

// The text comes just after the end of a turn that had another one added to it,
// when nobody knows yet whether that was the end.
func TestFollowRightAfterATurn(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		r.follow(id, "и добавь тест")
		r.play(r.claude, agenttest.Says("починил, тест есть")...)
		r.follow(id, "и обнови описание")
		r.pass(time.Minute) // the agent thinks
		r.want(id, proto.TaskRunning)
		if raised := r.alerts.take(); len(raised) != 0 {
			t.Fatalf("raised = %q", raised)
		}
		waits := r.begin(proto.Codex, r.lamp, "проверь сборку")
		if r.claude.Last().Closed() {
			t.Fatal("the next task took the folder from an agent at work")
		}
		if err := r.Cancel(r.ctx, id); err != nil {
			t.Fatal(err)
		}
		r.pass(time.Second)
		if n := r.claude.Last().Interrupts(); n != 1 {
			t.Fatalf("%d interrupts", n)
		}
		r.want(id, proto.TaskCancelled)
		r.want(waits, proto.TaskRunning)
	})
}

// A command left in the background has ended, and the agent begins with another one.
func TestAgentWakesUpWithACommand(t *testing.T) {
	for name, step := range map[string]agent.Event{
		"command": {Kind: agent.EventActivity, Log: proto.LogCommand, Text: "make test"},
		"tool":    {Kind: agent.EventTool, Text: "web_search"},
	} {
		inRig(t, func(r *rig) {
			id := r.begin(proto.Claude, r.lamp, "собери")
			r.play(r.claude, agenttest.Says("сборка идёт")...)
			r.pass(time.Minute)
			r.play(r.claude, step)
			r.pass(idleFor + time.Minute)
			if r.want(id, proto.TaskRunning); r.claude.Last().Closed() {
				t.Fatalf("%s: the session was closed under it", name)
			}
			if err := r.Cancel(r.ctx, id); err != nil {
				t.Fatal(err)
			}
			r.pass(stopWithin + time.Second)
			r.want(id, proto.TaskCancelled)
		})
	}
}

func TestFollowWaitsForABusyAgent(t *testing.T) {
	inRig(t, func(r *rig) {
		r.claude.NoSteer = true
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		r.follow(id, "и добавь тест")
		r.follow(id, "и описание")
		r.pass(time.Minute)
		session := r.claude.Last()
		if sent := session.Sent(); len(sent) != 1 {
			t.Fatalf("sent = %q", sent)
		}
		r.play(r.claude, agenttest.Says("починил")...)
		r.want(id, proto.TaskRunning)
		if sent := session.Sent(); len(sent) != 2 || sent[1] != "и добавь тест\n\nи описание" {
			t.Fatalf("sent = %q", sent)
		}
		r.play(r.claude, agenttest.Says("и это тоже")...)
		if d := r.want(id, proto.TaskDone); d.Result != "и это тоже" {
			t.Fatalf("result = %q", d.Result)
		}
	})
}

func TestFollowResumesAnEndedTask(t *testing.T) {
	inRig(t, func(r *rig) {
		r.claude.Script = func(o agent.Options, text string) []agent.Event { return agenttest.Says("готово: " + text) }
		id := r.begin(proto.Claude, r.lamp, "первое")
		r.want(id, proto.TaskDone)
		r.pass(idleFor - time.Minute)
		r.follow(id, "второе")
		if d := r.want(id, proto.TaskDone); d.Result != "готово: второе" || len(r.claude.Sessions()) != 1 {
			t.Fatalf("result = %q in %d sessions", d.Result, len(r.claude.Sessions()))
		}
		r.pass(idleFor + time.Second)
		first := r.claude.Last()
		if !first.Closed() {
			t.Fatal("an idle session stays open")
		}
		r.follow(id, "третье")
		if d := r.want(id, proto.TaskDone); d.Result != "готово: третье" {
			t.Fatalf("result = %q", d.Result)
		}
		if o := r.claude.Last().Options; o.Resume != first.Thread() {
			t.Fatalf("resume = %q, want %q", o.Resume, first.Thread())
		}
	})
}

func TestLostThread(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, agenttest.Says("нашёл причину")...)
		r.pass(idleFor + time.Second)
		r.codex.Opening = func(_ context.Context, o agent.Options) error {
			if o.Resume != "" {
				return fmt.Errorf("resume: %w", agent.ErrGone)
			}
			return nil
		}
		r.follow(id, "исправь её")
		sent := r.codex.Last().Sent()
		if len(sent) != 1 || !strings.Contains(sent[0], "почини падение") || !strings.Contains(sent[0], "нашёл причину") ||
			!strings.HasSuffix(sent[0], "\n\nисправь её") {
			t.Fatalf("sent = %q", sent)
		}
		r.follow(id, "и всё")
		if sent := r.codex.Last().Sent(); len(sent) != 2 || sent[1] != "и всё" {
			t.Fatalf("sent = %q", sent)
		}
	})
}

func TestCrash(t *testing.T) {
	inRig(t, func(r *rig) {
		running := r.begin(proto.Claude, r.lamp, "почини падение")
		r.play(r.claude, agenttest.Asks(proto.AgentRequest{ID: "1", Kind: proto.RequestCommand, Detail: "git push",
			Choices: []proto.RequestChoice{{Key: agent.ChoiceOnce, Allows: true}}}))
		question := r.want(running, proto.TaskWaiting).Request.ID
		queued := r.begin(proto.Codex, r.lamp, "обнови описание")
		thread := r.claude.Last().Thread()

		r.alerts.take()
		r.reboot(nil)
		d := r.want(running, proto.TaskInterrupted)
		if d.Error == "" || d.Request != nil || d.EndedAt == nil {
			t.Fatalf("detail = %+v", d)
		}
		if raised := r.alerts.take(); len(raised) != 1 || raised[0] != "Claude не успел закончить · lamp: Почини падение" {
			t.Fatalf("raised = %q", raised)
		}
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: question, Choice: agent.ChoiceOnce}); code(err) != proto.Expired {
			t.Fatalf("answer = %v", err)
		}
		if len(r.claude.Sessions()) != 0 {
			t.Fatal("the interrupted task started by itself")
		}
		// No agent had seen this one.
		r.want(queued, proto.TaskRunning)
		if sent := r.codex.Last().Sent(); !slices.Equal(sent, []string{"обнови описание"}) {
			t.Fatalf("sent = %q", sent)
		}
		r.play(r.codex, agenttest.Says("готово")...)
		r.follow(running, "продолжай")
		if s := r.claude.Last(); s.Options.Resume != thread || !slices.Equal(s.Sent(), []string{"продолжай"}) {
			t.Fatalf("resumed %q with %q", s.Options.Resume, s.Sent())
		}
	})
}

// The core ends after a text was marked as sent and before the agent took it.
func TestCrashWhileSending(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		r.reboot(func() {
			if _, err := r.store.DB().Exec("UPDATE tasks SET thread = ''"); err != nil {
				t.Fatal(err)
			}
		})
		if len(r.claude.Sessions()) != 0 {
			t.Fatal("the task was started twice")
		}
		r.follow(id, "продолжай")
		if sent := r.claude.Last().Sent(); len(sent) != 1 || !strings.Contains(sent[0], "почини падение") || !strings.HasSuffix(sent[0], "продолжай") {
			t.Fatalf("sent = %q", sent)
		}
	})
}

// An agent reads a follow-up only when its command ends, and before that the core
// or the agent dies.
func TestFollowThatTheAgentDidNotRead(t *testing.T) {
	for name, broken := range map[string]func(r *rig){
		"restart": func(r *rig) { r.reboot(nil) },
		"crash of the agent": func(r *rig) {
			_ = r.claude.Last().Close()
			synctest.Wait()
		},
	} {
		inRig(t, func(r *rig) {
			id := r.begin(proto.Claude, r.lamp, "почини падение")
			r.play(r.claude, agent.Event{Kind: agent.EventActivity, Log: proto.LogCommand, Text: "make"})
			r.follow(id, "и обнови описание")
			thread := r.claude.Last().Thread()
			broken(r)
			started := len(r.claude.Sessions())
			r.pass(time.Hour)
			if len(r.claude.Sessions()) != started {
				t.Fatalf("%s: the task went on by itself", name)
			}
			want := "Работа прервалась. Я просил:\nпочини падение\nи обнови описание\n\nПосмотри, что уже сделано в папке. Теперь:\n\n"
			r.follow(id, "продолжай")
			if s := r.claude.Last(); s.Options.Resume != thread || !slices.Equal(s.Sent(), []string{want + "продолжай"}) {
				t.Fatalf("%s: resumed %q with %q", name, s.Options.Resume, s.Sent())
			}
			if log := texts(r.detail(id).Log); strings.Contains(log, "прервалась") {
				t.Fatalf("%s: log = %s", name, log)
			}
			// It breaks once more, and the first reminder is not repeated.
			broken(r)
			r.follow(id, "ещё раз")
			want = strings.Replace(want, "описание\n", "описание\nпродолжай\n", 1)
			if sent := r.claude.Last().Sent(); !slices.Equal(sent, []string{want + "ещё раз"}) {
				t.Fatalf("%s: sent = %q", name, sent)
			}
			r.play(r.claude, agenttest.Says("готово")...)
			r.follow(id, "спасибо")
			if sent := r.claude.Last().Sent(); sent[len(sent)-1] != "спасибо" {
				t.Fatalf("%s: sent = %q", name, sent)
			}
		})
	}
}

// The first text of a later turn did not reach the agent either.
func TestFollowThatCouldNotBeSent(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, agenttest.Says("починил")...)
		r.codex.FailSend(errors.New("broken pipe"))
		r.follow(id, "и обнови описание")
		r.want(id, proto.TaskFailed)
		r.codex.FailSend(nil)
		r.follow(id, "продолжай")
		if sent := r.codex.Last().Sent(); len(sent) != 1 || !strings.Contains(sent[0], "и обнови описание") {
			t.Fatalf("sent = %q", sent)
		}
	})
}

func TestAgentThatDoesNotStart(t *testing.T) {
	inRig(t, func(r *rig) {
		r.claude.FailOpen(errors.New("exit status 1"))
		r.claude.FailCheck(agent.ErrNotSignedIn)
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		if d := r.want(id, proto.TaskFailed); !strings.Contains(d.Error, "/login") || !strings.Contains(d.Error, "продолжай") {
			t.Fatalf("error = %q", d.Error)
		}
		if agents := r.Agents(r.ctx); !agents[0].Ready || agents[1].Ready || !strings.Contains(agents[1].Problem, "/login") {
			t.Fatalf("agents = %+v", agents)
		}
		r.claude.FailOpen(nil)
		r.claude.FailCheck(nil)
		// The task never reached the agent, so it goes together with the follow-up.
		r.follow(id, "продолжай")
		if sent := r.claude.Last().Sent(); !slices.Equal(sent, []string{"почини падение\n\nпродолжай"}) {
			t.Fatalf("sent = %q", sent)
		}
	})
}

func TestThreadThatIsOpenElsewhere(t *testing.T) {
	inRig(t, func(r *rig) {
		r.codex.FailOpen(fmt.Errorf("resume: %w", agent.ErrInUse))
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		want := "Эта задача открыта в приложении Codex. Закройте её там.\nСкажите «продолжай», чтобы попробовать ещё раз."
		if d := r.want(id, proto.TaskFailed); d.Error != want {
			t.Fatalf("error = %q", d.Error)
		}
	})
}

func TestAgentThatDoesNotTakeTheText(t *testing.T) {
	inRig(t, func(r *rig) {
		r.codex.FailSend(errors.New("broken pipe"))
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		if d := r.want(id, proto.TaskFailed); !strings.HasPrefix(d.Error, "broken pipe\n") {
			t.Fatalf("error = %q", d.Error)
		}
		if !r.codex.Last().Closed() {
			t.Fatal("the session stays open")
		}
		r.codex.FailSend(nil)
		r.follow(id, "продолжай")
		s := r.codex.Last()
		if sent := s.Sent(); s.Options.Resume != "" || len(sent) != 1 || !strings.Contains(sent[0], "почини падение") {
			t.Fatalf("resume = %q, sent = %q", s.Options.Resume, sent)
		}
	})
}

func TestFailedTurnAndDeadSession(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, agent.Event{Kind: agent.EventFailed, Text: "usage limit reached"})
		if d := r.want(id, proto.TaskFailed); !strings.HasPrefix(d.Error, "usage limit reached\n") || d.Result != "" {
			t.Fatalf("detail = %+v", d)
		}
		r.follow(id, "продолжай")
		if len(r.codex.Sessions()) != 1 {
			t.Fatal("the session was usable")
		}
		if d := r.want(id, proto.TaskRunning); d.Error != "" || d.EndedAt != nil {
			t.Fatalf("detail = %+v", d)
		}
		r.play(r.codex, agenttest.Asks(proto.AgentRequest{ID: "7", Kind: proto.RequestOther, Choices: []proto.RequestChoice{{Key: agent.ChoiceDeny}}}))
		question := r.want(id, proto.TaskWaiting).Request.ID
		_ = r.codex.Last().Close()
		synctest.Wait()
		if d := r.want(id, proto.TaskFailed); d.Request != nil || !strings.Contains(d.Error, "неожиданно") {
			t.Fatalf("detail = %+v", d)
		}
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: question, Choice: agent.ChoiceDeny}); code(err) != proto.Expired {
			t.Fatalf("answer = %v", err)
		}
	})
}

func command(id, text string) agent.Event {
	return agenttest.Asks(proto.AgentRequest{ID: id, Kind: proto.RequestCommand, Detail: text, Risky: true, Choices: []proto.RequestChoice{
		{Key: agent.ChoiceOnce, Allows: true}, {Key: agent.ChoiceSession, Allows: true}, {Key: agent.ChoiceDeny}, {Key: agent.ChoiceStop},
	}})
}

func TestQuestions(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, agent.Event{Kind: agent.EventActivity, Log: proto.LogCommand, Text: "git push"},
			command("0", "git push"), command("1", "rm -r build"), command("1", "rm -r build"), command("2", "curl"))
		r.pass(24 * time.Hour) // a question has no time limit and never answers itself
		d := r.want(id, proto.TaskWaiting)
		first := *d.Request
		if d.WaitingRequests != 3 || first.Detail != "git push" || first.TaskID != id || !first.Risky ||
			first.Title != "Выполнить команду" || first.ID == "0" {
			t.Fatalf("request = %+v of %d", first, d.WaitingRequests)
		}
		var labels []string
		for _, c := range first.Choices {
			labels = append(labels, c.Label)
		}
		if got := strings.Join(labels, "|"); got != "Разрешить один раз|Разрешать до конца задачи|Запретить|Остановить" {
			t.Fatalf("labels = %s", got)
		}
		r.settings.lang = proto.English
		if q := r.detail(id).Request; q.Title != "Run a command" || q.Choices[0].Label != "Allow once" {
			t.Fatalf("request = %+v", q)
		}
		r.settings.lang = proto.Russian

		if _, err := r.do("a", "tasks.answer", proto.TaskAnswer{RequestID: first.ID, Choice: "yes"}); code(err) != proto.BadRequest {
			t.Fatalf("unknown choice: %v", err)
		}
		if _, err := r.do("b", "tasks.answer", proto.TaskAnswer{RequestID: "nope", Choice: "once"}); code(err) != proto.NotFound {
			t.Fatalf("unknown question: %v", err)
		}
		if _, err := r.do("c", "tasks.answer", proto.TaskAnswer{RequestID: first.ID, Choice: "once"}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.do("d", "tasks.answer", proto.TaskAnswer{RequestID: first.ID, Choice: "deny"}); code(err) != proto.Expired {
			t.Fatalf("second answer: %v", err)
		}
		if d := r.want(id, proto.TaskWaiting); d.Request.Detail != "rm -r build" || d.WaitingRequests != 2 {
			t.Fatalf("request = %+v of %d", d.Request, d.WaitingRequests)
		}
		r.play(r.codex, agent.Event{Kind: agent.EventWithdraw, Text: "1"})
		last := r.want(id, proto.TaskWaiting).Request
		if last.Detail != "curl" {
			t.Fatalf("request = %+v", last)
		}
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: last.ID, Choice: agent.ChoiceDeny}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if d := r.want(id, proto.TaskRunning); d.Request != nil || d.Activity != "Выполняет git push" {
			t.Fatalf("detail = %+v", d)
		}
		answers := r.codex.Last().Answers()
		if len(answers) != 2 || answers[0].RequestID != "0" || answers[0].Choice != "once" || answers[1].RequestID != "2" {
			t.Fatalf("answers = %+v", answers)
		}
	})
}

func TestAnswerThatTheAgentDoesNotTake(t *testing.T) {
	inRig(t, func(r *rig) {
		codex := &deaf{r.codex, fmt.Errorf("resume: %w", agent.ErrInUse)}
		r.agents[0] = codex
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, command("0", "git push"))
		answer := proto.TaskAnswer{RequestID: r.want(id, proto.TaskWaiting).Request.ID, Choice: agent.ChoiceOnce}
		if err := r.Answer(r.ctx, answer); code(err) != proto.Unavailable {
			t.Fatalf("answer = %v", err)
		}
		synctest.Wait()
		if d := r.want(id, proto.TaskWaiting); d.Request == nil || d.Request.ID != answer.RequestID {
			t.Fatalf("the question is gone: %+v", d.Request)
		}
		codex.err = nil
		if err := r.Answer(r.ctx, answer); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		r.want(id, proto.TaskRunning)

		// The agent took this one back, so nobody waits for the answer.
		r.play(r.codex, command("1", "rm -r build"))
		answer.RequestID = r.want(id, proto.TaskWaiting).Request.ID
		codex.err = agent.ErrNotOpen
		if err := r.Answer(r.ctx, answer); code(err) != proto.Expired {
			t.Fatalf("answer = %v", err)
		}
		synctest.Wait()
		r.want(id, proto.TaskRunning)
	})
	inRig(t, func(r *rig) { // the task ends before the answer fails
		codex := &deaf{r.codex, errors.New("timeout")}
		r.agents[0] = codex
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, command("0", "git push"))
		question := r.want(id, proto.TaskWaiting).Request.ID
		if _, err := r.store.DB().Exec("UPDATE tasks SET state = 'cancelled'"); err != nil {
			t.Fatal(err)
		}
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: question, Choice: agent.ChoiceOnce}); code(err) != proto.Unavailable {
			t.Fatalf("answer = %v", err)
		}
		if d := r.detail(id); d.Request != nil {
			t.Fatalf("a question of a task that has ended: %+v", d.Request)
		}
	})
}

func TestQuestionWithOptions(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		r.play(r.claude, agenttest.Asks(proto.AgentRequest{ID: "q", Kind: proto.RequestQuestion,
			Choices: []proto.RequestChoice{{Key: agent.ChoiceAnswer, Allows: true}, {Key: agent.ChoiceDeny}},
			Questions: []proto.Question{
				{ID: "order", Text: "Что сначала?", Options: []proto.QuestionOption{{Key: "a", Label: "сеть"}, {Key: "b", Label: "диск"}}},
				{ID: "name", Text: "Как назвать?", Free: true},
			}}))
		if raised := r.alerts.take(); len(raised) != 1 || raised[0] != "Claude спрашивает · lamp: Что сначала?" {
			t.Fatalf("raised = %q", raised)
		}
		q := r.want(id, proto.TaskWaiting).Request
		if q.Title != "Claude спрашивает" || q.Choices[1].Label != "Не отвечать" {
			t.Fatalf("request = %+v", q)
		}
		name := proto.QuestionAnswer{ID: "name", Text: "маяк"}
		for _, bad := range [][]proto.QuestionAnswer{
			nil, {name}, {name, name}, {{ID: "order"}, name}, {{ID: "order", Options: []string{"c"}}, name},
			{{ID: "order", Options: []string{"a", "b"}}, name}, {{ID: "order", Text: "сеть"}, name},
		} {
			err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: q.ID, Choice: agent.ChoiceAnswer, Answers: bad})
			if code(err) != proto.BadRequest {
				t.Errorf("%+v: %v", bad, err)
			}
		}
		good := []proto.QuestionAnswer{{ID: "order", Options: []string{"b"}}, name}
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: q.ID, Choice: agent.ChoiceAnswer, Answers: good}); err != nil {
			t.Fatal(err)
		}
		if got := r.claude.Last().Answers(); len(got) != 1 || len(got[0].Answers) != 2 || got[0].RequestID != "q" {
			t.Fatalf("answers = %+v", got)
		}
	})
}

func TestCancel(t *testing.T) {
	inRig(t, func(r *rig) {
		r.claude.NoSteer = true
		running := r.begin(proto.Claude, r.lamp, "почини падение")
		queued := r.begin(proto.Codex, r.lamp, "обнови описание")
		r.follow(running, "и добавь тест")
		r.play(r.claude, command("0", "git push"))
		for _, id := range []string{queued, running, running} {
			if _, err := r.do("cancel", "tasks.cancel", proto.TaskID{TaskID: id}); err != nil {
				t.Fatal(err)
			}
		}
		session := r.claude.Last()
		if d := r.want(running, proto.TaskCancelled); d.Request != nil || session.Interrupts() != 1 || session.Closed() {
			t.Fatalf("detail = %+v", d)
		}
		r.want(queued, proto.TaskCancelled)
		if len(r.codex.Sessions()) != 0 {
			t.Fatal("a cancelled task was started")
		}
		// What the agent still says after the stop does not bring the task back.
		r.play(r.claude, agenttest.Says("поздно")...)
		r.want(running, proto.TaskCancelled)
		// The follow-up from before the stop is forgotten, the first text is not.
		r.follow(running, "лучше так")
		if sent := session.Sent(); !slices.Equal(sent, []string{"почини падение", "лучше так"}) {
			t.Fatalf("sent = %q", sent)
		}
		r.play(r.claude, agenttest.Says("готово")...)
		r.follow(queued, "всё-таки обнови")
		if sent := r.codex.Last().Sent(); !slices.Equal(sent, []string{"обнови описание\n\nвсё-таки обнови"}) {
			t.Fatalf("sent = %q", sent)
		}
		// Cancelling what has ended changes nothing, also not what comes next.
		if err := r.Cancel(r.ctx, running); err != nil {
			t.Fatal(err)
		}
		r.want(running, proto.TaskDone)
	})
}

func TestCancelAnAgentThatDoesNotListen(t *testing.T) {
	inRig(t, func(r *rig) {
		r.codex.Deaf = true
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		next := r.begin(proto.Claude, r.lamp, "обнови описание")
		if err := r.Cancel(r.ctx, id); err != nil {
			t.Fatal(err)
		}
		r.pass(time.Second)
		if d := r.want(id, proto.TaskRunning); d.Activity != "Останавливаю" {
			t.Fatalf("activity = %q", d.Activity)
		}
		r.pass(stopWithin)
		r.want(id, proto.TaskCancelled)
		if !r.codex.Last().Closed() {
			t.Fatal("the session stays open")
		}
		r.want(next, proto.TaskRunning)
	})
}

// A follow-up that comes while the agent still stops is not lost and not stopped.
func TestFollowAfterCancel(t *testing.T) {
	inRig(t, func(r *rig) {
		r.codex.Deaf = true
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		if err := r.Cancel(r.ctx, id); err != nil {
			t.Fatal(err)
		}
		r.follow(id, "лучше так")
		first := r.codex.Last()
		r.pass(time.Second)
		if len(first.Sent()) != 1 {
			t.Fatalf("sent = %q", first.Sent())
		}
		r.pass(stopWithin)
		r.want(id, proto.TaskRunning)
		if s := r.codex.Last(); s.Options.Resume != first.Thread() || !slices.Equal(s.Sent(), []string{"лучше так"}) {
			t.Fatalf("resumed %q with %q", s.Options.Resume, s.Sent())
		}
	})
	for range 20 {
		inRig(t, func(r *rig) { // the stop comes together with the end of the turn
			id := r.begin(proto.Codex, r.lamp, "почини падение")
			r.codex.Last().Emit(agenttest.Says("готово")...)
			if err := r.Cancel(r.ctx, id); err != nil {
				t.Fatal(err)
			}
			r.follow(id, "и добавь тест")
			r.pass(time.Second)
			r.want(id, proto.TaskRunning)
			if sent := r.codex.Last().Sent(); len(sent) != 2 {
				t.Fatalf("sent = %q", sent)
			}
		})
	}
}

func TestCancelWhileOpening(t *testing.T) {
	inRig(t, func(r *rig) {
		r.claude.Opening = func(ctx context.Context, _ agent.Options) error {
			<-ctx.Done()
			return ctx.Err()
		}
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		next := r.begin(proto.Codex, r.lamp, "обнови описание")
		if err := r.Cancel(r.ctx, id); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if d := r.want(id, proto.TaskCancelled); d.Error != "" {
			t.Fatalf("error = %q", d.Error)
		}
		r.want(next, proto.TaskRunning)
	})
}

// The cancel comes at the moment when the agent has started.
func TestCancelAsTheSessionOpens(t *testing.T) {
	for range 20 {
		inRig(t, func(r *rig) {
			gate := make(chan struct{})
			r.claude.Opening = func(context.Context, agent.Options) error {
				<-gate
				return nil
			}
			id := r.begin(proto.Claude, r.lamp, "почини падение")
			close(gate)
			if err := r.Cancel(r.ctx, id); err != nil {
				t.Fatal(err)
			}
			r.pass(idleFor + time.Second)
			r.want(id, proto.TaskCancelled)
			if s := r.claude.Last(); s != nil && !s.Closed() {
				t.Fatal("the agent stays for ever")
			}
		})
	}
}

func TestStopAsAnAnswer(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, command("0", "rm -r /"))
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: r.detail(id).Request.ID, Choice: agent.ChoiceStop}); err != nil {
			t.Fatal(err)
		}
		r.play(r.codex, agent.Event{Kind: agent.EventStopped})
		r.want(id, proto.TaskCancelled)
	})
}

func TestShutdown(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Claude, r.lamp, "почини падение")
		r.claude.Last().Emit(agent.Event{Kind: agent.EventLog, Log: proto.LogEdit, Text: "main.go"})
		synctest.Wait()
		r.halt() // before the log was due to be saved
		if !r.claude.Last().Closed() {
			t.Fatal("the session outlives the core")
		}
		if d := r.want(id, proto.TaskRunning); !strings.HasSuffix(texts(d.Log), "edit main.go") {
			t.Fatalf("log = %s", texts(d.Log))
		}
	})
}

func TestDatabaseFailure(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		sql := func(text string) {
			if _, err := r.store.DB().Exec(text); err != nil {
				t.Fatal(err)
			}
		}
		sql("CREATE TRIGGER full BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT, 'disk full'); END")
		r.play(r.codex, agent.Event{Kind: agent.EventLog, Log: proto.LogRead, Text: "a.go"}, agent.Event{Kind: agent.EventDelta, Text: "Ч"})
		if d := r.detail(id); len(d.Log) != 1 {
			t.Fatalf("log = %s", texts(d.Log))
		}
		sql("DROP TRIGGER full")
		r.play(r.codex, agent.Event{Kind: agent.EventDelta, Text: "итаю"})
		if d := r.detail(id); !strings.HasSuffix(texts(d.Log), "read a.go\nagent Читаю") {
			t.Fatalf("log = %s", texts(d.Log))
		}
	})
}

func TestEndThatCannotBeStoredAtOnce(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		waits := r.begin(proto.Claude, r.lamp, "проверь сборку")
		sql := func(text string) {
			if _, err := r.store.DB().Exec(text); err != nil {
				t.Fatal(err)
			}
		}
		sql("CREATE TRIGGER full BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT, 'disk full'); END")
		r.play(r.codex, agenttest.Says("починил")...)
		r.pass(time.Minute)
		r.want(id, proto.TaskRunning)
		if raised := r.alerts.take(); len(raised) != 0 {
			t.Fatalf("raised = %q", raised)
		}
		sql("DROP TRIGGER full")
		r.pass(retryAfter)
		if d := r.want(id, proto.TaskDone); d.Result != "починил" {
			t.Fatalf("result = %q", d.Result)
		}
		r.want(waits, proto.TaskRunning)

		// The core ends while it tries.
		sql("CREATE TRIGGER full BEFORE UPDATE ON tasks BEGIN SELECT RAISE(ABORT, 'disk full'); END")
		r.play(r.claude, agenttest.Says("собирается")...)
		r.reboot(func() { sql("DROP TRIGGER full") })
		r.want(waits, proto.TaskInterrupted)
	})
}

func TestLongLog(t *testing.T) {
	inRig(t, func(r *rig) {
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		before := r.bus.changed("task:" + id)
		for i := range 500 {
			r.codex.Last().Emit(agent.Event{Kind: agent.EventLog, Log: proto.LogRead, Text: fmt.Sprint("file", i)},
				agent.Event{Kind: agent.EventDelta, Text: strings.Repeat("ы", 10)})
			time.Sleep(10 * time.Millisecond)
		}
		synctest.Wait()
		if saves := r.bus.changed("task:"+id) - before; saves > 5*4 {
			t.Fatalf("%d saves in 5 seconds", saves)
		}
		r.play(r.codex, agent.Event{Kind: agent.EventMessage, Text: strings.Repeat("ы", 5000)})
		log, err := r.Log(r.ctx, id)
		if err != nil || len(log) != keepLog {
			t.Fatalf("%d entries, %v", len(log), err)
		}
		d := r.detail(id)
		if len(d.Log) != shownLog || d.Log[shownLog-1].Text != "file499" {
			t.Fatalf("%d entries, the last is %q", len(d.Log), d.Log[len(d.Log)-1].Text)
		}
		r.play(r.codex, agent.Event{Kind: agent.EventMessage, Text: strings.Repeat("ы", 5000)})
		d = r.detail(id)
		if n := utf8.RuneCountInString(d.Log[shownLog-1].Text); n != longestEntry {
			t.Fatalf("the entry has %d characters", n)
		}
	})
}

func TestResultPages(t *testing.T) {
	inRig(t, func(r *rig) {
		whole := strings.Repeat("Жук🐞 ", 9000)
		id := r.begin(proto.Codex, r.lamp, "расскажи")
		r.play(r.codex, agent.Event{Kind: agent.EventDone, Text: whole})
		d := r.want(id, proto.TaskDone)
		if d.ResultLength != 45000 || utf8.RuneCountInString(d.Result) != shownResult || !strings.HasPrefix(whole, d.Result) {
			t.Fatalf("result of %d, shown %d", d.ResultLength, len(d.Result))
		}
		read := d.Result
		for offset, pages := shownResult, 0; ; pages++ {
			page, err := r.result(r.ctx, proto.TaskResultPage{TaskID: id, Offset: offset})
			if err != nil || len(page.Text) > resultPage || !utf8.ValidString(page.Text) || pages > 20 {
				t.Fatalf("page at %d: %d bytes, %v", offset, len(page.Text), err)
			}
			read += page.Text
			if page.Next == nil {
				break
			}
			offset = *page.Next
		}
		if read != whole {
			t.Fatal("the pages do not make the result")
		}
		for _, offset := range []int{-1, 45001} {
			if _, err := r.do("x", "tasks.result", proto.TaskResultPage{TaskID: id, Offset: offset}); code(err) != proto.BadRequest {
				t.Errorf("offset %d: %v", offset, err)
			}
		}
		if text, err := r.do("x", "tasks.result", proto.TaskResultPage{TaskID: id, Offset: 45000}); err != nil || text != `{"text":""}` {
			t.Errorf("the end: %s, %v", text, err)
		}
	})
}

func TestHomeAndAlerts(t *testing.T) {
	inRig(t, func(r *rig) {
		home := func() string {
			var now proto.Now
			r.Home(r.ctx, &now)
			var lines []string
			for _, a := range now.Attention {
				if a.Open.Screen != proto.ScreenAgents || a.Open.ID != a.ID {
					t.Fatalf("attention = %+v", a)
				}
				lines = append(lines, a.Text)
			}
			return strings.Join(lines, "\n")
		}
		if info := r.Info(r.ctx); info != (proto.ModuleInfo{ID: "agents", Title: "Агенты", Screen: proto.ScreenAgents}) {
			t.Fatalf("info = %+v", info)
		}
		done := r.begin(proto.Codex, r.lamp, "обнови описание")
		asks := r.begin(proto.Claude, r.orbit, "почини падение")
		if info := r.Info(r.ctx); info.Glance != "2 работают" || info.Badge != 0 {
			t.Fatalf("info = %+v", info)
		}
		r.play(r.codex, agenttest.Says("Описание новое.")...)
		r.play(r.claude, command("0", "git push"))
		if info := r.Info(r.ctx); info.Glance != "1 ждёт вас" || info.Badge != 1 {
			t.Fatalf("info = %+v", info)
		}
		if got := home(); got != "Claude спрашивает · orbit\nCodex закончил · lamp" {
			t.Fatalf("home = %s", got)
		}
		if raised := r.alerts.take(); !slices.Equal(raised, []string{
			"Codex закончил · lamp: Описание новое.", "Claude спрашивает · orbit: git push"}) {
			t.Fatalf("raised = %q", raised)
		}
		r.load("task:" + done) // the owner looks at it
		if n := r.alerts.recalled(); n != 1 {
			t.Fatalf("%d pop-ups taken back after a look", n)
		}
		if got := home(); got != "Claude спрашивает · orbit" {
			t.Fatalf("home = %s", got)
		}
		if _, err := r.do("x", "tasks.dismiss", proto.TaskID{TaskID: asks}); code(err) != proto.Busy {
			t.Fatalf("dismiss an active task: %v", err)
		}

		r.bus.glasses = true
		if err := r.Answer(r.ctx, proto.TaskAnswer{RequestID: r.detail(asks).Request.ID, Choice: agent.ChoiceOnce}); err != nil {
			t.Fatal(err)
		}
		r.play(r.claude, agent.Event{Kind: agent.EventFailed, Text: "limit"})
		if raised := r.alerts.take(); len(raised) != 0 {
			t.Fatalf("raised = %q although the glasses are on", raised)
		}
		if n := r.alerts.recalled(); n != 2 {
			t.Fatalf("%d pop-ups taken back after the answer", n)
		}
		if got := home(); got != "Claude остановился с ошибкой · orbit" {
			t.Fatalf("home = %s", got)
		}
		r.pass(freshFor)
		if got := home(); got != "" {
			t.Fatalf("home = %s", got)
		}
		if _, err := r.do("x", "tasks.dismiss", proto.TaskID{TaskID: asks}); err != nil {
			t.Fatal(err)
		}
		if tasks, _ := r.List(r.ctx); len(tasks) != 1 || tasks[0].ID != done {
			t.Fatalf("tasks = %+v", tasks)
		}
		r.follow(asks, "ещё раз")
		if tasks, _ := r.List(r.ctx); len(tasks) != 2 || tasks[0].ID != asks {
			t.Fatalf("tasks = %+v", tasks)
		}
	})
}

func TestListOrder(t *testing.T) {
	inRig(t, func(r *rig) {
		r.codex.Script = func(agent.Options, string) []agent.Event { return agenttest.Says("готово") }
		for i := range 25 {
			r.begin(proto.Codex, r.lamp, fmt.Sprint("задача ", i))
			r.pass(time.Second)
		}
		waits := r.begin(proto.Claude, r.orbit, "спроси")
		r.play(r.claude, command("0", "git push"))
		queued := r.begin(proto.Claude, r.orbit, "подожди")
		runs := r.begin(proto.Claude, r.lamp, "работай")
		tasks := r.load("tasks").(proto.Tasks).Tasks
		if len(tasks) != 3+recentTasks || tasks[0].ID != waits || tasks[1].ID != runs || tasks[2].ID != queued ||
			tasks[3].Title != "Задача 24" || tasks[22].Title != "Задача 5" {
			t.Fatalf("tasks = %+v", tasks)
		}
	})
}

func TestDrafts(t *testing.T) {
	inRig(t, func(r *rig) {
		draft, err := r.DraftStart(r.ctx, proto.Claude, r.orbit.ID, " почини падение ")
		if err != nil {
			t.Fatal(err)
		}
		if p := draft.Plan; p.Title != "Claude → orbit" || p.Text != "почини падение" || p.Confirm != "auto" || p.Countdown != 3 ||
			p.Choice != r.orbit.ID || len(p.Choices) != 2 || p.Choices[1].Label != "lamp" || p.Detail != "" {
			t.Fatalf("plan = %+v", p)
		}
		if tasks, _ := r.List(r.ctx); len(tasks) != 0 {
			t.Fatal("a draft started a task")
		}
		outcome, err := draft.Run(core.WithOrigin(r.ctx, "plan-1"), r.lamp.ID)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		receipt := outcome.Receipt
		if receipt.Title != "Передано 03:00" || receipt.Detail != "Claude · lamp" {
			t.Fatalf("receipt = %+v", receipt)
		}
		id := receipt.Open.ID
		r.want(id, proto.TaskRunning)

		draft, err = r.DraftFollow(r.ctx, id, "и добавь тест")
		if err != nil {
			t.Fatal(err)
		}
		if p := draft.Plan; p.Title != "Claude → lamp" || p.Detail != "Продолжение: Почини падение" || p.Choices != nil {
			t.Fatalf("plan = %+v", p)
		}
		if _, err := draft.Run(core.WithOrigin(r.ctx, "plan-2"), ""); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if sent := r.claude.Last().Sent(); len(sent) != 2 {
			t.Fatalf("sent = %q", sent)
		}

		// Without an agent it is the one that worked there last.
		r.begin(proto.Codex, r.orbit, "обнови описание")
		if draft, err = r.DraftStart(r.ctx, "", r.lamp.ID, "x"); err != nil || draft.Plan.Title != "Claude → lamp" {
			t.Fatalf("plan = %+v, %v", draft.Plan, err)
		}
		r.codex.FailCheck(agent.ErrNotInstalled)
		r.pass(checkEvery)
		if draft, err = r.DraftStart(r.ctx, proto.Codex, r.lamp.ID, "x"); err != nil || !strings.Contains(draft.Plan.Detail, "не установлен") {
			t.Fatalf("plan = %+v, %v", draft.Plan, err)
		}
		for name, err := range map[string]error{
			"project": second(r.DraftStart(r.ctx, proto.Codex, "nope", "x")),
			"agent":   second(r.DraftStart(r.ctx, "gemini", r.lamp.ID, "x")),
			"text":    second(r.DraftStart(r.ctx, proto.Codex, r.lamp.ID, " ")),
			"task":    second(r.DraftFollow(r.ctx, "nope", "x")),
		} {
			if code(err) == "" {
				t.Errorf("a wrong %s: %v", name, err)
			}
		}
	})
}

func second[T any](_ T, err error) error { return err }

func TestTools(t *testing.T) {
	inRig(t, func(r *rig) {
		call := func(name, args string) core.ToolResult {
			t.Helper()
			for _, tool := range r.Tools() {
				if tool.Name == name {
					result, err := tool.Call(r.ctx, []byte(args))
					if err != nil {
						t.Fatal(err)
					}
					return result
				}
			}
			t.Fatalf("no tool %s", name)
			return core.ToolResult{}
		}
		if text := call("list_projects", `{}`).Text; !strings.Contains(text, `"name":"lamp"`) || !strings.Contains(text, `"label":"Codex"`) {
			t.Fatalf("projects = %s", text)
		}
		result := call("task_start", `{"project":"лэмп","text":"почини падение"}`)
		// What the model asks for may come from a stranger, so a tap starts it.
		if result.Draft == nil || result.Draft.Plan.Title != "Codex → lamp" || result.Draft.Plan.Confirm != "tap" {
			t.Fatalf("result = %+v", result)
		}
		if tasks, _ := r.List(r.ctx); len(tasks) != 0 {
			t.Fatal("the tool started a task")
		}
		if result := call("task_start", `{"project":"маяк","text":"почини падение"}`); result.Draft != nil || !strings.Contains(result.Text, "lamp, orbit") {
			t.Fatalf("result = %+v", result)
		}
		id := r.begin(proto.Codex, r.lamp, "почини падение")
		r.play(r.codex, agenttest.Says("починил")...)
		if text := call("tasks_list", `{}`).Text; !strings.Contains(text, id) {
			t.Fatalf("tasks = %s", text)
		}
		if text := call("task_detail", `{"task_id":"`+id+`"}`).Text; !strings.Contains(text, "починил") {
			t.Fatalf("detail = %s", text)
		}
	})
}

func TestAgentStatus(t *testing.T) {
	inRig(t, func(r *rig) {
		if agents := r.Agents(r.ctx); !agents[0].Ready || !agents[1].Ready || agents[0].Label != "Codex" {
			t.Fatalf("agents = %+v", agents)
		}
		told := r.bus.changed("projects")
		r.pass(checkEvery)
		if r.codex.Checks() != 2 || r.bus.changed("projects") != told {
			t.Fatalf("%d checks, %d changes", r.codex.Checks(), r.bus.changed("projects")-told)
		}
		r.codex.FailCheck(agent.ErrNotSignedIn)
		r.claude.FailCheck(proto.Fail(proto.Unavailable, "Claude занят обновлением."))
		r.pass(checkEvery)
		agents := r.load("projects").(proto.Projects).Agents
		if !strings.Contains(agents[0].Problem, "codex login") || agents[1].Problem != "Claude занят обновлением." {
			t.Fatalf("agents = %+v", agents)
		}
		if r.bus.changed("projects") == told {
			t.Fatal("nobody was told")
		}

		// The rules of the owner keep Codex from working. The task says which file.
		const file = "/home/anna/.codex/rules/mine.rules"
		r.codex.FailCheck(&agent.RulesError{File: file})
		r.codex.FailOpen(&agent.RulesError{File: file})
		id := r.begin(r.codex.ID(), r.lamp, "Почини лампу")
		if d := r.detail(id); d.State != proto.TaskFailed || !strings.Contains(d.Error, file) || !strings.Contains(d.Error, "Уберите") {
			t.Fatalf("task = %s, %q", d.State, d.Error)
		}
		if agents = r.Agents(r.ctx); !strings.Contains(agents[0].Problem, file) {
			t.Fatalf("agents = %+v", agents)
		}
	})
}

// Many tasks, follow-ups and stops at once, with an agent that behaves in every
// way it may.
func TestCrowd(t *testing.T) {
	inRig(t, func(r *rig) {
		inner := r.add(filepath.Join(t.TempDir(), "outer", "inner"))
		outer := r.add(filepath.Dir(r.mustDir(inner)))
		projects := []proto.Project{r.lamp, r.orbit, inner, outer}
		var mu sync.Mutex
		both := []*agenttest.Provider{r.codex, r.claude}
		luck := rand.New(rand.NewPCG(4, 4))
		roll := func(n int) int {
			mu.Lock()
			defer mu.Unlock()
			return luck.IntN(n)
		}
		r.claude.NoSteer = true
		for _, p := range both {
			p.Opening = func(_ context.Context, o agent.Options) error {
				for _, other := range append(r.codex.Sessions(), r.claude.Sessions()...) {
					if !other.Closed() && overlaps([]string{other.Options.Dir}, o.Dir) {
						t.Errorf("two sessions in %s and %s", o.Dir, other.Options.Dir)
					}
				}
				time.Sleep(time.Duration(roll(500)) * time.Millisecond)
				if roll(10) == 0 {
					return errors.New("no luck")
				}
				return nil
			}
		}
		stop := make(chan struct{})
		var acting sync.WaitGroup
		acting.Go(func() { // the agents
			for {
				select {
				case <-stop:
					return
				case <-time.After(50 * time.Millisecond):
				}
				for _, p := range both {
					for _, s := range p.Sessions() {
						if s.Closed() || roll(4) != 0 {
							continue
						}
						switch roll(6) {
						case 0:
							s.Emit(agent.Event{Kind: agent.EventFailed, Text: "limit"})
						case 1:
							s.Emit(command(fmt.Sprint(roll(1000)), "git push"))
						case 2:
							_ = s.Close()
						default:
							s.Emit(agenttest.Says("готово")...)
						}
					}
				}
			}
		})
		var owners sync.WaitGroup
		for n := range 6 { // the owner
			owners.Go(func() {
				for i := range 15 {
					time.Sleep(time.Duration(roll(400)) * time.Millisecond)
					id, err := r.Start(r.ctx, proto.TaskStart{Agent: r.agents[roll(2)].ID(), ProjectID: projects[roll(4)].ID, Text: fmt.Sprintf("<%d.%d>", n, i)})
					if err != nil {
						t.Error(err)
						return
					}
					for j := range roll(4) {
						time.Sleep(time.Duration(roll(700)) * time.Millisecond)
						switch roll(4) {
						case 0:
							err = r.Cancel(r.ctx, id)
						case 1:
							if q := r.detail(id).Request; q != nil {
								err = r.Answer(r.ctx, proto.TaskAnswer{RequestID: q.ID, Choice: agent.ChoiceOnce})
							}
						default:
							err = r.Follow(r.ctx, proto.TaskFollow{TaskID: id, Text: fmt.Sprintf("<%d.%d.%d>", n, i, j)})
						}
						if c := code(err); err != nil && c != proto.Expired && c != proto.Unavailable {
							t.Error(err)
						}
					}
				}
			})
		}
		owners.Wait()
		r.pass(5 * time.Minute)
		close(stop)
		acting.Wait()

		// Whatever still runs is stopped, then everything has ended.
		for range 2 {
			tasks, err := r.List(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, task := range tasks {
				if task.State.Active() {
					if err := r.Cancel(r.ctx, task.ID); err != nil {
						t.Error(err)
					}
				}
			}
			r.pass(time.Minute)
		}
		if info := r.Info(r.ctx); info.Glance != "" {
			t.Errorf("still active: %s", info.Glance)
		}
		told := map[string]int{}
		for _, s := range append(r.codex.Sessions(), r.claude.Sessions()...) {
			for _, text := range s.Sent() {
				_, now, _ := strings.Cut("\n"+text, "Теперь:")
				if now == "" {
					now = text
				}
				for _, one := range strings.Fields(now) {
					told[one]++
				}
			}
		}
		for text, times := range told {
			if times > 1 {
				t.Errorf("%s was sent %d times", text, times)
			}
		}
		if len(told) < 60 {
			t.Errorf("only %d texts reached an agent", len(told))
		}
	})
}

func (r *rig) mustDir(p proto.Project) string {
	r.t.Helper()
	dir, err := r.projects.Dir(r.ctx, p.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}
