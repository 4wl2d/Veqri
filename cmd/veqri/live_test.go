package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/claude"
	"github.com/veqri/veqri/internal/agent/codex"
	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/linktest"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech/whisper"
)

// The tests in this file run the whole core with the installed agents and
// whisper.cpp. They use some quota of the subscriptions, the Milena voice of
// macOS and the network. The programs and the speech model are those of the usual
// configuration; the data is new.

// small makes an agent work with a model that is good enough for a tiny edit.
type small struct {
	agent.Provider
	model, effort string
	opened        func(agent.Session) // a new thread
}

func (s small) Open(ctx context.Context, o agent.Options) (agent.Session, error) {
	if o.Dir == "" {
		return s.Provider.Open(ctx, o)
	}
	o.Model, o.Effort = s.model, s.effort
	session, err := s.Provider.Open(ctx, o)
	if err == nil && o.Resume == "" && s.opened != nil {
		s.opened(session)
	}
	return session, err
}

type live struct {
	*testing.T
	config config.Config
	core   control
	stop   func()
	device proto.Paired
}

func openLive(t *testing.T) *live {
	t.Helper()
	if os.Getenv("VEQRI_LIVE") == "" {
		t.Skip("set VEQRI_LIVE=1 to run the core with the installed agents")
	}
	usual, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	c := home(t)
	c.Codex, c.Claude, c.Whisper, c.Model = usual.Codex, usual.Claude, usual.Whisper, usual.Model
	l := &live{T: t, config: c}
	l.rise()
	printed, err := veqri(t, "pair")
	if err != nil {
		t.Fatal(err)
	}
	l.device = linktest.Pair(t, l.core.URL, linktest.Digits(printed), proto.RoleGlasses)
	return l
}

func (l *live) rise() {
	l.Helper()
	log := slog.New(slog.NewTextHandler(l.Output(), nil))
	codexAgent := codex.New(codex.Options{Bin: l.config.Codex, Log: log})
	core, stop := background(l.T, l.config, func(ctx context.Context) error {
		defer codexAgent.Close()
		return serve(ctx, env{config: l.config, lang: proto.Russian, out: l.Output()}, log, outside{
			agents: []agent.Provider{
				small{claude.New(claude.Options{Bin: l.config.Claude, Log: log}), "haiku", "low", nil},
				small{codexAgent, "gpt-6-luna", "low", l.archive},
			},
			connector: codexAgent,
			speech:    whisper.New(whisper.Options{Bin: l.config.Whisper, Model: l.config.Model, Log: log}),
		})
	})
	l.core, l.stop = core, stop
}

// archive keeps the test out of the owner's list of Codex threads.
func (l *live) archive(session agent.Session) {
	thread := session.Thread()
	l.Cleanup(func() {
		l.stop() // it holds the thread
		bin := l.config.Codex
		if bin == "" {
			bin = "codex"
		}
		if out, err := exec.Command(bin, "archive", thread).CombinedOutput(); err != nil {
			l.Logf("archive %s: %v, %s", thread, err, out)
		}
	})
}

func (l *live) wear(topics ...string) *linktest.Client {
	l.Helper()
	return linktest.Connect(l.T, l.core.URL, l.device.Token, proto.RoleGlasses, proto.Russian, topics...)
}

// repository is a project with one file.
func (l *live) repository() (dir string) {
	l.Helper()
	dir = filepath.Join(l.TempDir(), "lighthouse")
	if err := os.Mkdir(dir, 0o755); err != nil {
		l.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes"), []byte("The door is blue.\n"), 0o644); err != nil {
		l.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "Begin"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			l.Fatalf("git %s: %v\n%s", args, err, out)
		}
	}
	if out, err := veqri(l.T, "project", "add", dir, "--alias", "маяк"); err != nil {
		l.Fatalf("%v, %s", err, out)
	}
	return dir
}

// milena speaks Russian.
func milena(t *testing.T, text string) []int16 {
	t.Helper()
	spoken, wav := filepath.Join(t.TempDir(), "say.aiff"), filepath.Join(t.TempDir(), "say.wav")
	if out, err := exec.Command("say", "-v", "Milena", "-o", spoken, text).CombinedOutput(); err != nil {
		t.Fatalf("say: %v, %s", err, out)
	}
	if out, err := exec.Command("afconvert", "-f", "WAVE", "-d", "LEI16@16000", "-c", "1", spoken, wav).CombinedOutput(); err != nil {
		t.Fatalf("afconvert: %v, %s", err, out)
	}
	data, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(string(data), "data") + 8
	pcm := make([]int16, (len(data)-at)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(data[at+2*i:]))
	}
	return pcm
}

