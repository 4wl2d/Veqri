package claude

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

// line handles one message of the process. Kinds it does not know are ignored:
// every version of Claude Code adds some.
func (s *session) line(data []byte) {
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &kind) != nil {
		return
	}
	switch kind.Type {
	case "system":
		handle(data, s.system)
	case "stream_event":
		handle(data, s.partial)
	case "assistant", "user":
		handle(data, s.message)
	case "command_lifecycle":
		handle(data, s.lifecycle)
	case "result":
		handle(data, s.result)
	case "control_request":
		handle(data, s.request)
	case "control_cancel_request":
		handle(data, s.cancelled)
	case "control_response":
		handle(data, s.response)
	}
}

func handle[T any](data []byte, use func(T)) {
	var message T
	if json.Unmarshal(data, &message) == nil {
		use(message)
	}
}

type systemMessage struct {
	Subtype      string   `json:"subtype"`
	SessionID    string   `json:"session_id"`
	Capabilities []string `json:"capabilities"`
}

func (s *session) system(m systemMessage) {
	if m.Subtype != "init" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turn, s.begun = true, true // also when a command in the background wakes it up
	if s.steers = slices.Contains(m.Capabilities, "msg_lifecycle_v1"); !s.steers {
		clear(s.unread)
	}
	if m.SessionID != "" && m.SessionID != s.thread {
		s.thread = m.SessionID
		s.events.Put(agent.Event{Kind: agent.EventThread, Text: s.thread})
	}
}

type partialMessage struct {
	Parent string `json:"parent_tool_use_id"`
	Event  struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
}

func (s *session) partial(m partialMessage) {
	if m.Parent == "" && m.Event.Type == "content_block_delta" && m.Event.Delta.Type == "text_delta" {
		s.events.Put(agent.Event{Kind: agent.EventDelta, Text: m.Event.Delta.Text})
	}
}

type chatMessage struct {
	Type    string `json:"type"`
	Parent  string `json:"parent_tool_use_id"` // set for the work of a helper
	Error   string `json:"error"`              // the text is an error, the result repeats it
	Message struct {
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
		} `json:"content"`
	} `json:"message"`
}

func (s *session) message(m chatMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, block := range m.Message.Content {
		switch block.Type {
		case "text":
			if m.Type == "assistant" && m.Parent == "" && m.Error == "" && strings.TrimSpace(block.Text) != "" {
				s.last = block.Text
				s.events.Put(agent.Event{Kind: agent.EventMessage, Text: block.Text})
			}
		case "tool_use":
			step := describe(block.Name, block.Input, s.dir)
			if step.text == "" {
				continue
			}
			s.steps[block.ID] = step
			if step.tool != "" {
				s.events.Put(agent.Event{Kind: agent.EventTool, Text: step.tool})
			} else {
				s.events.Put(agent.Event{Kind: agent.EventActivity, Log: step.kind, Text: step.text})
			}
		case "tool_result":
			step, ok := s.steps[block.ToolUseID]
			delete(s.steps, block.ToolUseID)
			if step.kind == proto.LogCommand {
				s.grants.Ended(step.text)
			}
			switch {
			case !ok:
			case !s.refused[block.ToolUseID]:
				s.events.Put(agent.Event{Kind: agent.EventLog, Log: step.kind, Text: step.text})
			case s.turn && len(s.steps) == 0: // it did not run and must not look as if it did
				s.events.Put(agent.Event{Kind: agent.EventActivity})
			}
		}
	}
}

type lifecycleMessage struct {
	Command string `json:"command_uuid"`
	State   string `json:"state"`
}

func (s *session) lifecycle(m lifecycleMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch m.State {
	case "started":
		delete(s.unread, m.Command)
		s.begun = true
	case "cancelled", "discarded", "refused":
		if !s.unread[m.Command] {
			return
		}
		delete(s.unread, m.Command)
		if s.turn && !s.begun && len(s.unread) == 0 {
			s.finish(agent.Event{Kind: agent.EventStopped}) // before it began, so no result follows
		}
	}
}

type resultMessage struct {
	Subtype  string   `json:"subtype"`
	IsError  bool     `json:"is_error"` // a failed sign-in is a "success" with this set
	Result   string   `json:"result"`
	Errors   []string `json:"errors"`
	Terminal string   `json:"terminal_reason"`
}

