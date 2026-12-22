package claude

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"

	"github.com/veqri/veqri/internal/agent/cli"
	"github.com/veqri/veqri/internal/proto"
)

// input holds the arguments of the built-in tools that matter to the owner.
type input struct {
	Command      string `json:"command"`
	Unsandboxed  bool   `json:"dangerouslyDisableSandbox"`
	Description  string `json:"description"`
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Path         string `json:"path"`
	Pattern      string `json:"pattern"`
	URL          string `json:"url"`
	Host         string `json:"host"`
	Query        string `json:"query"`
	Plan         string `json:"plan"`
	Subject      string `json:"subject"`
	Skill        string `json:"skill"`
	Todos        []struct {
		Content string `json:"content"`
	} `json:"todos"`
	Questions []struct {
		Question    string       `json:"question"`
		Options     []cli.Option `json:"options"`
		MultiSelect bool         `json:"multiSelect"`
	} `json:"questions"`
}

func decode(raw json.RawMessage) input {
	var in input
	_ = json.Unmarshal(raw, &in) // a field with another type stays empty
	return in
}

func (in input) file() string { return cmp.Or(in.FilePath, in.NotebookPath, in.Path) }

// step is what the owner sees of a tool call. tool is the name of a tool that is
// not about the project's files.
type step struct {
	kind proto.LogKind
	text string
	tool string
}

func describe(name string, raw json.RawMessage, dir string) step {
	in := decode(raw)
	switch name {
	case "Bash":
		return step{kind: proto.LogCommand, text: in.Command}
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return step{kind: proto.LogEdit, text: cli.Rel(in.file(), dir)}
	case "Read":
		return step{kind: proto.LogRead, text: cli.Rel(in.file(), dir)}
	case "Grep", "Glob":
		return step{kind: proto.LogSearch, text: in.Pattern}
	case "WebSearch":
		return step{kind: proto.LogSearch, text: in.Query, tool: "web_search"}
	case "WebFetch":
		return step{kind: proto.LogRead, text: in.URL, tool: "web_fetch"}
	case "TodoWrite":
		var plan []string
		for _, todo := range in.Todos {
			plan = append(plan, todo.Content)
		}
		return step{kind: proto.LogPlan, text: strings.Join(plan, "\n")}
	case "TaskCreate":
		return step{kind: proto.LogPlan, text: in.Subject}
	case "Agent", "Task":
		return step{kind: proto.LogNote, text: in.Description}
	case "Skill":
		return step{kind: proto.LogNote, text: in.Skill}
	}
	if server, tool, ok := mcpTool(name); ok {
		return step{kind: proto.LogNote, text: server + "." + tool, tool: tool}
	}
	return step{}
}

// mcpTool splits "mcp__server__tool".
func mcpTool(name string) (server, tool string, ok bool) {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "__")
}

// question turns AskUserQuestion into questions. Their ids are their numbers.
func question(in input) *proto.AgentRequest {
	var questions []proto.Question
	for i, q := range in.Questions {
		questions = append(questions, cli.Question(strconv.Itoa(i+1), q.Question, q.Options, q.MultiSelect))
	}
	return cli.NewQuestion(questions)
}

// permission describes what the owner is asked to allow. running holds the
// commands that are running now.
func permission(name string, raw json.RawMessage, reason, dir string, running []string) *proto.AgentRequest {
	in := decode(raw)
	r := proto.AgentRequest{Kind: proto.RequestOther, Reason: printable(reason)}
	switch name {
	case "Bash":
		r.Kind, r.Detail, r.Reason = proto.RequestCommand, in.Command, in.Description
		r.Risky = cli.RiskyCommand(in.Command, dir, dir)
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		r.Kind, r.Detail = proto.RequestEdit, in.file()
		r.Risky = cli.RiskyWrite(in.file(), dir)
	case "Read", "Grep", "Glob":
		r.Detail = cmp.Or(in.file(), in.Pattern)
		r.Risky = cli.RiskyRead(r.Detail)
	case "WebFetch", "WebSearch":
		r.Kind, r.Detail = proto.RequestNetwork, cmp.Or(in.URL, in.Query)
	case "SandboxNetworkAccess":
		// Only the host is known, so the command that wants it is the reason.
		r.Kind, r.Detail, r.Reason = proto.RequestNetwork, in.Host, strings.Join(running, "\n")
		for _, command := range running {
			r.Risky = r.Risky || cli.RiskyCommand(command, dir, dir)
		}
	case "ExitPlanMode":
		r.Detail = in.Plan
	default:
		r.Risky = true
		if server, tool, ok := mcpTool(name); ok {
			name, r.Risky = server+"."+tool, cli.RiskyTool(tool)
		}
		r.Detail = name
		var arguments bytes.Buffer
		if json.Compact(&arguments, raw) == nil && arguments.Len() > len("{}") {
			r.Detail += "\n" + arguments.String()
		}
	}
	return cli.NewRequest(r)
}

// guard reports whether a call must be a question whatever the settings allow.
func guard(name string, raw json.RawMessage, dir string) bool {
	in := decode(raw)
	switch name {
	case "Bash":
		return in.Unsandboxed
	case "WebFetch":
		return true
	default:
		return cli.RiskyWrite(in.file(), dir)
	}
}

func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' {
			return -1
		}
		return r
	}, text)
}
