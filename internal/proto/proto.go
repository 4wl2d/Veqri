// Package proto holds the wire types of the VEQRI link, version 2.
// docs/PROTOCOL.md explains them; these definitions decide.
package proto

import (
	"encoding/json"
	"time"
)

const (
	Version     = 2
	Subprotocol = "veqri.v2"
	AuthPrefix  = "veqri.auth."

	CloseUnauthorized = 4401
	CloseRevoked      = 4403
	CloseReplaced     = 4409
	CloseVersion      = 4426
)

type Role string

const (
	RoleGlasses Role = "glasses"
	RolePhone   Role = "phone"
	RoleConsole Role = "console"
)

type Code string

const (
	BadRequest   Code = "bad_request"
	NotFound     Code = "not_found"
	Conflict     Code = "conflict"
	Unavailable  Code = "unavailable"
	PhoneOffline Code = "phone_offline"
	Busy         Code = "busy"
	Expired      Code = "expired"
	Denied       Code = "denied"
	Internal     Code = "internal"
)

// Error is a failure whose message may be shown to the owner.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

func Fail(code Code, message string) *Error { return &Error{Code: code, Message: message} }

type Request struct {
	ID   string          `json:"id"`
	Op   string          `json:"op"`
	Body json.RawMessage `json:"body,omitempty"`
}

type Response struct {
	Re    string          `json:"re"`
	OK    bool            `json:"ok"`
	Body  json.RawMessage `json:"body,omitempty"`
	Error *Error          `json:"error,omitempty"`
}

type TopicPush struct {
	Topic string          `json:"topic"`
	Rev   int64           `json:"rev"`
	Body  json.RawMessage `json:"body"`
}

type EventPush struct {
	Event string          `json:"event"`
	Body  json.RawMessage `json:"body"`
}

type Hello struct {
	Protocol int      `json:"protocol"`
	Role     Role     `json:"role"`
	App      string   `json:"app"`
	Lang     Lang     `json:"lang"`
	TZ       string   `json:"tz"`
	Topics   []string `json:"topics"`
}

type Welcome struct {
	Server   string    `json:"server"`
	Instance string    `json:"instance"`
	Now      time.Time `json:"now"`
	Protocol int       `json:"protocol"`
}

type Lang string

const (
	Russian Lang = "ru"
	English Lang = "en"
)

type AgentID string

const (
	Codex  AgentID = "codex"
	Claude AgentID = "claude"
)

type Settings struct {
	Lang        Lang   `json:"lang"`
	Speech      string `json:"speech"`
	Countdown   int    `json:"countdown"`
	Brain       string `json:"brain"`
	TranslateTo Lang   `json:"translateTo"`
	Hints       bool   `json:"hints"`
}

type Screen string

const (
	ScreenHome     Screen = "home"
	ScreenAgents   Screen = "agents"
	ScreenCalendar Screen = "calendar"
	ScreenChat     Screen = "chat"
	ScreenListen   Screen = "listen"
	ScreenView     Screen = "view"
)

type ModuleInfo struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Screen Screen `json:"screen"`
	Glance string `json:"glance,omitempty"`
	Badge  int    `json:"badge,omitempty"`
}

type Modules struct {
	Modules []ModuleInfo `json:"modules"`
}

type Link struct {
	Screen Screen `json:"screen"`
	ID     string `json:"id,omitempty"`
}

type Attention struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Open Link   `json:"open"`
}

type Weather struct {
	Temp  float64   `json:"temp"`
	Text  string    `json:"text"`
	Later string    `json:"later,omitempty"`
	At    time.Time `json:"at"`
}

type PhoneStatus struct {
	Online   bool `json:"online"`
	Battery  *int `json:"battery,omitempty"`
	Charging bool `json:"charging,omitempty"`
}

type Now struct {
	Next      *Event       `json:"next,omitempty"`
	Weather   *Weather     `json:"weather,omitempty"`
	Phone     *PhoneStatus `json:"phone,omitempty"`
	Attention []Attention  `json:"attention"`
}

type Project struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Aliases  []string   `json:"aliases"`
	LastUsed *time.Time `json:"lastUsed,omitempty"`
}

type AgentStatus struct {
	ID      AgentID `json:"id"`
	Label   string  `json:"label"`
	Ready   bool    `json:"ready"`
	Problem string  `json:"problem,omitempty"`
}

