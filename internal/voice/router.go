package voice

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

// phrase is what was said or typed.
type phrase struct {
	text     string
	stranger bool // only somebody else was heard
}

// route decides what a phrase means. No model takes part, so the same words on
// the same screen always do the same.
func (s *Service) route(ctx context.Context, purpose string, where proto.VoiceContext, said phrase) (proto.VoiceResult, error) {
	result, err := s.decide(ctx, purpose, where, said)
	if err != nil {
		return proto.VoiceResult{}, err
	}
	if result.Text == "" {
		result.Text = said.text
	}
	return result, nil
}

func (s *Service) decide(ctx context.Context, purpose string, where proto.VoiceContext, said phrase) (proto.VoiceResult, error) {
	if purpose == purposeChat {
		return s.ask(ctx, where, said)
	}
	if where.RequestID != "" {
		if result, ok, err := s.answer(ctx, where, said); ok || err != nil {
			return result, err
		}
	}
	if id, rest, ok := addressed(said.text); ok {
		if progress[plain(rest)] {
			return proto.VoiceResult{Open: &proto.Link{Screen: proto.ScreenAgents}}, nil
		}
		return s.start(ctx, id, rest, where, said)
	}
	if where.TaskID != "" {
		draft, err := s.o.Tasks.DraftFollow(ctx, where.TaskID, said.text)
		return s.offer(draft, said, err)
	}
	if where.Screen == string(proto.ScreenAgents) && where.ProjectID != "" {
		draft, err := s.o.Tasks.DraftStart(ctx, where.Agent, where.ProjectID, said.text)
		return s.offer(draft, said, err)
	}
	to, asked, known := place(said.text)
	// On the map "домой" asks for the way home.
	if to.Screen == proto.ScreenHome && !strings.HasPrefix(where.Path, "maps") {
		asked = true
	}
	if known && (asked || where.Path == "") {
		return proto.VoiceResult{Open: &to}, nil
	}
	if where.Path != "" {
		if result, ok, err := s.o.Modules.Talk(ctx, where, said.text); ok || err != nil {
			return result, err
		}
	}
	if known {
		return proto.VoiceResult{Open: &to}, nil
	}
	return s.ask(ctx, where, said)
}

func (s *Service) ask(ctx context.Context, where proto.VoiceContext, said phrase) (proto.VoiceResult, error) {
	_, err := s.o.Assistant.Ask(core.WithWhere(ctx, where), said.text)
	return proto.VoiceResult{Open: &proto.Link{Screen: proto.ScreenChat}}, err
}

// offer keeps the draft and shows its plan. What only a stranger said never
// starts by itself.
func (s *Service) offer(draft core.Draft, said phrase, err error) (proto.VoiceResult, error) {
	if err != nil {
		return proto.VoiceResult{}, err
	}
	if said.stranger {
		draft.Plan.Confirm = "tap"
	}
	plan := s.o.Plans.Add(draft)
	return proto.VoiceResult{Plan: &plan}, nil
}

// answer deals with the agent's question on the screen. ok is false when the
// phrase is no answer.
func (s *Service) answer(ctx context.Context, where proto.VoiceContext, said phrase) (result proto.VoiceResult, ok bool, err error) {
	task, err := s.o.Tasks.Detail(ctx, where.TaskID)
	if err != nil {
		return result, false, err
	}
	request := task.Request
	if request == nil || request.ID != where.RequestID {
		// The wearer has not seen the question that is open now, if there is one.
		if verdict(said.text, nil) != "" {
			return result, false, s.fail(proto.Expired, "На этот вопрос уже ответили.", "This question is already answered.")
		}
		return result, false, nil
	}
	if len(request.Questions) > 0 {
		return s.reply(task, said)
	}
	key := verdict(said.text, request.Choices)
	at := slices.IndexFunc(request.Choices, func(c proto.RequestChoice) bool { return c.Key == key })
	if at < 0 && key == agent.ChoiceStop { // refusing is the closest thing
		at = slices.IndexFunc(request.Choices, func(c proto.RequestChoice) bool { return c.Key == agent.ChoiceDeny })
	}
	if at < 0 {
		if key == "" && !aboutPermission.MatchString(plain(said.text)) {
			return result, false, nil
		}
		return result, false, s.fail(proto.BadRequest,
			"Не понял ответ. Скажите «разреши один раз» или «запрети».", "That is not clear. Say “allow once” or “deny”.")
	}
	choice := request.Choices[at]
	if choice.Allows && request.Risky {
		return result, false, s.fail(proto.Denied,
			"Это рискованное действие. Разрешите его касанием.", "This is risky. Allow it with a tap.")
	}
	if choice.Allows && said.stranger {
		return result, false, s.fail(proto.Denied,
			"Похоже, это сказал кто-то другой. Разрешите касанием.", "Somebody else seems to have said that. Allow it with a tap.")
	}
	if err := s.o.Tasks.Answer(ctx, proto.TaskAnswer{RequestID: request.ID, Choice: choice.Key}); err != nil {
		return result, false, err
	}
	receipt := proto.Receipt{Title: s.t("Запрещено", "Denied"), Detail: request.Detail, Open: taskLink(task.ID)}
	if choice.Allows {
		receipt.Title = s.t("Разрешено", "Allowed")
	}
	return proto.VoiceResult{Receipt: &receipt}, true, nil
}

