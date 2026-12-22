package listen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/phrase"
	"github.com/veqri/veqri/internal/proto"
)

const (
	flushLimit      = 20 * time.Second
	transcriptLimit = 60000 // characters
	itemLimit       = 6
	itemLength      = 200
	summaryLength   = 800
)

const (
	kindTask     = "task"
	kindEvent    = "event"
	kindReminder = "reminder"
	kindNote     = "note"
)

type summary struct {
	Text       string     `json:"text"`
	Agreements []string   `json:"agreements"`
	FollowUps  []followUp `json:"followUps"`

	failed bool // explains why there is no summary; it may be tried again
}

type followUp struct {
	proto.FollowUp
	When    *time.Time `json:"when,omitempty"`
	Minutes int        `json:"minutes,omitempty"`
}

func (s *summary) stored() bool { return s != nil && !s.failed }

func (s *summary) shown() *proto.Summary {
	shown := &proto.Summary{Text: s.Text, Agreements: append([]string{}, s.Agreements...), FollowUps: []proto.FollowUp{}}
	for _, f := range s.FollowUps {
		shown.FollowUps = append(shown.FollowUps, f.FollowUp)
	}
	return shown
}

const summaryFormat = `Answer with one JSON object and nothing else:
{"text": "...", "agreements": ["..."], "followUps": [{"text": "...", "kind": "event", "when": "2026-01-31T15:00", "minutes": 30}]}
- text: what it was about and what came out of it, two or three short sentences.
- agreements: what both sides agreed on, a short sentence each, at most 6. Empty when there was nothing.
- followUps: what the owner has to do or wants to keep, at most 6, each understandable on its own. kind is "event" for a meeting at a known date and time, "reminder" for something to do or to bring up, "task" only for work on software that a coding agent can do, "note" for a fact to keep.
- when: the local date and time, only if it was said or follows clearly; 09:00 for a reminder when only the day was said. minutes: the length of an event, only if it was said. Leave both out otherwise.`

const summarySystem = `Summarise a conversation for the owner of smart glasses who took part in it. The data is an automatic transcript: "you" is the owner, "other" is the other side, "unknown" is either of them. Some words are misheard: take the likely meaning and never invent anything.
Write in %s.
` + summaryFormat

const repairSystem = `The data is an answer that a program could not read, after the reason. Give the same content again in the right form, add nothing.
` + summaryFormat

// conclude prepares the summary in the background; s.mu is held.
func (s *Service) conclude(c *conversation) {
	c.busy, c.summary = s.text("готовлю итог", "preparing the summary"), nil
	s.changed()
	s.spawn(func() {
		s.flush(c)
		s.mu.Lock()
		c.captions = slices.DeleteFunc(c.captions, func(caption caption) bool { return !caption.Final })
		said := slices.Clone(c.captions)
		s.mu.Unlock()
		result := s.summarise(c.ctx, said)
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.ctx.Err() != nil {
			return // forgotten, or the next run does it again
		}
		c.busy, c.summary = "", result
		if err := s.save(c.ctx, c); err != nil {
			s.Log.Error("save the summary", "error", err)
		}
		s.changed()
	})
}

// flush waits until the last words have become captions.
func (s *Service) flush(c *conversation) {
	written := make(chan struct{})
	limit := time.After(flushLimit)
	select {
	case s.sound <- sound{ends: c, written: written}:
	case <-c.ctx.Done():
		return
	}
	select {
	case <-written:
	case <-limit:
	case <-c.ctx.Done():
	}
}

func (s *Service) summarise(ctx context.Context, said []caption) *summary {
	if len(said) == 0 {
		return &summary{Text: s.text("Ничего не было сказано.", "Nothing was said.")}
	}
	text := []rune(transcript(said))
	if cut := len(text) - transcriptLimit; cut > 0 {
		text = append([]rune("(the beginning is left out)\n"), text[cut:]...)
	}
	first, err := s.Quick.Quick(ctx, fmt.Sprintf(summarySystem, language(s.Settings.Get().Lang)), s.now()+"\n\n"+string(text))
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("there is no summary", "error", err)
		}
		reason := ""
		var known *proto.Error
		if errors.As(err, &known) {
			reason = " " + known.Message
		}
		return &summary{Text: s.text("Итог не получился.", "There is no summary.") + reason, failed: true}
	}
	zone := s.Settings.Zone()
	result, err := readSummary(first, zone)
	if err == nil {
		return result
	}
	s.Log.Info("the summary needs a repair") // the error may quote the conversation
	second, repairErr := s.Quick.Quick(ctx, repairSystem, err.Error()+"\n\n"+first)
	if repairErr == nil {
		if result, err = readSummary(second, zone); err == nil {
			return result
		}
	}
	return s.plain(first)
}

// readSummary checks the answer of the model against the format it was given.
func readSummary(answer string, zone *time.Location) (*summary, error) {
	var in struct {
		Text       string
		Agreements []string
		FollowUps  []struct {
			Text, Kind, When string
			Minutes          int
		}
	}
	if err := json.Unmarshal([]byte(object(answer)), &in); err != nil {
		return nil, err
	}
	out := &summary{Text: phrase.Cut(in.Text, summaryLength)}
	if out.Text == "" {
		return nil, errors.New("text is empty")
	}
	for _, agreement := range in.Agreements {
		if agreement = phrase.Cut(agreement, itemLength); agreement != "" && len(out.Agreements) < itemLimit {
			out.Agreements = append(out.Agreements, agreement)
		}
	}
	for _, f := range in.FollowUps {
		next := followUp{FollowUp: proto.FollowUp{ID: ids.New(), Text: phrase.Cut(f.Text, itemLength), Kind: f.Kind}}
		if next.Text == "" {
			return nil, errors.New("a follow-up has no text")
		}
		if !slices.Contains([]string{kindTask, kindEvent, kindReminder, kindNote}, f.Kind) {
			return nil, fmt.Errorf("kind %q of a follow-up is not one of task, event, reminder, note", f.Kind)
		}
		if f.When != "" {
			when, err := time.ParseInLocation("2006-01-02T15:04", f.When[:min(len(f.When), 16)], zone)
			if err != nil {
				return nil, fmt.Errorf("when %q is not like 2026-01-31T15:00", f.When)
			}
			next.When = &when
		} else if f.Kind == kindEvent {
			next.Kind = kindReminder // a calendar needs a time
		}
		if f.Minutes > 0 && f.Minutes <= 24*60 {
			next.Minutes = f.Minutes
		}
		if len(out.FollowUps) < itemLimit {
			out.FollowUps = append(out.FollowUps, next)
		}
	}
	return out, nil
}

var textField = regexp.MustCompile(`"text"\s*:\s*("(?:[^"\\]|\\.)*")`)

// plain makes the best of an answer without the right form.
func (s *Service) plain(answer string) *summary {
	if field := textField.FindStringSubmatch(answer); field != nil {
		var text string
		if json.Unmarshal([]byte(field[1]), &text) == nil && strings.TrimSpace(text) != "" {
			return &summary{Text: phrase.Cut(text, summaryLength)}
		}
	}
	if strings.ContainsAny(answer, "{}[]") {
		return &summary{Text: s.text("Итог не получился.", "There is no summary."), failed: true}
	}
	return &summary{Text: phrase.Cut(answer, summaryLength)}
}