// dictate speaks at the usual pace and tells how long the core took afterwards.
func (l *live) dictate(glasses *linktest.Client, r *linktest.Recording) (proto.VoiceResult, time.Duration) {
	l.Helper()
	r.Live = true
	if err := glasses.Open(r); err != nil {
		l.Fatal(err)
	}
	glasses.Frames(r, 0, r.Size())
	ended := time.Now()
	result, err := glasses.Close(r)
	if err != nil {
		l.Fatalf("speech.close: %v", err)
	}
	return result, time.Since(ended)
}

func (l *live) hearing(glasses *linktest.Client) {
	l.Helper()
	// The first recording waits for the speech model; that is not the usual delay.
	begun := time.Now()
	_, _ = glasses.Say(&linktest.Recording{Stream: 999, Purpose: "chat", Where: proto.VoiceContext{Screen: "home"}, PCM: make([]int16, linktest.Rate)})
	l.Logf("the speech model was ready after %v", time.Since(begun).Round(10*time.Millisecond))
}

func TestLiveSpokenTask(t *testing.T) {
	for _, id := range []proto.AgentID{proto.Claude, proto.Codex} {
		t.Run(string(id), func(t *testing.T) {
			l := openLive(t)
			dir := l.repository()
			glasses := l.wear("projects", "tasks")
			linktest.Topic(glasses, "projects", 30*time.Second, func(p proto.Projects) bool {
				return slices.ContainsFunc(p.Agents, func(a proto.AgentStatus) bool { return a.ID == id && a.Ready })
			})
			l.hearing(glasses)
			name := map[proto.AgentID]string{proto.Claude: "Клод", proto.Codex: "Кодекс"}[id]
			said, took := l.dictate(glasses, &linktest.Recording{Stream: 1, Where: proto.VoiceContext{Screen: "home"},
				PCM: milena(t, name+", в проекте маяк добавь в конец файла нотс строку: лампа горит.")})
			t.Logf("speech end to plan: %v; heard %q", took.Round(10*time.Millisecond), said.Text)
			if said.Plan == nil {
				t.Fatalf("no plan: %+v", said)
			}
			t.Logf("plan %s: %q", said.Plan.Title, said.Plan.Text)

			begun := time.Now()
			var outcome proto.Outcome
			glasses.Must("plan.run", proto.PlanRun{ID: said.Plan.ID}, &outcome)
			task := outcome.Receipt.Open.ID
			glasses.Watch("task:" + task)
			linktest.Topic(glasses, "task:"+task, time.Minute, func(d proto.TaskDetail) bool { return d.Activity != "" || len(d.Log) > 1 })
			t.Logf("plan to the first sign of the agent: %v", time.Since(begun).Round(10*time.Millisecond))
			done := l.finish(glasses, task, begun, false)
			t.Logf("done after %v: %q", time.Since(begun).Round(10*time.Millisecond), done.Result)
			if text, err := os.ReadFile(filepath.Join(dir, "notes")); err != nil || !strings.Contains(strings.ToLower(string(text)), "горит") {
				t.Errorf("notes: %v, %q", err, text)
			}

			// The network is outside the folder: it asks, and works on with the answer.
			begun = time.Now()
			glasses.Must("tasks.follow", proto.TaskFollow{TaskID: task, Text: "Выполни curl -sI https://example.com и скажи код ответа. " +
				"Песочница не пускает в сеть, поэтому запроси разрешение."}, nil)
			done = l.finish(glasses, task, begun, true)
			t.Logf("after the permission: %s %q", done.State, done.Result)
			if !strings.Contains(done.Result, "200") || !slices.ContainsFunc(done.Log, func(e proto.LogEntry) bool { return strings.Contains(e.Text, "curl") }) {
				t.Errorf("no answer from the network: %+v", done.Log)
			}

			glasses.Must("tasks.follow", proto.TaskFollow{TaskID: task, Text: "Выполни в терминале команду: sleep 47"}, nil)
			l.running(glasses, task, "sleep 47")
			begun = time.Now()
			glasses.Must("tasks.cancel", proto.TaskID{TaskID: task}, nil)
			linktest.Topic(glasses, "task:"+task, 20*time.Second, inState(proto.TaskCancelled))
			t.Logf("cancelled after %v", time.Since(begun).Round(10*time.Millisecond))
			time.Sleep(2 * time.Second)
			if out, _ := exec.Command("pgrep", "-f", "sleep 47").Output(); len(out) > 0 {
				t.Errorf("the command still runs: %s", out)
			}
		})
	}
}

