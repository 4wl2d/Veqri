package listen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

const (
	hintEvery    = 8 * time.Second
	hintCaptions = 14
	hintLength   = 200
	agendaDays   = 7
	agendaLimit  = 20
)

func language(lang proto.Lang) string {
	if lang == proto.English {
		return "English"
	}
	return "Russian"
}

// translate adds a translation to a caption that is already shown.
func (s *Service) translate(c *conversation, said caption, to proto.Lang) {
	system := fmt.Sprintf(`Translate the data into %s. It is one line of a live conversation written down by speech recognition: translate what was meant, short and natural, and keep names. Reply with the translation only.`, language(to))
	text, err := s.Quick.Quick(c.ctx, system, said.Text)
	if err != nil {
		if c.ctx.Err() == nil {
			s.Log.Warn("a caption was not translated", "error", err)
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at := slices.IndexFunc(c.captions, func(old caption) bool { return old.ID == said.ID })
	if s.talk != c || at < 0 || text == said.Text {
		return
	}
	c.captions[at].Translation = text
	if err := s.save(s.ctx, c); err != nil {
		s.Log.Error("save a translation", "error", err)
	}
	s.Bus.Changed(topic)
}

// consider prepares a hint when the other side has asked something; s.mu is
// held.
func (s *Service) consider(c *conversation, said caption) {
	if c.live() && said.Who != whoYou && asks(said.Text) && !c.thinking && time.Since(c.hintedAt) >= hintEvery {
		s.think(c, false)
	}
}

func (s *Service) ask(context.Context, core.Client, json.RawMessage) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.talk
	switch {
	case !c.live():
		return nil, proto.Fail(proto.NotFound, s.text("Разговор не идёт.", "There is no conversation."))
	case len(c.captions) == 0:
		return nil, proto.Fail(proto.Unavailable, s.text("Пока ничего не слышно.", "Nothing was heard yet."))
	case !c.thinking:
		s.think(c, true)
	}
	return struct{}{}, nil
}

// questionWords begin a question or a request for information. Recognition does
// not always hear the question mark.
var questionWords = strings.Fields(`
	кто что чего чем где куда откуда когда почему зачем сколько как какой какая какое какие каким чей можешь можете
	сможешь сможете подскажи подскажите скажи скажите расскажи расскажите напомни напомните
	who what where when why how which whose can could will would do does did is are tell`)

func asks(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) == 0 {
		return false
	}
	begins := slices.Contains(questionWords, words[0])
	if strings.Contains(text, "?") {
		return begins || len(words) > 1
	}
	return begins && len(words) > 2
}

const hintSystem = `Help the owner of smart glasses in a live conversation. The data has the current time, the owner's calendar and the last lines of the conversation, written down by speech recognition: "you" is the owner, "other" is the person opposite, "unknown" is either of them.
%s
Answer with one JSON object and nothing else: {"kind": "reply", "text": "..."}
- "reply": words that the owner can say aloud right now, one short sentence in the language of the conversation.
- "fact": one fact that answers what was asked, in %s. Use the calendar for questions about the owner's time. State only what you are sure of.
- "question": one good question to ask next, in the language of the conversation.
The text is read at a glance: at most 15 words, plain text.`

const (
	hintIfUseful = `The other side may have asked something. Give a hint only when it really helps: a fact the owner may not remember, a free time, a precise answer. For small talk, greetings and questions that anybody answers without thinking reply with {"kind": "reply", "text": ""}.`
	hintAlways   = `The owner has asked for help just now, so always give the most useful hint.`
)

// think prepares a hint in the background; s.mu is held.
func (s *Service) think(c *conversation, asked bool) {
	c.thinking, c.hintedAt = true, time.Now()
	if asked {
		c.busy = s.text("думаю", "thinking")
		s.Bus.Changed(topic)
	}
	last := transcript(c.captions[max(0, len(c.captions)-hintCaptions):])
	s.spawn(func() {
		use := hintIfUseful
		if asked {
			use = hintAlways
		}
		system := fmt.Sprintf(hintSystem, use, language(s.Settings.Get().Lang))
		answer, err := s.Quick.Quick(c.ctx, system, s.now()+"\n\nCalendar:\n"+s.agenda(c.ctx)+"\n\nConversation:\n"+last)
		var hint *proto.Hint
		if err == nil {
			hint, err = readHint(answer)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		c.thinking = false
		if !c.live() || s.talk != c {
			return
		}
		if asked {
			c.busy = ""
		}
		if err != nil && c.ctx.Err() == nil {
			s.Log.Warn("there is no hint", "error", err)
			if asked {
				c.problem = s.text("Подсказка не получилась.", "There is no hint.")
			}
		}
		if hint != nil {
			c.hint = hint
		}
		s.Bus.Changed(topic)
	})
}

// readHint returns nil when the model had nothing to say.
func readHint(answer string) (*proto.Hint, error) {
	hint := &proto.Hint{ID: ids.New()}
	var in struct{ Kind, Text string }
	if err := json.Unmarshal([]byte(object(answer)), &in); err != nil {
		return nil, err
	}
	hint.Kind, hint.Text = in.Kind, cut(in.Text, hintLength)
	if hint.Text == "" {
		return nil, nil
	}
	if !slices.Contains([]string{"reply", "fact", "question"}, hint.Kind) {
		return nil, errors.New("the hint has an unknown kind")
	}
	return hint, nil
}

func (s *Service) now() string {
	return "Now: " + time.Now().In(s.Settings.Zone()).Format("Monday, 2006-01-02 15:04")
}

// agenda lists the next days, one event in a line.
func (s *Service) agenda(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	now := time.Now()
	events, err := s.Calendar.Events(ctx, now, now.AddDate(0, 0, agendaDays))
	if err != nil {
		return "not available"
	}
	if len(events) == 0 {
		return "no events in the next days"
	}
	var b strings.Builder
	for _, event := range events[:min(len(events), agendaLimit)] {
		zone := s.Settings.Zone()
		when := event.Start.In(zone).Format("Mon 01-02 15:04") + event.End.In(zone).Format("-15:04")
		if event.AllDay {
			when = event.Start.In(zone).Format("Mon 01-02") + " all day"
		}
		fmt.Fprintf(&b, "%s %s\n", when, cut(event.Title, 80))
	}
	return strings.TrimSpace(b.String())
}

// object cuts the JSON object out of an answer that may have words or a code
// fence around it.
func object(answer string) string {
	from, to := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if from < 0 || to < from {
		return answer
	}
	return answer[from : to+1]
}

func cut(text string, limit int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return strings.TrimSpace(string([]rune(text)[:limit-1])) + "…"
}