func (s *session) result(m resultMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := m.IsError || m.Subtype != "success"
	begun := s.begun
	s.begun = false
	reason := cmp.Or(m.Result, strings.Join(m.Errors, "\n"), m.Subtype)
	switch {
	case !s.turn:
		if failed {
			s.problem = reason
		}
	case failed && (s.stopping || strings.HasPrefix(m.Terminal, "aborted")):
		s.finish(agent.Event{Kind: agent.EventStopped})
	case begun && len(s.unread) > 0:
		// What it has not read yet begins another turn at once.
	case failed:
		s.finish(agent.Event{Kind: agent.EventFailed, Text: reason})
	default:
		s.finish(agent.Event{Kind: agent.EventDone, Text: cmp.Or(m.Result, s.last)})
	}
}

type controlRequest struct {
	ID      string `json:"request_id"`
	Request struct {
		Subtype    string          `json:"subtype"`
		Tool       string          `json:"tool_name"`
		Input      json.RawMessage `json:"input"`
		ToolUseID  string          `json:"tool_use_id"`
		Reason     string          `json:"decision_reason"`
		ReasonType string          `json:"decision_reason_type"`
	} `json:"request"`
}

func (s *session) request(m controlRequest) {
	switch m.Request.Subtype {
	case "can_use_tool":
		s.permission(m)
	case "hook_callback":
		var hook struct {
			Tool  string          `json:"tool_name"`
			Input json.RawMessage `json:"tool_input"`
		}
		body := map[string]any{}
		if json.Unmarshal(m.Request.Input, &hook) != nil || guard(hook.Tool, hook.Input, s.dir) {
			body["hookSpecificOutput"] = map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "ask"}
		}
		_ = s.respond(m.ID, body)
	default:
		// Without an answer the agent would wait for ever.
		_ = s.process.Write(map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "error", "request_id": m.ID, "error": "not supported",
		}})
	}
}

// permission asks the owner, unless the answer is known.
func (s *session) permission(m controlRequest) {
	if s.talk {
		_ = s.respond(m.ID, map[string]any{"behavior": "deny", "message": "This tool is not available."})
		return
	}
	reason := m.Request.Reason
	if m.Request.ReasonType == "hook" {
		reason = "" // our own guard
	}
	s.mu.Lock()
	var r *proto.AgentRequest
	if in := decode(m.Request.Input); m.Request.Tool == "AskUserQuestion" && len(in.Questions) > 0 {
		r = question(in)
	} else {
		var running []string
		for _, step := range s.steps {
			if step.kind == proto.LogCommand {
				running = append(running, step.text)
			}
		}
		slices.Sort(running)
		r = permission(m.Request.Tool, m.Request.Input, reason, s.dir, running)
	}
	if s.grants.Cover(r) {
		s.mu.Unlock()
		_ = s.respond(m.ID, allow(m.Request.Input))
		return
	}
	defer s.mu.Unlock()
	c := call{id: m.ID, toolUse: m.Request.ToolUseID, input: m.Request.Input}
	for _, other := range s.open {
		if other.Kind == r.Kind && other.Detail == r.Detail && other.Reason == r.Reason {
			other.calls = append(other.calls, c)
			return
		}
	}
	s.open[r.ID] = &openRequest{AgentRequest: r, calls: []call{c}}
	s.events.Put(agent.Event{Kind: agent.EventRequest, Request: r})
}

type cancelMessage struct {
	ID string `json:"request_id"`
}

// cancelled handles a request that the agent takes back.
func (s *session) cancelled(m cancelMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.open {
		r.calls = slices.DeleteFunc(r.calls, func(c call) bool { return c.id == m.ID })
		if len(r.calls) == 0 {
			s.withdraw(id)
		}
	}
}

type controlResponse struct {
	Response struct {
		Subtype string          `json:"subtype"`
		ID      string          `json:"request_id"`
		Body    json.RawMessage `json:"response"`
		Error   string          `json:"error"`
	} `json:"response"`
}

func (s *session) response(m controlResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := s.replies[m.Response.ID]
	delete(s.replies, m.Response.ID)
	if answer == nil {
		return
	}
	if m.Response.Subtype == "success" {
		answer <- reply{body: m.Response.Body}
	} else {
		answer <- reply{err: errors.New(cmp.Or(m.Response.Error, "claude refused the request"))}
	}
}