type Projects struct {
	Projects []Project     `json:"projects"`
	Agents   []AgentStatus `json:"agents"`
}

type TaskState string

const (
	TaskQueued      TaskState = "queued"
	TaskRunning     TaskState = "running"
	TaskWaiting     TaskState = "waiting"
	TaskDone        TaskState = "done"
	TaskFailed      TaskState = "failed"
	TaskCancelled   TaskState = "cancelled"
	TaskInterrupted TaskState = "interrupted"
)

// Active reports whether the agent still has work or a question open.
func (s TaskState) Active() bool {
	return s == TaskQueued || s == TaskRunning || s == TaskWaiting
}

type Task struct {
	ID        string     `json:"id"`
	Agent     AgentID    `json:"agent"`
	ProjectID string     `json:"projectId"`
	Project   string     `json:"project"`
	Title     string     `json:"title"`
	State     TaskState  `json:"state"`
	Activity  string     `json:"activity,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

type Tasks struct {
	Tasks []Task `json:"tasks"`
}

type LogKind string

const (
	LogYou     LogKind = "you"
	LogAgent   LogKind = "agent"
	LogCommand LogKind = "command"
	LogEdit    LogKind = "edit"
	LogRead    LogKind = "read"
	LogSearch  LogKind = "search"
	LogPlan    LogKind = "plan"
	LogNote    LogKind = "note"
)

type LogEntry struct {
	Seq  int64     `json:"seq"`
	At   time.Time `json:"at"`
	Kind LogKind   `json:"kind"`
	Text string    `json:"text"`
}

type RequestKind string

const (
	RequestCommand  RequestKind = "command"
	RequestEdit     RequestKind = "edit"
	RequestNetwork  RequestKind = "network"
	RequestQuestion RequestKind = "question"
	RequestOther    RequestKind = "other"
)

type RequestChoice struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Allows bool   `json:"allows"`
}

type QuestionOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type Question struct {
	ID      string           `json:"id"`
	Text    string           `json:"text"`
	Options []QuestionOption `json:"options"`
	Free    bool             `json:"free"`
	Multi   bool             `json:"multi"`
}

type AgentRequest struct {
	ID        string          `json:"id"`
	TaskID    string          `json:"taskId"`
	Kind      RequestKind     `json:"kind"`
	Title     string          `json:"title"`
	Detail    string          `json:"detail"`
	Reason    string          `json:"reason,omitempty"`
	Risky     bool            `json:"risky"`
	Choices   []RequestChoice `json:"choices"`
	Questions []Question      `json:"questions,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

type TaskDetail struct {
	Task
	Log             []LogEntry    `json:"log"`
	Request         *AgentRequest `json:"request,omitempty"`
	WaitingRequests int           `json:"waitingRequests"`
	Result          string        `json:"result,omitempty"`
	ResultLength    int           `json:"resultLength,omitempty"`
	Error           string        `json:"error,omitempty"`
}

type Event struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Start    time.Time  `json:"start"`
	End      time.Time  `json:"end"`
	AllDay   bool       `json:"allDay"`
	Place    string     `json:"place,omitempty"`
	Join     string     `json:"join,omitempty"`
	Notes    string     `json:"notes,omitempty"`
	Calendar string     `json:"calendar,omitempty"`
	People   []string   `json:"people,omitempty"`
	LeaveAt  *time.Time `json:"leaveAt,omitempty"`
	CanEdit  bool       `json:"canEdit"`
}

type Agenda struct {
	Events   []Event    `json:"events"`
	SyncedAt *time.Time `json:"syncedAt,omitempty"`
	Source   string     `json:"source"`
	Problem  string     `json:"problem,omitempty"`
}

