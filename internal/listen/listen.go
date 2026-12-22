// Package listen follows a conversation around the owner: live captions of both
// sides, a translation, a hint what to say, and a summary at the end.
package listen

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
	"github.com/veqri/veqri/internal/store"
)

const (
	topic      = "listen"
	shownLimit = 30
	// keepFor is how long a conversation waits for sound: the glasses may have
	// lost the connection or the core was restarted.
	keepFor = 10 * time.Minute
	// recent is what the assistant in the chat hears about.
	recent = 2 * time.Minute
)

type Options struct {
	Store      *store.Store
	Bus        core.Bus
	Settings   core.Settings
	Recognizer speech.Recognizer
	Quick      core.Quick
	Plans      core.Plans
	Tasks      core.Tasks
	Projects   core.Projects
	Calendar   core.Calendar
	Keeper     core.Keeper
	Log        *slog.Logger
}

type Service struct {
	Options
	ctx    context.Context // ends with Run
	cancel context.CancelFunc
	work   sync.WaitGroup

	sound    chan sound
	finals   chan recognition // in the order in which they were spoken
	partials chan recognition // at most the newest one

	mu   sync.Mutex
	talk *conversation // the last one, nil after listen.close
}

// sound is one frame, or a mark between frames.
type sound struct {
	pcm     []int16
	speaker byte
	begins  *conversation
	ends    *conversation
	written chan struct{} // closed when everything before ends is a caption
}

// conversation is guarded by Service.mu, except for the fields that never change.
type conversation struct {
	id      string
	started time.Time
	ctx     context.Context // ends when the conversation is forgotten
	cancel  context.CancelFunc
	quiet   *time.Timer // ends it when no sound has come for keepFor

	ended     *time.Time
	translate bool
	captions  []caption
	hint      *proto.Hint
	hintedAt  time.Time
	thinking  bool // a hint is being prepared
	busy      string
	problem   string // why there are no captions
	summary   *summary
}

type caption struct {
	proto.Caption
	At time.Time `json:"at"`
}

var (
	_ core.Conversation = (*Service)(nil)
	_ core.Module       = (*Service)(nil)
	_ core.Runner       = (*Service)(nil)
)

func New(o Options) *Service {
	s := &Service{
		Options:  o,
		sound:    make(chan sound, 512),
		finals:   make(chan recognition, 64),
		partials: make(chan recognition, 1),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if err := s.restore(s.ctx); err != nil {
		o.Log.Error("load the conversation", "error", err)
	}
	o.Bus.Topic(topic, s.load)
	o.Bus.HandleOnce("listen.start", s.start)
	o.Bus.HandleOnce("listen.ask", s.ask)
	o.Bus.HandleOnce("listen.stop", s.stop)
	o.Bus.HandleOnce("listen.close", s.forget)
	o.Bus.HandleOnce("listen.follow", s.follow)
	return s
}

func (s *Service) Info(context.Context) proto.ModuleInfo {
	info := proto.ModuleInfo{ID: "listen", Title: s.text("Разговор", "Conversation"), Screen: proto.ScreenListen}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.talk.live() {
		info.Glance = s.text("слушаю", "listening")
	}
	return info
}

func (s *Service) text(ru, en string) string {
	return core.Text(s.Settings.Get().Lang, ru, en)
}

// live reports whether the conversation goes on; s.mu is held.
func (c *conversation) live() bool { return c != nil && c.ended == nil }

// Run turns sound into captions until ctx ends.
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	talk := s.talk
	if talk != nil && !talk.live() {
		if talk.busy == "" && talk.summary == nil {
			s.conclude(talk) // the last run ended before the summary was ready
		}
		talk = nil
	}
	s.mu.Unlock()
	var group sync.WaitGroup
	group.Go(func() { s.hear(ctx, talk) })
	group.Go(func() { s.recognise(ctx) })
	<-ctx.Done()
	s.mu.Lock()
	s.cancel()
	if s.talk != nil {
		s.talk.quiet.Stop()
	}
	s.mu.Unlock()
	group.Wait()
	s.work.Wait()
	return nil
}

// spawn runs fn beside the conversation; s.mu is held. fn ends with c.ctx.
func (s *Service) spawn(fn func()) {
	if s.ctx.Err() == nil {
		s.work.Go(fn)
	}
}

