package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/agenttest"
	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/linktest"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

const soon = 10 * time.Second

// ear recognises a recording by its loudness: hears[5] is what a tone with the
// peak 5000 says.
type ear struct {
	mu    sync.Mutex
	hears map[int]string
}

func (e *ear) says(text string) []int16 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.hears == nil {
		e.hears = map[int]string{}
	}
	loudness := len(e.hears) + 5
	e.hears[loudness] = text
	return tone(loudness, 2*time.Second)
}

func (e *ear) Transcribe(_ context.Context, pcm []int16, _ speech.Options) (speech.Text, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return speech.Text{Text: e.hears[int(math.Round(float64(slices.Max(pcm))/1000))], Lang: "ru"}, nil
}

func (e *ear) Partial(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	return e.Transcribe(ctx, pcm, o)
}
func (*ear) Check() error { return nil }
func (*ear) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func tone(loudness int, lasts time.Duration) []int16 {
	pcm := make([]int16, int(lasts.Seconds()*linktest.Rate))
	for i := range pcm {
		pcm[i] = int16(float64(loudness*1000) * math.Sin(2*math.Pi*400*float64(i)/linktest.Rate))
	}
	return pcm
}

func silence(lasts time.Duration) []int16 { return make([]int16, int(lasts.Seconds()*linktest.Rate)) }

// theatre is a running core with paired devices, and agents and speech that the
// test plays.
type theatre struct {
	*testing.T
	config         config.Config
	core           control
	stop           func()
	claude, codex  *agenttest.Provider
	ear            *ear
	glasses, phone proto.Paired
}

func openTheatre(t *testing.T) *theatre {
	th := &theatre{T: t, config: home(t), ear: &ear{}}
	th.rise()
	for role, device := range map[proto.Role]*proto.Paired{proto.RoleGlasses: &th.glasses, proto.RolePhone: &th.phone} {
		printed, err := veqri(t, "pair")
		if err != nil {
			t.Fatal(err)
		}
		*device = linktest.Pair(t, th.core.URL, linktest.Digits(printed), role)
	}
	return th
}

// rise starts the core, again after stop with everything it has stored.
func (th *theatre) rise() {
	th.Helper()
	th.claude, th.codex = agenttest.New(proto.Claude), agenttest.New(proto.Codex)
	th.claude.Script, th.codex.Script = th.converse, th.converse
	th.core, th.stop = background(th.T, th.config, func(ctx context.Context) error {
		return serve(ctx, env{config: th.config, lang: proto.Russian, out: th.Output()}, quiet(),
			outside{agents: []agent.Provider{th.claude, th.codex}, speech: th.ear})
	})
}

func (th *theatre) wear(topics ...string) *linktest.Client {
	th.Helper()
	return linktest.Connect(th.T, th.core.URL, th.glasses.Token, proto.RoleGlasses, proto.Russian, topics...)
}

func (th *theatre) project(name string, aliases ...string) string {
	th.Helper()
	dir := filepath.Join(th.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		th.Fatal(err)
	}
	args := []string{"project", "add", dir}
	for _, alias := range aliases {
		args = append(args, "--alias", alias)
	}
	if out, err := veqri(th.T, args...); err != nil {
		th.Fatalf("%v, %s", err, out)
	}
	return dir
}