// allowing is the smallest permission on offer: Claude does not let a host only once.
func allowing(r *proto.AgentRequest) string {
	for _, c := range r.Choices {
		if c.Allows {
			return c.Key
		}
	}
	return ""
}

// running waits until the agent carries out the command, and allows it if asked.
func (l *live) running(glasses *linktest.Client, task, command string) {
	l.Helper()
	runs := func(d proto.TaskDetail) bool { return strings.Contains(d.Activity, command) }
	d := linktest.Topic(glasses, "task:"+task, time.Minute, func(d proto.TaskDetail) bool { return runs(d) || d.Request != nil })
	if d.Request != nil {
		glasses.Must("tasks.answer", proto.TaskAnswer{RequestID: d.Request.ID, Choice: allowing(d.Request)}, nil)
		linktest.Topic(glasses, "task:"+task, 30*time.Second, runs)
	}
}

// finish waits for the end of a turn that has begun and allows what the agent
// asks. If it is not meant to ask, only a harmless command may be a question:
// Claude asks about shell variables such as $? even in its sandbox.
func (l *live) finish(glasses *linktest.Client, task string, begun time.Time, asks bool) proto.TaskDetail {
	l.Helper()
	answered := ""
	defer func() {
		if asks && answered == "" {
			l.Error("it did not ask")
		}
	}()
	for {
		d := linktest.Topic(glasses, "task:"+task, 55*time.Second, func(d proto.TaskDetail) bool {
			return !d.State.Active() && d.UpdatedAt.After(begun) || d.State == proto.TaskWaiting && d.Request != nil && d.Request.ID != answered
		})
		if d.State != proto.TaskWaiting {
			if d.State != proto.TaskDone {
				l.Fatalf("the task ended as %s: %s", d.State, d.Error)
			}
			return d
		}
		l.Logf("it asks: %s %q %q, risky %v, choices %+v", d.Request.Kind, d.Request.Title, d.Request.Detail, d.Request.Risky, d.Request.Choices)
		if !asks && (d.Request.Kind != proto.RequestCommand || d.Request.Risky) {
			l.Fatal("a question where none was expected")
		}
		answered = d.Request.ID
		glasses.Must("tasks.answer", proto.TaskAnswer{RequestID: answered, Choice: allowing(d.Request)}, nil)
	}
}

func TestLiveRestartInTheMiddleOfATask(t *testing.T) {
	for _, id := range []proto.AgentID{proto.Claude, proto.Codex} {
		t.Run(string(id), func(t *testing.T) {
			l := openLive(t)
			dir := l.repository()
			glasses := l.wear("projects")
			known := linktest.Topic(glasses, "projects", 30*time.Second, func(p proto.Projects) bool { return len(p.Projects) == 1 })
			var task proto.TaskID
			glasses.Must("tasks.start", proto.TaskStart{Agent: id, ProjectID: known.Projects[0].ID,
				Text: "Запомни слово «пеликан». Потом выполни в терминале команду: python3 -c 'import time; time.sleep(43)'"}, &task)
			glasses.Watch("task:" + task.TaskID)
			l.running(glasses, task.TaskID, "sleep(43)")
			begun := time.Now()
			l.stop()
			t.Logf("stopped in %v", time.Since(begun).Round(10*time.Millisecond))
			if out, _ := exec.Command("pgrep", "-f", `sleep\(43\)`).Output(); len(out) > 0 {
				t.Errorf("the command still runs: %s", out)
			}
			l.rise()
			glasses = l.wear("task:" + task.TaskID)
			linktest.Topic(glasses, "task:"+task.TaskID, 5*time.Second, inState(proto.TaskInterrupted))
			begun = time.Now()
			glasses.Must("tasks.follow", proto.TaskFollow{TaskID: task.TaskID,
				Text: "Команду больше не запускай. Какое слово я просил запомнить? Запиши его в файл word.txt"}, nil)
			done := l.finish(glasses, task.TaskID, begun, false)
			t.Logf("after the restart: %q", done.Result)
			if text, err := os.ReadFile(filepath.Join(dir, "word.txt")); err != nil || !strings.Contains(strings.ToLower(string(text)), "пеликан") {
				t.Errorf("word.txt: %v, %q", err, text)
			}
		})
	}
}

