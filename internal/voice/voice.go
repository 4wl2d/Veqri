// Package voice turns what the wearer says into something the core can do: a
// plan for an agent, an answer to its question, a screen or a chat message.
package voice

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

const (
	purposeCommand = "command"
	purposeChat    = "chat"
	purposeListen  = "listen"

	longestText = 8000 // characters
)

// Tasks also prepares plans.
type Tasks interface {
	core.Tasks
	// DraftStart takes the agent that worked in the project last when it is "".
	DraftStart(ctx context.Context, agent proto.AgentID, projectID, text string) (core.Draft, error)
	DraftFollow(ctx context.Context, taskID, text string) (core.Draft, error)
}

// Modules hands speech to the module whose screen is open. ok is false when that
// screen takes none.
type Modules interface {
	Talk(ctx context.Context, where proto.VoiceContext, text string) (result proto.VoiceResult, ok bool, err error)
}

type Options struct {
	Bus          core.Bus
	Settings     core.Settings
	Recognizer   speech.Recognizer
	Plans        core.Plans
	Tasks        Tasks
	Projects     core.Projects
	Assistant    core.Assistant
	Modules      Modules
	Conversation core.Conversation
	Log          *slog.Logger
}

type Service struct {
	o Options

	mu      sync.Mutex
	streams map[streamKey]*stream
}

// New registers speech.open, speech.close, voice.text and the receiver of sound.
func New(o Options) *Service {
	s := &Service{o: o, streams: map[streamKey]*stream{}}
	o.Bus.Handle("speech.open", s.open)
	o.Bus.HandleOnce("speech.close", s.close)
	o.Bus.HandleOnce("voice.text", s.text)
	o.Bus.OnAudio(s.audio)
	return s
}

func (s *Service) text(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
	var typed proto.VoiceText
	if err := json.Unmarshal(body, &typed); err != nil || typed.Purpose != purposeCommand && typed.Purpose != purposeChat {
		return nil, s.badRequest()
	}
	typed.Text = strings.TrimSpace(typed.Text)
	switch {
	case plain(typed.Text) == "":
		return nil, s.fail(proto.BadRequest, "Напишите, что сделать.", "Write what to do.")
	case utf8.RuneCountInString(typed.Text) > longestText:
		return nil, s.fail(proto.BadRequest, "Слишком длинный текст. Отправьте его частями.", "The text is too long. Send it in parts.")
	}
	return s.route(ctx, typed.Purpose, typed.Context, phrase{text: typed.Text})
}

func (s *Service) t(ru, en string) string { return core.Text(s.o.Settings.Get().Lang, ru, en) }

func (s *Service) fail(code proto.Code, ru, en string) error { return proto.Fail(code, s.t(ru, en)) }

func (s *Service) badRequest() error {
	return s.fail(proto.BadRequest, "Неверный запрос", "Bad request")
}

// explain turns a failure of the recogniser into a sentence for the owner.
func (s *Service) explain(err error) error {
	var known *proto.Error
	if errors.As(err, &known) {
		return err
	}
	// The recogniser knows best what is missing on the computer.
	var problem interface{ Text(proto.Lang) string }
	if errors.As(err, &problem) {
		return proto.Fail(proto.Unavailable, problem.Text(s.o.Settings.Get().Lang))
	}
	s.o.Log.Error("cannot recognise speech", "error", err)
	if errors.Is(err, context.DeadlineExceeded) {
		return s.fail(proto.Unavailable, "Распознавание не успело ответить. Повторите.", "Speech recognition took too long. Try again.")
	}
	return s.fail(proto.Unavailable, "Не получилось распознать речь. Повторите.", "Speech was not recognised. Try again.")
}

// prompt tells the recogniser which words to expect. The recogniser takes it for
// what was said before: after a bare list of names it often leaves out the
// "Клод" that a phrase begins with, after two commands it does not. The words that
// are said on the screen are not here, because noise can bring a prompt back.
func (s *Service) prompt(ctx context.Context) string {
	words := []string{"Pull request", "commit", "merge", "refactoring", "backend", "frontend", "staging", "release", "API", "WebSocket", "Android"}
	projects, err := s.o.Projects.List(ctx)
	if err != nil {
		s.o.Log.Error("cannot list projects", "error", err)
	}
	projects = byUse(projects)
	// A long prompt loses its beginning.
	for _, p := range slices.Backward(projects[:min(len(projects), 20)]) {
		words = append(words, p.Name)
	}
	return strings.Join(words, ", ") + ". Клод, сделай commit. Кодекс, открой pull request."
}