// converse plays the model of the chat: it calls the tool that the question
// names and repeats what the tool has said. Work on a project is left to the test.
func (th *theatre) converse(o agent.Options, text string) []agent.Event {
	switch {
	case o.Talk == nil:
		return nil
	case o.Talk.MCP == nil:
		return agenttest.Says(`{"text":"Говорили про маяк.","agreements":["Встретиться в пятницу"],"followUps":[{"text":"Купить лампу","kind":"note"}]}`)
	case strings.Contains(text, "обед"):
		return agenttest.Says(th.use(*o.Talk.MCP, "event_create", map[string]any{
			"title": "Обед", "start": time.Now().AddDate(0, 0, 1).Format("2006-01-02") + "T13:00"}))
	}
	return agenttest.Says("Хорошо.")
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (th *theatre) use(server agent.MCP, tool string, args map[string]any) string {
	client := mcp.NewClient(&mcp.Implementation{Name: "model", Version: "1"}, nil)
	session, err := client.Connect(th.Context(), &mcp.StreamableClientTransport{Endpoint: server.URL,
		HTTPClient: &http.Client{Transport: bearer{server.Token}}}, nil)
	if err != nil {
		return err.Error()
	}
	defer session.Close()
	result, err := session.CallTool(th.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err.Error()
	}
	return result.Content[0].(*mcp.TextContent).Text
}

// worker waits for the n-th session in a project, counted from 1.
func worker(t *testing.T, p *agenttest.Provider, n int) *agenttest.Session {
	t.Helper()
	for range 200 {
		var found []*agenttest.Session
		for _, s := range p.Sessions() {
			if s.Options.Dir != "" {
				found = append(found, s)
			}
		}
		if len(found) >= n && len(found[n-1].Sent()) > 0 {
			return found[n-1]
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s has no session number %d", p.Label(), n)
	return nil
}

func inState(state proto.TaskState) func(proto.TaskDetail) bool {
	return func(d proto.TaskDetail) bool { return d.State == state }
}

func TestSpokenTaskFromPlanToResult(t *testing.T) {
	th := openTheatre(t)
	dir := th.project("lighthouse", "маяк")
	glasses := th.wear("settings", "projects", "tasks")
	if s := linktest.Topic(glasses, "settings", soon, func(proto.Settings) bool { return true }); s.Lang != proto.Russian {
		t.Errorf("settings %+v", s)
	}
	projects := linktest.Topic(glasses, "projects", soon, func(p proto.Projects) bool { return len(p.Projects) == 1 && len(p.Agents) == 2 })
	if !projects.Agents[0].Ready || !projects.Agents[1].Ready {
		t.Errorf("agents %+v", projects.Agents)
	}

	// The link breaks in the middle of the recording.
	recording := &linktest.Recording{Stream: 1, Where: proto.VoiceContext{Screen: "home"}, PCM: th.ear.says("Клод, в маяке почини лампу")}
	if err := glasses.Open(recording); err != nil {
		t.Fatal(err)
	}
	glasses.Frames(recording, 0, 9)
	glasses.Cut()
	glasses = th.wear("tasks")
	said, err := glasses.Say(recording)
	if err != nil || said.Plan == nil {
		t.Fatalf("%+v, %v", said, err)
	}
	if plan := said.Plan; plan.Title != "Claude → lighthouse" || plan.Confirm != "auto" || plan.Text != "Почини лампу" {
		t.Errorf("plan %+v", plan)
	}
	if again, err := glasses.Close(recording); err != nil || again.Plan == nil || again.Plan.ID != said.Plan.ID {
		t.Errorf("the repeated close: %+v, %v", again, err)
	}
	if len(linktest.Topic(glasses, "tasks", soon, func(proto.Tasks) bool { return true }).Tasks) != 0 {
		t.Error("a plan has started by itself")
	}

	// The answer to plan.run gets lost and is asked for again.
	run, outcome := ids.New(), proto.Outcome{}
	for range 2 {
		if err := glasses.Repeat(run, "plan.run", proto.PlanRun{ID: said.Plan.ID}, &outcome); err != nil {
			t.Fatal(err)
		}
	}
	if outcome.Receipt == nil || outcome.Receipt.Open == nil {
		t.Fatalf("outcome %+v", outcome)
	}
	task := outcome.Receipt.Open.ID
	glasses.Watch("tasks", "task:"+task)
	claude := worker(t, th.claude, 1)
	if real, _ := filepath.EvalSymlinks(dir); claude.Options.Dir != real && claude.Options.Dir != dir {
		t.Errorf("it works in %s", claude.Options.Dir)
	}

	// The agent asks, and the answer is spoken.
	claude.Emit(agenttest.Asks(proto.AgentRequest{ID: "push", Kind: proto.RequestCommand, Detail: "git push",
		Choices: []proto.RequestChoice{{Key: agent.ChoiceOnce, Allows: true}, {Key: agent.ChoiceDeny}}}))
	asks := linktest.Topic(glasses, "task:"+task, soon, inState(proto.TaskWaiting))
	if asks.Request == nil || asks.Request.Detail != "git push" {
		t.Fatalf("request %+v", asks.Request)
	}
	said, err = glasses.Say(&linktest.Recording{Stream: 2, PCM: th.ear.says("Разреши"),
		Where: proto.VoiceContext{Screen: "agents", TaskID: task, RequestID: asks.Request.ID}})
	if err != nil || said.Receipt == nil {
		t.Fatalf("%+v, %v", said, err)
	}
	if got := claude.Answers(); len(got) != 1 || got[0].RequestID != "push" || got[0].Choice != agent.ChoiceOnce {
		t.Errorf("answers %+v", got)
	}
	if err := glasses.Do("tasks.answer", proto.TaskAnswer{RequestID: asks.Request.ID, Choice: agent.ChoiceDeny}, nil); linktest.Code(err) != proto.Expired {
		t.Errorf("a second answer: %v", err)
	}
	claude.Emit(agenttest.Says("Лампа горит.")...)
	if done := linktest.Topic(glasses, "task:"+task, soon, inState(proto.TaskDone)); done.Result != "Лампа горит." {
		t.Errorf("result %q", done.Result)
	}

	// It goes on in the same conversation, and is stopped.
	glasses.Must("tasks.follow", proto.TaskFollow{TaskID: task, Text: "и протри стекло"}, nil)
	linktest.Topic(glasses, "task:"+task, soon, inState(proto.TaskRunning))
	glasses.Must("tasks.cancel", proto.TaskID{TaskID: task}, nil)
	linktest.Topic(glasses, "task:"+task, soon, inState(proto.TaskCancelled))
	var sent []string
	for _, s := range th.claude.Sessions() {
		if s.Options.Dir != "" {
			sent = append(sent, s.Sent()...)
		}
	}
	if len(sent) != 2 {
		t.Errorf("Claude was told %q", sent)
	}
}

func TestRestartInTheMiddleOfATask(t *testing.T) {
	th := openTheatre(t)
	th.project("lighthouse")
	glasses := th.wear("projects")
	known := linktest.Topic(glasses, "projects", soon, func(p proto.Projects) bool { return len(p.Projects) == 1 })
	start, id := proto.TaskStart{Agent: proto.Codex, ProjectID: known.Projects[0].ID, Text: "покрась дверь"}, ids.New()
	var task proto.TaskID
	if err := glasses.Repeat(id, "tasks.start", start, &task); err != nil {
		t.Fatal(err)
	}
	thread := worker(t, th.codex, 1).Thread()
	th.stop()
	if !worker(t, th.codex, 1).Closed() {
		t.Error("the agent outlives the core")
	}

	th.rise()
	glasses = th.wear("now")
	linktest.Topic(glasses, "now", soon, func(now proto.Now) bool {
		return slices.ContainsFunc(now.Attention, func(a proto.Attention) bool { return a.Open.ID == task.TaskID })
	})
	glasses.Watch("task:" + task.TaskID)
	linktest.Topic(glasses, "task:"+task.TaskID, soon, inState(proto.TaskInterrupted))
	// The request that started it is repeated: the answer may have been lost.
	var again proto.TaskID
	if err := glasses.Repeat(id, "tasks.start", start, &again); err != nil || again != task {
		t.Errorf("the repeated start: %+v, %v", again, err)
	}
	time.Sleep(100 * time.Millisecond)
	for _, s := range th.codex.Sessions() {
		if s.Options.Dir != "" {
			t.Error("a started task was started again")
		}
	}
	glasses.Must("tasks.follow", proto.TaskFollow{TaskID: task.TaskID, Text: "продолжай"}, nil)
	if resumed := worker(t, th.codex, 1); resumed.Options.Resume != thread {
		t.Errorf("it goes on in %q, not in %q", resumed.Options.Resume, thread)
	}
}

func TestChatPreparesAnEventForThePhone(t *testing.T) {
	th := openTheatre(t)
	phone := linktest.Connect(t, th.core.URL, th.phone.Token, proto.RolePhone, proto.Russian)
	created := make(chan proto.Event, 2)
	phone.Handle("phone.event.create", func(body json.RawMessage) (any, error) {
		var event proto.PhoneEvent
		if err := json.Unmarshal(body, &event); err != nil {
			return nil, err
		}
		created <- event.Event
		return proto.ItemID{ID: "phone:1"}, nil
	})
	battery := 80
	phone.Must("phone.state", proto.PhoneState{Battery: &battery, Permissions: map[string]bool{"location": false, "calendar": true}}, nil)
	today := time.Now()
	phone.Must("phone.calendar", proto.PhoneCalendar{From: today.Format(time.DateOnly), To: today.AddDate(0, 0, 21).Format(time.DateOnly),
		Events: []proto.Event{{ID: "phone:7", Title: "Смена вахты", Start: today.Add(time.Hour), End: today.Add(2 * time.Hour), CanEdit: true}}}, nil)

	glasses := th.wear("chat", "agenda", "now")
	linktest.Topic(glasses, "agenda", soon, func(a proto.Agenda) bool { return a.Source == "phone" && len(a.Events) == 1 })
	linktest.Topic(glasses, "now", soon, func(now proto.Now) bool {
		return now.Next != nil && now.Next.ID == "phone:7" && now.Phone != nil && now.Phone.Online
	})
	said, err := glasses.Say(&linktest.Recording{Stream: 1, Where: proto.VoiceContext{Screen: "home"}, PCM: th.ear.says("поставь обед на завтра")})
	if err != nil || said.Open == nil || said.Open.Screen != proto.ScreenChat {
		t.Fatalf("%+v, %v", said, err)
	}
	plan := linktest.Event[proto.PlanOffer](glasses, "plan", soon).Plan
	if plan.Confirm != "tap" || !strings.Contains(plan.Text, "Обед") {
		t.Errorf("plan %+v", plan)
	}
	chat := linktest.Topic(glasses, "chat", soon, func(c proto.Chat) bool { return !c.Busy && len(c.Messages) == 2 })
	if answer := chat.Messages[1]; answer.State != "done" || !strings.Contains(answer.Text, "Nothing has happened yet") {
		t.Errorf("the model was told %+v", answer)
	}

	// Glasses that reconnect get the offer again.
	glasses.Cut()
	glasses = th.wear("agenda")
	if again := linktest.Event[proto.PlanOffer](glasses, "plan", soon).Plan; again.ID != plan.ID {
		t.Errorf("another plan came: %+v", again)
	}
	if len(created) != 0 {
		t.Fatal("the event exists before the owner has agreed")
	}
	var outcome proto.Outcome
	glasses.Must("plan.run", proto.PlanRun{ID: plan.ID}, &outcome)
	if event := <-created; event.Title != "Обед" || event.Start.Hour() != 13 || outcome.Receipt == nil {
		t.Errorf("event %+v, outcome %+v", event, outcome)
	}
	linktest.Topic(glasses, "agenda", soon, func(a proto.Agenda) bool { return len(a.Events) == 2 })

	// A phone that may not read its calendar sends an empty one. That is no free day.
	phone.Must("phone.state", proto.PhoneState{Permissions: map[string]bool{"calendar": false}}, nil)
	phone.Must("phone.calendar", proto.PhoneCalendar{From: today.Format(time.DateOnly), To: today.AddDate(0, 0, 21).Format(time.DateOnly)}, nil)
	linktest.Topic(glasses, "agenda", soon, func(a proto.Agenda) bool { return a.Source == "none" })
}

func TestConversationEndsWithASummary(t *testing.T) {
	th := openTheatre(t)
	glasses := th.wear("listen")
	var id proto.ItemID
	glasses.Must("listen.start", proto.ListenStart{}, &id)
	sound := slices.Concat(silence(time.Second), th.ear.says("Когда починят маяк?"), silence(time.Second),
		th.ear.says("В пятницу."), silence(time.Second))
	recording := &linktest.Recording{Stream: 3, Purpose: "listen", Where: proto.VoiceContext{Screen: "listen"}, PCM: sound,
		Speaker: func(second int) byte {
			if second < 4 {
				return 1
			}
			return 2
		}}
	if err := glasses.Open(recording); err != nil {
		t.Fatal(err)
	}
	glasses.Frames(recording, 0, recording.Size())
	heard := linktest.Topic(glasses, "listen", soon, func(l proto.Listen) bool {
		return len(l.Captions) == 2 && l.Captions[0].Final && l.Captions[1].Final
	})
	if first, second := heard.Captions[0], heard.Captions[1]; first.Who != "you" || first.Text != "Когда починят маяк?" || second.Who != "other" {
		t.Errorf("captions %+v", heard.Captions)
	}
	glasses.Must("listen.stop", struct{}{}, nil)
	over := linktest.Topic(glasses, "listen", soon, func(l proto.Listen) bool { return l.Summary != nil })
	if over.Active || over.ID != id.ID || over.Summary.Text != "Говорили про маяк." || len(over.Summary.FollowUps) != 1 {
		t.Fatalf("%+v", over)
	}
	var outcome proto.Outcome
	glasses.Must("listen.follow", proto.ItemID{ID: over.Summary.FollowUps[0].ID}, &outcome)
	glasses.Watch("view:notes")
	if notes := linktest.Topic(glasses, "view:notes", soon, func(v proto.View) bool { return len(v.Rows) == 1 }); notes.Rows[0].Title != "Купить лампу" {
		t.Errorf("notes %+v", notes.Rows)
	}
}
