package listen

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

const (
	partialEvery   = 700 * rate / 1000 // samples
	recogniseLimit = 30 * time.Second
)

// recognition is a phrase on its way to a caption. The sound is dropped with it.
type recognition struct {
	talk    *conversation
	id      string
	who     string
	pcm     []int16
	final   bool
	written chan struct{} // instead of a phrase: everything before it is done
}

// hear cuts the sound into phrases. While somebody speaks it asks for a caption
// of the beginning now and then.
func (s *Service) hear(ctx context.Context, talk *conversation) {
	var split splitter
	shown := 0 // samples of the current phrase in the last partial caption
	final := func(r recognition) {
		select {
		case <-s.partials: // an older part of this phrase
		default:
		}
		select {
		case s.finals <- r:
		case <-ctx.Done():
		}
		shown = 0
	}
	for {
		var in sound
		select {
		case <-ctx.Done():
			return
		case in = <-s.sound:
		}
		switch {
		case in.begins != nil:
			if in.begins != talk {
				talk, split = in.begins, splitter{}
			}
		case in.ends != nil:
			if in.ends == talk {
				if p := split.end(); p != nil {
					final(recognition{talk: talk, id: p.id, who: p.who(), pcm: p.pcm, final: true})
				}
				talk = nil
			}
			final(recognition{written: in.written})
		case talk != nil && talk.ctx.Err() == nil:
			talk.quiet.Reset(keepFor)
			for _, p := range split.feed(in.pcm, in.speaker) {
				final(recognition{talk: talk, id: p.id, who: p.who(), pcm: p.pcm, final: true})
			}
			if p := split.phrase; p != nil && p.voiced >= minVoiced && len(p.pcm)-shown >= partialEvery {
				shown = len(p.pcm)
				select {
				case <-s.partials:
				default:
				}
				s.partials <- recognition{talk: talk, id: p.id, who: p.who(), pcm: p.pcm}
			}
		}
	}
}

// recognise writes the captions, one at a time and whole phrases first.
func (s *Service) recognise(ctx context.Context) {
	var next *recognition
	for ctx.Err() == nil {
		var r recognition
		if next != nil {
			r, next = *next, nil
		} else {
			select {
			case r = <-s.finals:
			default:
				select {
				case r = <-s.finals:
				case r = <-s.partials:
				case <-ctx.Done():
					return
				}
			}
		}
		switch {
		case r.written != nil:
			close(r.written)
		case r.talk.ctx.Err() == nil:
			next = s.write(ctx, r)
		}
	}
}

// write recognises a phrase and shows it. A partial caption gives way to a whole
// phrase, which is returned.
func (s *Service) write(ctx context.Context, r recognition) (next *recognition) {
	limited, cancel := context.WithTimeout(ctx, recogniseLimit)
	defer cancel()
	defer context.AfterFunc(r.talk.ctx, cancel)()
	var text speech.Text
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		hear := s.Recognizer.Partial
		if r.final {
			hear = s.Recognizer.Transcribe
		}
		text, err = hear(limited, r.pcm, speech.Options{Lang: "auto"})
	}()
	finals := s.finals
	if r.final {
		finals = nil
	}
	select {
	case <-done:
	case f := <-finals:
		cancel()
		<-done
		return &f
	}
	if ctx.Err() == nil && r.talk.ctx.Err() == nil {
		s.show(r, text, err)
	}
	return nil
}

// show puts a recognised phrase into the conversation.
func (s *Service) show(r recognition, text speech.Text, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := r.talk
	if s.talk != c || !c.live() && c.busy == "" {
		return // forgotten, or too late for the summary
	}
	if err != nil && !r.final {
		return // the whole phrase tells what is wrong
	}
	defer s.Bus.Changed(topic)
	c.problem = ""
	if err != nil {
		s.Log.Warn("a phrase was not recognised", "error", err)
		text.Text = ""
		if c.live() {
			c.problem = s.reason(err)
		}
	}
	at := slices.IndexFunc(c.captions, func(old caption) bool { return old.ID == r.id })
	said := caption{Caption: proto.Caption{ID: r.id, Who: r.who, Text: strings.TrimSpace(text.Text), Final: r.final}, At: time.Now()}
	switch {
	case said.Text == "":
		if r.final && at >= 0 {
			c.captions = slices.Delete(c.captions, at, at+1)
		}
		return
	case at >= 0:
		c.captions[at] = said
	default:
		c.captions = append(c.captions, said)
	}
	if !r.final {
		return
	}
	if err := s.save(s.ctx, c); err != nil {
		s.Log.Error("save a caption", "error", err)
	}
	if to := s.Settings.Get().TranslateTo; c.translate && r.who != whoYou && text.Lang != string(to) {
		s.spawn(func() { s.translate(c, said, to) })
	}
	s.consider(c, said)
}

// reason says in one sentence why there are no captions.
func (s *Service) reason(err error) string {
	var known *proto.Error
	if errors.As(err, &known) {
		return known.Message
	}
	// The recognizer knows best what is missing on the computer.
	var problem interface{ Text(proto.Lang) string }
	if errors.As(err, &problem) {
		return problem.Text(s.Settings.Get().Lang)
	}
	return s.text("Речь не распознаётся. Проверьте VEQRI на компьютере.", "Speech is not recognised. Check VEQRI on the computer.")
}