type ChatMessage struct {
	ID    string    `json:"id"`
	Role  string    `json:"role"`
	Text  string    `json:"text"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
	Note  string    `json:"note,omitempty"`
}

type Chat struct {
	ID       string        `json:"id"`
	Busy     bool          `json:"busy"`
	Messages []ChatMessage `json:"messages"`
	Brain    AgentID       `json:"brain"`
}

type Caption struct {
	ID          string `json:"id"`
	Who         string `json:"who"`
	Text        string `json:"text"`
	Translation string `json:"translation,omitempty"`
	Final       bool   `json:"final"`
}

type Hint struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type FollowUp struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Kind string `json:"kind"`
	Done bool   `json:"done"`
}

type Summary struct {
	Text       string     `json:"text"`
	Agreements []string   `json:"agreements"`
	FollowUps  []FollowUp `json:"followUps"`
}

type Listen struct {
	Active    bool       `json:"active"`
	ID        string     `json:"id,omitempty"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	Translate bool       `json:"translate"`
	Captions  []Caption  `json:"captions"`
	Hint      *Hint      `json:"hint,omitempty"`
	Summary   *Summary   `json:"summary,omitempty"`
	Busy      string     `json:"busy,omitempty"`
}

type Action struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Confirm bool   `json:"confirm,omitempty"`
}

type Row struct {
	ID      string   `json:"id"`
	Lead    string   `json:"lead,omitempty"`
	Title   string   `json:"title"`
	Meta    string   `json:"meta,omitempty"`
	Open    string   `json:"open,omitempty"`
	Actions []Action `json:"actions,omitempty"`
}

type Image struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	PNG    []byte `json:"png"`
}

type View struct {
	Path    string   `json:"path"`
	Title   string   `json:"title"`
	Status  string   `json:"status,omitempty"`
	Body    string   `json:"body,omitempty"`
	Rows    []Row    `json:"rows,omitempty"`
	Actions []Action `json:"actions,omitempty"`
	Talk    string   `json:"talk,omitempty"`
	Image   *Image   `json:"image,omitempty"`
	Needs   []string `json:"needs,omitempty"`
	Empty   string   `json:"empty,omitempty"`
}

type Receipt struct {
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Open   *Link  `json:"open,omitempty"`
}

type Choice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type Plan struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Text      string   `json:"text"`
	Detail    string   `json:"detail,omitempty"`
	Confirm   string   `json:"confirm"` // "auto" or "tap"
	Countdown int      `json:"countdown"`
	Choices   []Choice `json:"choices,omitempty"`
	Choice    string   `json:"choice,omitempty"`
	Risky     bool     `json:"risky,omitempty"`
}

type Outcome struct {
	Receipt *Receipt `json:"receipt,omitempty"`
	Open    string   `json:"open,omitempty"`
	Plan    *Plan    `json:"plan,omitempty"`
}

type VoiceContext struct {
	Screen    string  `json:"screen"`
	TaskID    string  `json:"taskId,omitempty"`
	RequestID string  `json:"requestId,omitempty"`
	ProjectID string  `json:"projectId,omitempty"`
	Agent     AgentID `json:"agent,omitempty"`
	EventID   string  `json:"eventId,omitempty"`
	Path      string  `json:"path,omitempty"`
	Row       string  `json:"row,omitempty"`
}

type VoiceResult struct {
	Text string `json:"text"`
	Plan *Plan  `json:"plan,omitempty"`
	Open *Link  `json:"open,omitempty"`
	// Receipt reports something a module already did, such as saving a note.
	Receipt *Receipt `json:"receipt,omitempty"`
}

type Location struct {
	Lat      float64   `json:"lat"`
	Lon      float64   `json:"lon"`
	Accuracy float64   `json:"accuracy,omitempty"`
	Heading  *float64  `json:"heading,omitempty"`
	Speed    *float64  `json:"speed,omitempty"`
	At       time.Time `json:"at"`
}

type Media struct {
	App     string `json:"app"`
	Title   string `json:"title"`
	Artist  string `json:"artist,omitempty"`
	Playing bool   `json:"playing"`
}

type PhoneState struct {
	Battery     *int            `json:"battery,omitempty"`
	Charging    bool            `json:"charging"`
	Media       *Media          `json:"media,omitempty"`
	Volume      *int            `json:"volume,omitempty"`
	Permissions map[string]bool `json:"permissions,omitempty"`
}

type PhoneNotification struct {
	Key      string    `json:"key"`
	App      string    `json:"app"`
	Package  string    `json:"package"`
	Title    string    `json:"title"`
	Text     string    `json:"text"`
	At       time.Time `json:"at"`
	CanReply bool      `json:"canReply"`
	Person   string    `json:"person,omitempty"`
}
