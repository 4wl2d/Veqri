package codex

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/cli"
	"github.com/veqri/veqri/internal/proto"
)

// step is what the owner sees of an item of a turn. tool is set for a tool that
// is not about the project's files.
type step struct {
	kind  proto.LogKind
	texts []string
	tool  string
	paths []string // the files of a change, one per text
}

type item struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Status    string `json:"status"`
	Text      string `json:"text"`
	Questions []struct {
		Title   string   `json:"title"`
		Options []string `json:"options"`
	} `json:"questions"` // asked without waiting for the answer
	Command string   `json:"command"`
	Actions []action `json:"commandActions"`
	Changes []struct {
		Path string `json:"path"`
		Kind struct {
			Type string `json:"type"`
			Move string `json:"move_path"`
		} `json:"kind"`
	} `json:"changes"`
	Server string    `json:"server"`
	Tool   string    `json:"tool"`
	Result *struct{} `json:"result"` // of the tool
	Query  string    `json:"query"`
}

// action is what Codex makes of a part of a command.
type action struct {
	Type  string `json:"type"`
	Path  string `json:"path"`
	Query string `json:"query"`
}

func describe(i item, dir string) step {
	switch i.Type {
	case "commandExecution":
		return describeCommand(i, dir)
	case "fileChange":
		var s step
		s.kind = proto.LogEdit
		for _, change := range i.Changes {
			text := cli.Rel(change.Path, dir)
			if change.Kind.Type == "delete" {
				text = "rm " + text
			}
			s.texts, s.paths = append(s.texts, text), append(s.paths, change.Path)
			if change.Kind.Move != "" {
				s.texts, s.paths = append(s.texts, cli.Rel(change.Kind.Move, dir)), append(s.paths, change.Kind.Move)
			}
		}
		return s
	case "mcpToolCall":
		return step{kind: proto.LogNote, texts: []string{i.Server + "." + i.Tool}, tool: i.Tool}
	case "webSearch":
		return step{kind: proto.LogSearch, texts: []string{i.Query}, tool: "web_search"}
	}
	return step{}
}

