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
			"It reminds once: say so when the owner wanted a repeat. With an id it changes that reminder instead, and what you leave out stays.",
		Schema: json.RawMessage(`{"type":"object","properties":{
"text":{"type":"string","description":"What to remind of, in the owner's own words, not translated, without the time"},
"due":{"type":"string","description":"` + when.Format + `. Morning is 09:00, afternoon 14:00, evening 19:00, a day alone 09:00. Leave it out when neither a day nor a time was named."},
"id":{"type":"string","description":"Only to change a reminder: its id from the screen or from reminders_list. To move or postpone it by some time, add that to the time it has: read reminders_list first."}},
"additionalProperties":false}`),
		Call: m.addTool,
	}, {
		Name:        "reminders_list",
		Description: "The owner's open reminders and things to do, with their ids, and the current time.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Call:        m.listTool,
	}, {
		Name:        "reminder_done",
		Description: "Take a reminder off the list: it is done or no longer wanted. The id is on the screen or in reminders_list.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
		Call:        m.doneTool,
	}}
}

func (m *Module) addTool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	var in struct{ ID, Text, Due string }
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
	var r reminder
	var err error
	if in.ID == "" {
		r, err = m.add(ctx, in.Text, due)
	} else {
		r, err = m.edit(ctx, in.ID, in.Text, due)
	}
	if r.Due == nil {
		return m.answer("Saved as a thing to do.", err)
	}
	return m.answer("Saved for "+when.Stamp(r.Due.In(now.Location()))+".", err)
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
	return m.answer("Taken off the list.", err)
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