func taskLink(id string) *proto.Link { return &proto.Link{Screen: proto.ScreenAgents, ID: id} }

// reply prepares the answer to a question that is not about permission.
func (s *Service) reply(task proto.TaskDetail, said phrase) (proto.VoiceResult, bool, error) {
	request := *task.Request
	if len(request.Questions) > 1 {
		// All answers go to the agent together, so the client collects them: it
		// gets the bare text for the question on the screen.
		return proto.VoiceResult{Text: said.text}, true, nil
	}
	question := request.Questions[0]
	answer, shown := proto.QuestionAnswer{ID: question.ID}, said.text
	if i := option(said.text, question.Options); i >= 0 {
		answer.Options, shown = []string{question.Options[i].Key}, question.Options[i].Label
	} else if question.Free {
		answer.Text = said.text
	} else {
		var labels []string
		for _, o := range question.Options {
			labels = append(labels, o.Label)
		}
		all := strings.Join(labels, ", ")
		return proto.VoiceResult{}, false, s.fail(proto.BadRequest, "Назовите один из ответов: "+all, "Say one of the answers: "+all)
	}
	draft := core.Draft{
		Plan: proto.Plan{
			Title:     s.t("Ответ → ", "Answer → ") + task.Project,
			Text:      shown,
			Detail:    question.Text,
			Confirm:   "auto",
			Countdown: s.o.Settings.Get().Countdown,
		},
		Run: func(ctx context.Context, _ string) (proto.Outcome, error) {
			err := s.o.Tasks.Answer(ctx, proto.TaskAnswer{RequestID: request.ID, Choice: agent.ChoiceAnswer, Answers: []proto.QuestionAnswer{answer}})
			if err != nil {
				return proto.Outcome{}, err
			}
			return proto.Outcome{Receipt: &proto.Receipt{Title: s.t("Ответ передан", "Answer sent"), Open: taskLink(task.ID)}}, nil
		},
	}
	result, err := s.offer(draft, said, nil)
	return result, true, err
}

// start prepares a new task. The project is the one that was named, else the one
// on the screen, else the one used last.
func (s *Service) start(ctx context.Context, id proto.AgentID, text string, where proto.VoiceContext, said phrase) (proto.VoiceResult, error) {
	found, rest, sure, err := s.o.Projects.Match(ctx, text)
	if err != nil {
		return proto.VoiceResult{}, err
	}
	if sure {
		text = sentence(rest)
	}
	if plain(text) == "" {
		return proto.VoiceResult{}, s.fail(proto.BadRequest,
			"Скажите после имени, что сделать.", "Say what to do after the name.")
	}
	if len(found) == 0 {
		if found, sure, err = s.likely(ctx, where, text); err != nil {
			return proto.VoiceResult{}, err
		}
	}
	draft, err := s.o.Tasks.DraftStart(ctx, id, found[0].ID, text)
	if err == nil && !sure {
		draft.Plan.Confirm = "tap"
		place := func(c proto.Choice) int {
			if at := slices.IndexFunc(found, func(p proto.Project) bool { return p.ID == c.ID }); at >= 0 {
				return at
			}
			return len(found)
		}
		draft.Plan.Choices = slices.SortedStableFunc(slices.Values(draft.Plan.Choices), func(a, b proto.Choice) int {
			return place(a) - place(b)
		})
	}
	return s.offer(draft, said, err)
}

// likely returns the projects for a task that names none, best first.
func (s *Service) likely(ctx context.Context, where proto.VoiceContext, text string) (found []proto.Project, sure bool, err error) {
	all, err := s.o.Projects.List(ctx)
	if err != nil {
		return nil, false, err
	}
	if len(all) == 0 {
		return nil, false, s.fail(proto.NotFound, "Нет ни одного проекта. Добавьте его на компьютере.", "There are no projects. Add one on the computer.")
	}
	all = byUse(all)
	onScreen := where.ProjectID
	if onScreen == "" && where.TaskID != "" {
		task, err := s.o.Tasks.Detail(ctx, where.TaskID)
		if err != nil {
			return nil, false, err
		}
		onScreen = task.ProjectID
	}
	if at := slices.IndexFunc(all, func(p proto.Project) bool { return p.ID == onScreen }); at >= 0 {
		return all[at : at+1], true, nil
	}
	// A project was meant, and it is none that is known by this name.
	if someProject.MatchString(plain(text)) {
		return all, len(all) == 1, nil
	}
	return all, len(all) == 1 || all[0].LastUsed != nil, nil
}

// byUse returns the projects used last first.
func byUse(projects []proto.Project) []proto.Project {
	at := func(p proto.Project) time.Time {
		if p.LastUsed == nil {
			return time.Time{}
		}
		return *p.LastUsed
	}
	return slices.SortedStableFunc(slices.Values(projects), func(a, b proto.Project) int { return at(b).Compare(at(a)) })
}
