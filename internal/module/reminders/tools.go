package reminders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/when"
	"github.com/veqri/veqri/internal/proto"
)

// Tools lets the assistant keep the list.
func (m *Module) Tools() []core.Tool {
	return []core.Tool{{
		Name: "reminder_add",
		Description: "Remind the owner of something at a time, or keep it as a thing to do when no time was named. " +
			"It reminds once and cannot repeat.",
		Schema: json.RawMessage(`{"type":"object","properties":{
"text":{"type":"string","description":"What to remind of, in the owner's language, without the time"},
"due":{"type":"string","description":"Local time of the owner, ISO 8601, for example 2026-12-25T15:00. Leave it out when no time was named."}},
"required":["text"],"additionalProperties":false}`),
		Call: m.addTool,
	}, {
		Name:        "reminders_list",
		Description: "The owner's open reminders and things to do, with their ids, and the current time.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Call:        m.listTool,
	}, {
		Name:        "reminder_done",
		Description: "Mark a reminder as done. Take the id from reminders_list.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
		Call:        m.doneTool,
	}}
}

func (m *Module) addTool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	var in struct{ Text, Due string }
	if json.Unmarshal(args, &in) != nil {
		return core.ToolResult{Text: "Not saved: the arguments are not valid."}, nil
	}
	now := m.now()
	var due *time.Time
	if in.Due != "" {
		at, date, err := when.ISO(in.Due, now.Location())
		if date {
			at = time.Date(at.Year(), at.Month(), at.Day(), 9, 0, 0, 0, at.Location())
		}
		switch {
		case err != nil:
			return core.ToolResult{Text: "Not saved: " + err.Error() + ". It is " + when.Stamp(now) + "."}, nil
		case at.Before(now):
			return core.ToolResult{Text: fmt.Sprintf("Not saved: %s is in the past. It is %s.", in.Due, when.Stamp(now))}, nil
		}
		due = &at
	}
	receipt, err := m.add(ctx, in.Text, due)
	return m.answer("Saved. The owner sees: "+receipt.Title+".", err)
}

func (m *Module) listTool(ctx context.Context, _ json.RawMessage) (core.ToolResult, error) {
	open, err := m.open(ctx)
	if err != nil {
		return core.ToolResult{}, err
	}
	now := m.now()
	var text strings.Builder
	fmt.Fprintf(&text, "It is %s.\n", when.Stamp(now))
	if len(open) == 0 {
		text.WriteString("No open reminders.\n")
	}
	for _, r := range open {
		due := "no time"
		if r.Due != nil {
			due = r.Due.In(now.Location()).Format("Mon 2006-01-02 15:04")
		}
		fmt.Fprintf(&text, "%s | %s | %s\n", r.ID, due, r.Text)
	}
	return core.ToolResult{Text: text.String()}, nil
}

func (m *Module) doneTool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	var in struct{ ID string }
	if json.Unmarshal(args, &in) != nil {
		return core.ToolResult{Text: "Nothing changed: the arguments are not valid."}, nil
	}
	_, err := m.done(ctx, in.ID)
	return m.answer("Marked as done.", err)
}

// answer turns a refusal into words for the model.
func (m *Module) answer(success string, err error) (core.ToolResult, error) {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return core.ToolResult{Text: "Nothing changed: " + known.Message}, nil
	}
	if err != nil {
		return core.ToolResult{}, err
	}
	return core.ToolResult{Text: success}, nil
}