// Audio takes a frame of the listening microphone. It never waits: when the
// queue is full, the core is so far behind that the sound is of no use.
func (s *Service) Audio(frame proto.AudioFrame) {
	pcm := make([]int16, len(frame.PCM)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(frame.PCM[2*i:]))
	}
	select {
	case s.sound <- sound{pcm: pcm, speaker: frame.Speaker}:
	default:
	}
}

func (s *Service) load(context.Context, string) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	shown := proto.Listen{Captions: []proto.Caption{}}
	c := s.talk
	if c == nil {
		return shown, nil
	}
	shown.Active, shown.ID, shown.StartedAt = c.live(), c.id, &c.started
	shown.Translate, shown.Hint, shown.Busy = c.translate, c.hint, c.busy
	if shown.Busy == "" {
		shown.Busy = c.problem
	}
	for _, caption := range c.captions[max(0, len(c.captions)-shownLimit):] {
		shown.Captions = append(shown.Captions, caption.Caption)
	}
	if c.summary != nil {
		shown.Summary = c.summary.shown()
	}
	return shown, nil
}

// ChatContext returns what was said in the last two minutes, or "" when nobody
// is listening. The assistant quotes it next to the owner's question.
func (s *Service) ChatContext() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.talk.live() {
		return ""
	}
	since := time.Now().Add(-recent)
	var said []caption
	for _, caption := range s.talk.captions {
		if caption.At.After(since) {
			said = append(said, caption)
		}
	}
	return transcript(said)
}

func transcript(captions []caption) string {
	var b strings.Builder
	for _, caption := range captions {
		b.WriteString(caption.Who + ": " + caption.Text + "\n")
	}
	return strings.TrimSpace(b.String())
}

// start opens a conversation, or returns the one that is still going on: after a
// lost connection the glasses simply start again.
func (s *Service) start(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
	var in proto.ListenStart
	if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			return nil, proto.Fail(proto.BadRequest, s.text("Не понял запрос.", "The request is not readable."))
		}
	}
	c, err := s.begin(ctx, in.Translate)
	if err != nil {
		return nil, err
	}
	s.changed()
	// Without the lock: whoever empties the queue may need it.
	select {
	case s.sound <- sound{begins: c}:
	case <-s.ctx.Done():
	}
	return proto.ItemID{ID: c.id}, nil
}

func (s *Service) begin(ctx context.Context, translate *bool) (*conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.talk; c.live() {
		if translate != nil {
			c.translate = *translate
		}
		return c, s.save(ctx, c)
	}
	c := &conversation{id: ids.New(), started: time.Now(), translate: translate != nil && *translate}
	if err := s.replace(ctx, c); err != nil {
		return nil, err
	}
	if s.talk != nil {
		s.talk.cancel()
	}
	s.adopt(c)
	return c, nil
}

// adopt makes c the current conversation; s.mu is held or not needed yet.
func (s *Service) adopt(c *conversation) {
	c.ctx, c.cancel = context.WithCancel(s.ctx)
	c.quiet = time.AfterFunc(keepFor, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.talk == c {
			s.end(c)
		}
	})
	s.talk = c
}

func (s *Service) stop(context.Context, core.Client, json.RawMessage) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch c := s.talk; {
	case c.live():
		s.end(c)
	case c != nil && c.busy == "" && !c.summary.stored():
		s.conclude(c) // the last attempt failed
	}
	return struct{}{}, nil
}

// end stops listening and prepares the summary; s.mu is held.
func (s *Service) end(c *conversation) {
	if !c.live() {
		return
	}
	now := time.Now()
	c.ended, c.hint, c.problem = &now, nil, ""
	c.quiet.Stop()
	if err := s.save(s.ctx, c); err != nil {
		s.Log.Error("save the end of a conversation", "error", err)
	}
	s.conclude(c)
}

func (s *Service) forget(ctx context.Context, _ core.Client, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.talk == nil {
		return struct{}{}, nil
	}
	if err := s.replace(ctx, nil); err != nil {
		return nil, err
	}
	s.talk.quiet.Stop()
	s.talk.cancel()
	s.talk = nil
	s.changed()
	return struct{}{}, nil
}

func (s *Service) changed() {
	s.Bus.Changed(topic)
	s.Bus.Changed("modules")
}