// describeCommand tells a command that only looks at files from one that does
// something.
func describeCommand(i item, dir string) step {
	all := func(kinds ...string) bool {
		return !slices.ContainsFunc(i.Actions, func(a action) bool { return !slices.Contains(kinds, a.Type) })
	}
	var texts []string
	for _, action := range i.Actions {
		text := action.Query
		if text == "" {
			text = cli.Rel(action.Path, dir)
		}
		if text != "" && !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	found := []string{strings.Join(texts, ", ")}
	switch {
	case len(texts) == 0:
	case all("read"):
		return step{kind: proto.LogRead, texts: found}
	case all("read", "search", "listFiles"):
		return step{kind: proto.LogSearch, texts: found}
	}
	return step{kind: proto.LogCommand, texts: []string{cli.Unwrap(i.Command)}}
}

// notify handles a notification about the thread. Kinds it does not know are
// ignored: every version of Codex adds some.
func (s *session) notify(m message) {
	var params struct {
		Item  item   `json:"item"`
		Delta string `json:"delta"`
		Turn  struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"turn"`
		Plan []struct {
			Step string `json:"step"`
		} `json:"plan"`
		Request json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(m.Params, &params) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch m.Method {
	case "turn/started":
		// The answer to the last question, or another text instead of it, has arrived.
		s.withdraw(s.asked)
		s.running, s.turn, s.held = true, params.Turn.ID, nil
	case "item/agentMessage/delta":
		s.events.Put(agent.Event{Kind: agent.EventDelta, Text: params.Delta})
	case "item/started":
		s.began(params.Item)
	case "item/completed":
		s.ended(params.Item)
	case "turn/plan/updated":
		var steps []string
		for _, step := range params.Plan {
			steps = append(steps, step.Step)
		}
		// Every finished step repeats the plan.
		if plan := strings.Join(steps, "\n"); plan != s.plan {
			s.plan = plan
			s.events.Put(agent.Event{Kind: agent.EventLog, Log: proto.LogPlan, Text: plan})
		}
	case "serverRequest/resolved":
		for id, r := range s.open {
			before := len(r.calls)
			r.calls = slices.DeleteFunc(r.calls, func(call json.RawMessage) bool { return string(call) == string(params.Request) })
			if before > 0 && len(r.calls) == 0 {
				s.withdraw(id)
			}
		}
	case "turn/completed":
		if !s.running {
			return
		}
		switch params.Turn.Status {
		case "completed":
			done := agent.Event{Kind: agent.EventDone, Text: s.last}
			if s.asked != "" {
				s.running, s.turn, s.held = false, "", &done
				s.releaseLater()
				return
			}
			s.finish(done)
		case "interrupted":
			s.finish(agent.Event{Kind: agent.EventStopped})
		default:
			reason := "the turn failed"
			if params.Turn.Error != nil {
				reason = cmp.Or(params.Turn.Error.Message, reason)
			}
			s.finish(agent.Event{Kind: agent.EventFailed, Text: reason})
		}
	}
}

func (s *session) began(i item) {
	step := describe(i, s.options.Dir)
	if len(step.texts) == 0 {
		return
	}
	s.steps[i.ID] = step
	if step.tool != "" {
		s.events.Put(agent.Event{Kind: agent.EventTool, Text: step.tool})
	} else {
		s.events.Put(agent.Event{Kind: agent.EventActivity, Log: step.kind, Text: strings.Join(step.texts, ", ")})
	}
}

func (s *session) ended(i item) {
	if i.Type == "agentMessage" {
		if strings.TrimSpace(i.Text) == "" {
			return
		}
		if len(i.Questions) > 0 && s.options.Talk == nil {
			s.ask(i)
			return
		}
		s.last = i.Text
		s.events.Put(agent.Event{Kind: agent.EventMessage, Text: i.Text})
		return
	}
	delete(s.steps, i.ID)
	if i.Type == "commandExecution" {
		s.grants.Ended(cli.Unwrap(i.Command))
	}
	if i.Status == "declined" || i.Type == "mcpToolCall" && i.Status == "failed" && i.Result == nil {
		// The owner refused, so it did not run and must not look as if it did.
		if s.running && len(s.steps) == 0 {
			s.events.Put(agent.Event{Kind: agent.EventActivity})
		}
		return
	}
	step := describe(i, s.options.Dir)
	for _, text := range step.texts {
		if text != "" {
			s.events.Put(agent.Event{Kind: agent.EventLog, Log: step.kind, Text: text})
		}
	}
}

// ask handles a question that Codex shows without waiting for the answer.
func (s *session) ask(i item) {
	var questions []proto.Question
	for n, q := range i.Questions {
		var options []cli.Option
		for _, label := range q.Options {
			options = append(options, cli.Option{Label: label})
		}
		questions = append(questions, cli.Question(strconv.Itoa(n+1), q.Title, options, false))
	}
	r := cli.NewQuestion(questions)
	if s.asked != "" {
		if s.open[s.asked].Detail == r.Detail {
			return
		}
		s.withdraw(s.asked)
	}
	s.asked = r.ID
	s.open[r.ID] = &openRequest{AgentRequest: r}
	s.events.Put(agent.Event{Kind: agent.EventRequest, Request: r})
}

type permissions struct {
	FileSystem *struct {
		Entries []struct {
			Access string `json:"access"`
			Path   struct {
				Path    string `json:"path"`
				Pattern string `json:"pattern"`
				Value   struct {
					Kind    string `json:"kind"`
					Subpath string `json:"subpath"`
				} `json:"value"`
			} `json:"path"`
		} `json:"entries"`
		Read  []string `json:"read"`
		Write []string `json:"write"`
	} `json:"fileSystem"`
	Network *struct {
		Enabled bool `json:"enabled"`
	} `json:"network"`
}

// describe lists what is asked for, one thing in a line. Whether the network is
// risky depends on who gets it.
func (p permissions) describe(dir string) (kind proto.RequestKind, lines []string, risky bool) {
	kind = proto.RequestOther
	if p.Network != nil && p.Network.Enabled {
		kind = proto.RequestNetwork
		lines = append(lines, "network")
	}
	if p.FileSystem == nil {
		return kind, lines, risky
	}
	add := func(access, path string) {
		if access != "read" {
			kind = proto.RequestEdit
		}
		risky = risky || access != "read" && cli.RiskyWrite(path, dir) || cli.RiskyRead(path)
		lines = append(lines, access+" "+path)
	}
	for _, path := range p.FileSystem.Read {
		add("read", path)
	}
	for _, path := range p.FileSystem.Write {
		add("write", path)
	}
	for _, entry := range p.FileSystem.Entries {
		path := cmp.Or(entry.Path.Path, entry.Path.Pattern, strings.TrimSuffix(entry.Path.Value.Kind+"/"+entry.Path.Value.Subpath, "/"))
		add(entry.Access, path)
	}
	return kind, lines, risky
}

type requestParams struct {
	Item        string       `json:"itemId"`
	Kind        string       `json:"kind"`
	Reason      string       `json:"reason"`
	Command     string       `json:"command"`
	Cwd         string       `json:"cwd"`
	Additional  *permissions `json:"additionalPermissions"`
	NetworkHost *struct {
		Host string `json:"host"`
	} `json:"networkApprovalContext"`
	Root        string          `json:"grantRoot"`
	Permissions json.RawMessage `json:"permissions"`
	Questions   []struct {
		ID       string       `json:"id"`
		Question string       `json:"question"`
		Options  []cli.Option `json:"options"`
	} `json:"questions"`
	Server  string `json:"serverName"`
	Message string `json:"message"`
	Mode    string `json:"mode"`
	Meta    struct {
		Tool   string         `json:"tool_name"`
		Params map[string]any `json:"tool_params"`
	} `json:"_meta"`
	Schema struct {
		Required []string `json:"required"`
	} `json:"requestedSchema"`
}

// request handles a request for permission or for an answer.
func (s *session) request(server *server, m message) {
	var params requestParams
	if s.options.Talk != nil || json.Unmarshal(m.Params, &params) != nil {
		server.refuse(m.ID)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.describeRequest(m.Method, params)
	if r == nil {
		server.refuse(m.ID)
		return
	}
	if s.grants.Cover(r.AgentRequest) {
		_ = server.reply(m.ID, r.reply(agent.ChoiceOnce, nil))
		return
	}
	for _, other := range s.open {
		if len(other.calls) > 0 && other.Kind == r.Kind && other.Detail == r.Detail && other.Reason == r.Reason {
			other.calls = append(other.calls, m.ID)
			return
		}
	}
	r.calls = []json.RawMessage{m.ID}
	s.open[r.ID] = r
	s.events.Put(agent.Event{Kind: agent.EventRequest, Request: r.AgentRequest})
}

// describeRequest returns nil for a request that the owner cannot answer.
func (s *session) describeRequest(method string, params requestParams) *openRequest {
	switch method {
	case "item/commandExecution/requestApproval":
		return &openRequest{AgentRequest: s.commandRequest(params), reply: decision}
	case "item/fileChange/requestApproval":
		r := proto.AgentRequest{Kind: proto.RequestEdit, Reason: params.Reason}
		var lines []string
		step := s.steps[params.Item]
		for i, path := range step.paths {
			line := path
			if strings.HasPrefix(step.texts[i], "rm ") {
				line = "rm " + path
			}
			lines = append(lines, line)
			r.Risky = r.Risky || cli.RiskyWrite(path, s.options.Dir)
		}
		if params.Root != "" {
			lines = append(lines, "write "+params.Root)
			r.Risky = r.Risky || cli.RiskyWrite(params.Root, s.options.Dir)
		}
		r.Risky = r.Risky || len(lines) == 0
		r.Detail = strings.Join(lines, "\n")
		return &openRequest{AgentRequest: cli.NewRequest(r), reply: decision}
	case "item/permissions/requestApproval":
		var asked permissions
		if json.Unmarshal(params.Permissions, &asked) != nil {
			return nil
		}
		kind, lines, risky := asked.describe(s.options.Dir)
		risky = risky || asked.Network != nil // any command could reach any host
		return &openRequest{
			AgentRequest: cli.NewRequest(proto.AgentRequest{Kind: kind, Detail: strings.Join(lines, "\n"), Reason: params.Reason, Risky: risky}),
			reply: func(choice string, _ []proto.QuestionAnswer) any {
				granted := map[string]any{"permissions": struct{}{}, "scope": "turn"}
				if allows(choice) {
					granted["permissions"] = params.Permissions
				}
				return granted
			},
		}
	case "item/tool/requestUserInput":
		var questions []proto.Question
		for _, q := range params.Questions {
			questions = append(questions, cli.Question(q.ID, q.Question, q.Options, false))
		}
		return &openRequest{AgentRequest: cli.NewQuestion(questions), reply: func(choice string, answers []proto.QuestionAnswer) any {
			given := map[string]any{}
			for _, q := range questions {
				if choice == agent.ChoiceAnswer {
					given[q.ID] = map[string]any{"answers": cli.Picked(q, answers)}
				}
			}
			return map[string]any{"answers": given}
		}}
	case "mcpServer/elicitation/request":
		if params.Mode != "form" || len(params.Schema.Required) > 0 {
			return nil // there is no form to fill in on the glasses
		}
		return &openRequest{
			AgentRequest: cli.NewRequest(proto.AgentRequest{Kind: proto.RequestOther, Detail: params.toolCall(), Risky: true}),
			reply: func(choice string, _ []proto.QuestionAnswer) any {
				if allows(choice) {
					return map[string]any{"action": "accept", "content": struct{}{}}
				}
				return map[string]any{"action": "decline"}
			},
		}
	}
	return nil
}

// toolCall tells what a tool of an MCP server is about to do.
func (p requestParams) toolCall() string {
	if p.Meta.Tool == "" {
		return p.Server + "\n" + p.Message
	}
	lines := []string{p.Server + ": " + p.Meta.Tool}
	for _, name := range slices.Sorted(maps.Keys(p.Meta.Params)) {
		value, isText := p.Meta.Params[name].(string)
		if !isText {
			raw, _ := json.Marshal(p.Meta.Params[name])
			value = string(raw)
		}
		lines = append(lines, name+": "+value)
	}
	return strings.Join(lines, "\n")
}

func (s *session) commandRequest(params requestParams) *proto.AgentRequest {
	dir := s.options.Dir
	command := cli.Unwrap(params.Command)
	cwd := cmp.Or(params.Cwd, dir)
	r := proto.AgentRequest{
		Kind: proto.RequestCommand, Detail: command, Reason: params.Reason,
		Risky: cli.RiskyCommand(command, cwd, dir) || params.Kind != "" && params.Kind != "command", // such as typing into a running one
	}
	if cli.Real(cwd) != dir {
		r.Detail = "cd " + cwd + "\n" + command
	}
	if params.NetworkHost != nil {
		r.Kind, r.Detail, r.Reason = proto.RequestNetwork, params.NetworkHost.Host, r.Detail
	}
	if params.Additional != nil {
		_, lines, risky := params.Additional.describe(dir)
		r.Detail = strings.Join(append([]string{r.Detail}, lines...), "\n")
		r.Risky = r.Risky || risky
	}
	return cli.NewRequest(r)
}

func allows(choice string) bool { return choice == agent.ChoiceOnce || choice == agent.ChoiceSession }

// decision answers a request about a command or a change. What is allowed for
// the session is remembered here, see cli.Grants.
func decision(choice string, _ []proto.QuestionAnswer) any {
	if allows(choice) {
		return map[string]string{"decision": "accept"}
	}
	return map[string]string{"decision": "decline"}
}
