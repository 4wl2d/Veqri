package proto

// Bodies of the operations in docs/PROTOCOL.md.

type Watch struct {
	Topics []string `json:"topics"`
}

type SpeechOpen struct {
	Stream  uint16       `json:"stream"`
	Purpose string       `json:"purpose"` // "command", "chat" or "listen"
	Context VoiceContext `json:"context"`
}

type SpeechClose struct {
	Stream uint16 `json:"stream"`
	Frames uint32 `json:"frames"`
	Cancel bool   `json:"cancel,omitempty"`
}

type SpeechPartial struct {
	Stream uint16 `json:"stream"`
	Text   string `json:"text"`
}

type VoiceText struct {
	Text    string       `json:"text"`
	Purpose string       `json:"purpose"`
	Context VoiceContext `json:"context"`
}

type PlanRun struct {
	ID     string `json:"id"`
	Choice string `json:"choice,omitempty"`
}

type PlanID struct {
	ID string `json:"id"`
}

// PlanOffer is the event "plan".
type PlanOffer struct {
	Plan Plan `json:"plan"`
}

type TaskStart struct {
	Agent     AgentID `json:"agent"`
	ProjectID string  `json:"projectId"`
	Text      string  `json:"text"`
}

type TaskFollow struct {
	TaskID string `json:"taskId"`
	Text   string `json:"text"`
}

type TaskID struct {
	TaskID string `json:"taskId"`
}

// QuestionAnswer holds the chosen option keys, or free text.
type QuestionAnswer struct {
	ID      string   `json:"id"`
	Options []string `json:"options,omitempty"`
	Text    string   `json:"text,omitempty"`
}

type TaskAnswer struct {
	RequestID string           `json:"requestId"`
	Choice    string           `json:"choice"`
	Answers   []QuestionAnswer `json:"answers,omitempty"`
}

type TaskResultPage struct {
	TaskID string `json:"taskId"`
	Offset int    `json:"offset"`
}

type TextPage struct {
	Text string `json:"text"`
	Next *int   `json:"next,omitempty"`
}

type ChatSend struct {
	Text string `json:"text"`
}

type MessageID struct {
	MessageID string `json:"messageId"`
}

type ListenStart struct {
	Translate *bool `json:"translate,omitempty"`
}

type ItemID struct {
	ID string `json:"id"`
}

type AgendaAct struct {
	EventID string `json:"eventId"`
	Action  string `json:"action"` // "late", "route" or "delete"
}

type ViewAct struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Row    string `json:"row,omitempty"`
}

type ViewSignal struct {
	Path     string   `json:"path"`
	Location Location `json:"location"`
}

type Pair struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Role Role   `json:"role"`
}

type Paired struct {
	DeviceID string `json:"deviceId"`
	Token    string `json:"token"`
	Origin   string `json:"origin"`
}

type PhoneNotifications struct {
	Items []PhoneNotification `json:"items"`
}

type PhoneCalendar struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Events []Event `json:"events"`
}

type PhoneReply struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

type PhoneKey struct {
	Key string `json:"key"`
}

type PhoneMedia struct {
	Action string `json:"action"` // "play", "pause", "next" or "previous"
}

type PhoneVolume struct {
	Delta int `json:"delta"`
}

type PhoneRing struct {
	On bool `json:"on"`
}

// PhoneTrack asks for the position every Every seconds, or stops that.
type PhoneTrack struct {
	On    bool `json:"on"`
	Every int  `json:"every"`
}

// PhoneEvent creates or replaces a calendar event on the phone.
type PhoneEvent struct {
	Event Event `json:"event"`
}

// AudioFrame is a decoded binary frame.
type AudioFrame struct {
	Speaker byte // 0 unknown, 1 the wearer, 2 somebody else
	Stream  uint16
	Seq     uint32
	PCM     []byte // signed 16-bit little endian, mono, 16 kHz
}
