package listen

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

const projectChoices = 5

// follow turns a follow-up into something real. Notes and reminders are stored
// at once; an event or a task becomes a plan that the owner confirms.
func (s *Service) follow(ctx context.Context, _ core.Client, body json.RawMessage) (any, error) {
	var in proto.ItemID
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, proto.Fail(proto.BadRequest, s.text("Не понял запрос.", "The request is not readable."))
	}
	s.mu.Lock()
	c := s.talk
	found := c.followUp(in.ID)
	if found == nil {
		s.mu.Unlock()
		return nil, proto.Fail(proto.NotFound, s.text("Этого дела уже нет.", "This item is gone."))
	}
	f := *found
	s.mu.Unlock()
	if f.Done {
		return s.already(f), nil
	}
	switch f.Kind {
	case kindNote:
		return s.once(ctx, c, f, func() (proto.Outcome, error) {
			receipt, err := s.Keeper.AddNote(ctx, f.Text)
			return proto.Outcome{Receipt: &receipt}, err
		})
	case kindReminder:
		return s.once(ctx, c, f, func() (proto.Outcome, error) {
			receipt, err := s.Keeper.AddReminder(ctx, f.Text, f.When)
			return proto.Outcome{Receipt: &receipt}, err
		})
	case kindEvent:
		length := time.Duration(cmp.Or(f.Minutes, 60)) * time.Minute
		draft, err := s.Calendar.PlanCreate(ctx, proto.Event{Title: f.Text, Start: *f.When, End: f.When.Add(length)})
		return s.offer(c, f, draft, err)
	default:
		draft, err := s.task(ctx, f)
		return s.offer(c, f, draft, err)
	}
}

func (s *Service) already(f followUp) proto.Outcome {
	return proto.Outcome{Receipt: &proto.Receipt{Title: s.text("Уже сделано", "Already done"), Detail: f.Text}}
}

// followUp finds a follow-up of the summary; s.mu is held.
func (c *conversation) followUp(id string) *followUp {
	if c == nil || c.summary == nil {
		return nil
	}
	for i := range c.summary.FollowUps {
		if c.summary.FollowUps[i].ID == id {
			return &c.summary.FollowUps[i]
		}
	}
	return nil
}

// offer adds the plan and marks the follow-up when the plan has run.
func (s *Service) offer(c *conversation, f followUp, draft core.Draft, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	run := draft.Run
	draft.Run = func(ctx context.Context, choice string) (proto.Outcome, error) {
		return s.once(ctx, c, f, func() (proto.Outcome, error) { return run(ctx, choice) })
	}
	plan := s.Plans.Add(draft)
	return proto.Outcome{Plan: &plan}, nil
}

// once runs do unless the follow-up is done, also when it is tapped twice.
func (s *Service) once(ctx context.Context, c *conversation, f followUp, do func() (proto.Outcome, error)) (proto.Outcome, error) {
	if !s.mark(ctx, c, f.ID, true) {
		return s.already(f), nil
	}
	outcome, err := do()
	if err != nil {
		s.mark(context.WithoutCancel(ctx), c, f.ID, false)
		return proto.Outcome{}, err
	}
	return outcome, nil
}

// mark changes Done and reports whether it was different before.
func (s *Service) mark(ctx context.Context, c *conversation, id string, done bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := c.followUp(id)
	if f == nil || f.Done == done {
		return false
	}
	f.Done = done
	if err := s.save(ctx, c); err != nil {
		s.Log.Error("save a follow-up", "error", err)
	}
	s.Bus.Changed(topic)
	return true
}

// task prepares work for an agent. The words come from a conversation, so it
// never starts without a tap.
func (s *Service) task(ctx context.Context, f followUp) (core.Draft, error) {
	projects, _, _, err := s.Projects.Match(ctx, f.Text)
	if err == nil && len(projects) == 0 {
		projects, err = s.Projects.List(ctx)
	}
	if err != nil {
		return core.Draft{}, err
	}
	if len(projects) == 0 {
		return core.Draft{}, proto.Fail(proto.Unavailable, s.text("Нет проектов. Добавьте проект на компьютере.", "There are no projects. Add one on the computer."))
	}
	var ready *proto.AgentStatus
	for _, status := range s.Tasks.Agents(ctx) {
		if status.Ready {
			ready = &status
			break
		}
	}
	if ready == nil {
		return core.Draft{}, proto.Fail(proto.Unavailable, s.text("Codex и Claude недоступны. Проверьте вход на компьютере.", "Codex and Claude are not available. Check that they are signed in on the computer."))
	}
	var choices []proto.Choice
	for _, project := range projects[:min(len(projects), projectChoices)] {
		choices = append(choices, proto.Choice{ID: project.ID, Label: ready.Label + " → " + project.Name})
	}
	return core.Draft{
		Plan: proto.Plan{Title: choices[0].Label, Text: f.Text, Confirm: "tap", Choices: choices, Choice: choices[0].ID},
		Run: func(ctx context.Context, choice string) (proto.Outcome, error) {
			target := choices[0]
			for _, other := range choices {
				if other.ID == choice {
					target = other
				}
			}
			id, err := s.Tasks.Start(ctx, proto.TaskStart{Agent: ready.ID, ProjectID: target.ID, Text: f.Text})
			if err != nil {
				return proto.Outcome{}, err
			}
			return proto.Outcome{Receipt: &proto.Receipt{Title: s.text("Передано", "Handed over"), Detail: target.Label,
				Open: &proto.Link{Screen: proto.ScreenAgents, ID: id}}}, nil
		},
	}, nil
}
