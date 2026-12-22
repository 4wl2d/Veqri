package cli

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

// NewRequest completes a request for permission. What is risky is asked about
// every time. r.Choices may already hold the only ways to allow it.
func NewRequest(r proto.AgentRequest) *proto.AgentRequest {
	r.ID, r.CreatedAt = ids.New(), time.Now().UTC()
	if r.Choices == nil {
		r.Choices = []proto.RequestChoice{{Key: agent.ChoiceOnce, Allows: true}}
		if !r.Risky {
			r.Choices = append(r.Choices, proto.RequestChoice{Key: agent.ChoiceSession, Allows: true})
		}
	}
	r.Choices = append(r.Choices, proto.RequestChoice{Key: agent.ChoiceDeny}, proto.RequestChoice{Key: agent.ChoiceStop})
	return &r
}

// NewQuestion completes a request that asks the owner something.
func NewQuestion(questions []proto.Question) *proto.AgentRequest {
	texts := make([]string, len(questions))
	for i, q := range questions {
		texts[i] = q.Text
	}
	return &proto.AgentRequest{
		ID: ids.New(), CreatedAt: time.Now().UTC(), Kind: proto.RequestQuestion,
		Detail: strings.Join(texts, "\n\n"), Questions: questions,
		Choices: []proto.RequestChoice{{Key: agent.ChoiceAnswer, Allows: true}, {Key: agent.ChoiceDeny}},
	}
}

// Option is an answer the agent proposes.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Question numbers the options. Their descriptions join the text, because an
// option has only one line on the glasses.
func Question(id, text string, options []Option, multi bool) proto.Question {
	q := proto.Question{ID: id, Text: text, Options: []proto.QuestionOption{}, Free: true, Multi: multi}
	for i, option := range options {
		q.Options = append(q.Options, proto.QuestionOption{Key: strconv.Itoa(i + 1), Label: option.Label})
		if option.Description != "" && option.Description != option.Label {
			q.Text += "\n" + option.Label + ": " + option.Description
		}
	}
	return q
}

// Picked returns the labels and the free text the owner answered q with.
func Picked(q proto.Question, answers []proto.QuestionAnswer) []string {
	picked := []string{}
	for _, answer := range answers {
		if answer.ID != q.ID {
			continue
		}
		for _, option := range q.Options {
			if slices.Contains(answer.Options, option.Key) {
				picked = append(picked, option.Label)
			}
		}
		if text := strings.TrimSpace(answer.Text); text != "" {
			picked = append(picked, text)
		}
	}
	return picked
}

// CheckAnswer reports whether the choice and the answers fit the request.
func CheckAnswer(r *proto.AgentRequest, choice string, answers []proto.QuestionAnswer) error {
	if !slices.ContainsFunc(r.Choices, func(c proto.RequestChoice) bool { return c.Key == choice }) {
		return errors.New("the request has no such choice")
	}
	if choice == agent.ChoiceAnswer {
		for _, q := range r.Questions {
			if len(Picked(q, answers)) == 0 {
				return errors.New("a question has no answer")
			}
		}
	}
	return nil
}

// Grants remembers what the owner allowed for longer than one call.
type Grants struct{ session, running map[string]bool }

func same(r *proto.AgentRequest) string { return string(r.Kind) + "\n" + r.Detail }

// Cover reports whether the owner has already allowed this.
func (g *Grants) Cover(r *proto.AgentRequest) bool {
	return !r.Risky && g.session[same(r)] || r.Kind == proto.RequestNetwork && (g.running[same(r)+"\n"+r.Reason] || g.shown(r))
}

// shown reports whether the request is for a host that stood in the command the
// owner has just allowed.
func (g *Grants) shown(r *proto.AgentRequest) bool {
	command := same(&proto.AgentRequest{Kind: proto.RequestCommand, Detail: r.Reason})
	return (g.running[command] || g.session[command]) &&
		regexp.MustCompile(`(^|[^\w.-])`+regexp.QuoteMeta(r.Detail)+`($|[^\w.-])`).MatchString(r.Reason)
}

// Add keeps the choice. A command opens many connections to one host, so what was
// allowed once stays open to that command until it ends.
func (g *Grants) Add(r *proto.AgentRequest, choice string) {
	if g.session == nil {
		g.session, g.running = map[string]bool{}, map[string]bool{}
	}
	if choice == agent.ChoiceSession {
		g.session[same(r)] = true
	}
	if choice == agent.ChoiceSession || choice == agent.ChoiceOnce {
		switch r.Kind {
		case proto.RequestNetwork:
			g.running[same(r)+"\n"+r.Reason] = true
		case proto.RequestCommand:
			g.running[same(r)] = true // for shown; the command itself is asked about again
		}
	}
}

// Ended forgets what was allowed to a command while it ran. The same push again
// is another push.
func (g *Grants) Ended(command string) {
	maps.DeleteFunc(g.running, func(key string, _ bool) bool { return strings.Contains(key, command) })
}

func (g *Grants) EndTurn() { clear(g.running) }