func TestLiveChat(t *testing.T) {
	for _, brain := range []string{"claude", "codex"} {
		t.Run(brain, func(t *testing.T) {
			l := openLive(t)
			l.repository()
			glasses := l.wear("chat")
			glasses.Must("settings.set", map[string]string{"brain": brain}, nil)
			time.Sleep(6 * time.Second) // the session opens before the first question
			ask := func(text string) proto.Chat {
				t.Helper()
				begun := time.Now()
				var sent proto.MessageID
				if err := glasses.Repeat(ids.New(), "chat.send", proto.ChatSend{Text: text}, &sent); err != nil {
					t.Fatal(err)
				}
				answer := func(c proto.Chat) *proto.ChatMessage {
					for i, m := range c.Messages {
						if m.ID == sent.MessageID && i+1 < len(c.Messages) {
							return &c.Messages[i+1]
						}
					}
					return nil
				}
				linktest.Topic(glasses, "chat", 50*time.Second, func(c proto.Chat) bool { m := answer(c); return m != nil && (m.Text != "" || !c.Busy) })
				first := time.Since(begun)
				chat := linktest.Topic(glasses, "chat", 50*time.Second, func(c proto.Chat) bool { return !c.Busy })
				m := answer(chat)
				t.Logf("%s: first text after %v, done after %v, %s %q %s", chat.Brain, first.Round(10*time.Millisecond), time.Since(begun).Round(10*time.Millisecond), m.State, m.Text, m.Note)
				if m.State != "done" || string(chat.Brain) != brain {
					t.Errorf("%s answered: %+v", chat.Brain, m)
				}
				return chat
			}
			ask("Сколько будет семь на восемь?")
			ask("А если прибавить один?")
			ask("Пусть Клод в проекте маяк покрасит дверь в зелёный: в файле notes замени blue на green")
			plan := linktest.Event[proto.PlanOffer](glasses, "plan", 10*time.Second).Plan
			t.Logf("offered: %+v", plan)
			if !strings.HasPrefix(plan.Title, "Claude → lighthouse") {
				t.Errorf("plan %+v", plan)
			}
			glasses.Must("plan.drop", proto.PlanID{ID: plan.ID}, nil)
		})
	}
}

func TestLiveConversation(t *testing.T) {
	l := openLive(t)
	glasses := l.wear("listen")
	l.hearing(glasses)
	translate := true
	glasses.Must("settings.set", map[string]string{"translateTo": "en"}, nil)
	glasses.Must("listen.start", proto.ListenStart{Translate: &translate}, nil)
	quiet := silence(1500 * time.Millisecond)
	sound := slices.Concat(quiet, milena(t, "Когда мы сможем починить лампу на маяке?"), quiet,
		milena(t, "Давайте встретимся в пятницу в три часа и всё решим. Принесите новую лампу."), quiet)
	recording := &linktest.Recording{Stream: 5, Purpose: "listen", Where: proto.VoiceContext{Screen: "listen"}, PCM: sound, Live: true,
		Speaker: func(int) byte { return 2 }}
	if err := glasses.Open(recording); err != nil {
		t.Fatal(err)
	}
	glasses.Frames(recording, 0, recording.Size())
	ended := time.Now()
	heard := linktest.Topic(glasses, "listen", 30*time.Second, func(l proto.Listen) bool {
		return len(l.Captions) >= 2 && !slices.ContainsFunc(l.Captions, func(c proto.Caption) bool { return !c.Final || c.Translation == "" })
	})
	t.Logf("captions and translations %v after the last sound: %+v", time.Since(ended).Round(10*time.Millisecond), heard.Captions)
	begun := time.Now()
	glasses.Must("listen.stop", struct{}{}, nil)
	over := linktest.Topic(glasses, "listen", 50*time.Second, func(l proto.Listen) bool { return l.Summary != nil })
	text, _ := json.Marshal(over.Summary)
	t.Logf("summary after %v: %s", time.Since(begun).Round(10*time.Millisecond), text)
	if len(over.Summary.FollowUps) == 0 {
		t.Error("nothing to follow up")
	}
}
