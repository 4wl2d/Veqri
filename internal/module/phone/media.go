package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/phrase"
	"github.com/veqri/veqri/internal/proto"
)

// volumeStep is in presses of the phone's volume key; one is hardly heard.
const volumeStep = 2

// Media is the module that controls what the phone plays and finds the phone.
type Media struct{ phone *Phone }

func (p *Phone) Media() *Media { return &Media{phone: p} }

func (m *Media) now() (playing *proto.Media, volume *int, ringing bool) {
	m.phone.mu.Lock()
	defer m.phone.mu.Unlock()
	if m.phone.state != nil {
		playing, volume = m.phone.state.Media, m.phone.state.Volume
	}
	return playing, volume, m.phone.ringing
}

func (m *Media) Info(context.Context) proto.ModuleInfo {
	info := proto.ModuleInfo{ID: "media", Title: m.phone.text("Музыка", "Music"), Screen: proto.ScreenView}
	if media, _, _ := m.now(); media != nil && media.Playing && m.phone.online() {
		info.Glance = phrase.Cut(media.Title, 24)
	}
	return info
}

func (m *Media) View(_ context.Context, path string) (proto.View, error) {
	text := m.phone.text
	if path != "media" {
		return proto.View{}, proto.Fail(proto.NotFound, text("Такого экрана нет", "There is no such screen"))
	}
	media, volume, ringing := m.now()
	view := proto.View{
		Path: path, Title: text("Музыка", "Music"),
		Talk: text("скажите «громче», «следующая» или «пауза»", "say “louder”, “next” or “pause”"),
	}
	action := func(id string) { view.Actions = append(view.Actions, proto.Action{ID: id, Label: m.label(id)}) }
	switch {
	case !m.phone.online():
		view.Status = text("телефон не на связи", "phone is away")
	case !m.phone.Allows("media"):
		view.Body = text("Разрешите управлять музыкой в приложении на телефоне", "Allow music control in the app on the phone")
	case media == nil:
		view.Body = text("Сейчас ничего не играет", "Nothing is playing")
		action("play")
	default:
		view.Status = text("пауза", "paused")
		if media.Playing {
			view.Status = text("играет", "playing")
		}
		if volume != nil {
			view.Status += fmt.Sprintf(" · %d%%", *volume)
		}
		view.Body = media.Title
		if media.Artist != "" {
			view.Body += "\n" + media.Artist
		}
		view.Body += "\n" + media.App
		if media.Playing {
			action("pause")
		} else {
			action("play")
		}
		for _, id := range []string{"next", "previous", "louder", "quieter"} {
			action(id)
		}
	}
	if ringing {
		action("quiet")
	} else {
		action("ring")
	}
	return view, nil
}

func (m *Media) label(action string) string {
	text := m.phone.text
	switch action {
	case "play":
		return text("Играть", "Play")
	case "pause":
		return text("Пауза", "Pause")
	case "next":
		return text("Следующая", "Next")
	case "previous":
		return text("Предыдущая", "Previous")
	case "louder":
		return text("Громче", "Louder")
	case "quieter":
		return text("Тише", "Quieter")
	case "ring":
		return text("Найти телефон", "Find the phone")
	case "quiet":
		return text("Телефон найден", "Phone found")
	}
	return ""
}

func (m *Media) Act(ctx context.Context, act proto.ViewAct) (proto.Outcome, error) {
	if act.Path != "media" {
		return proto.Outcome{}, proto.Fail(proto.NotFound, m.phone.text("Такого экрана нет", "There is no such screen"))
	}
	return proto.Outcome{}, m.do(ctx, act.Action)
}

// do runs one action and shows its effect at once; the phone's next report
// corrects it.
func (m *Media) do(ctx context.Context, action string) error {
	var err error
	switch action {
	case "play", "pause", "next", "previous":
		err = m.phone.call(ctx, "phone.media", proto.PhoneMedia{Action: action})
	case "louder":
		err = m.phone.call(ctx, "phone.volume", proto.PhoneVolume{Delta: volumeStep})
	case "quieter":
		err = m.phone.call(ctx, "phone.volume", proto.PhoneVolume{Delta: -volumeStep})
	case "ring", "quiet":
		err = m.phone.call(ctx, "phone.ring", proto.PhoneRing{On: action == "ring"})
	default:
		return proto.Fail(proto.BadRequest, m.phone.text("Здесь так нельзя", "This does not work here"))
	}
	if errors.Is(err, errUnsure) {
		return m.phone.unsure()
	}
	if err != nil {
		return err
	}
	m.phone.expect(action)
	return nil
}

func (p *Phone) expect(action string) {
	p.mu.Lock()
	switch action {
	case "ring", "quiet":
		p.ringing = action == "ring"
	case "play", "pause":
		if p.state != nil && p.state.Media != nil {
			state, media := *p.state, *p.state.Media
			media.Playing = action == "play"
			state.Media = &media
			p.state = &state
		}
	}
	p.mu.Unlock()
	p.changed("view:media", "modules")
}

// mediaWords are beginnings of words, tried in this order: "дальше" must not be
// lost behind "включи", and finding the phone goes before everything about music.
var mediaWords = []struct {
	action string
	words  []string
}{
	{"quiet", []string{"нашел", "нашёл", "найден", "перестань звон", "хватит звон", "found", "stop ringing"}},
	{"ring", []string{"найди", "найти", "где", "позвони", "find", "where", "ring"}}, // only with the word phone
	{"louder", []string{"громче", "погромче", "прибав", "louder", "volume up", "turn it up"}},
	{"quieter", []string{"тише", "потише", "убав", "quieter", "volume down", "turn it down"}},
	{"next", []string{"следующ", "дальше", "переключи", "next", "skip"}},
	{"previous", []string{"предыдущ", "прошл", "назад", "previous", "back"}},
	{"pause", []string{"пауз", "стоп", "останов", "хватит", "выключи", "pause", "stop"}},
	{"play", []string{"играй", "продолж", "включи", "поставь", "play", "resume", "continue"}},
}

func mediaAction(spoken string) string {
	spoken = " " + strings.ToLower(spoken)
	phone := strings.Contains(spoken, " телефон") || strings.Contains(spoken, " phone")
	for _, entry := range mediaWords {
		if entry.action == "ring" && !phone {
			continue
		}
		for _, word := range entry.words {
			if strings.Contains(spoken, " "+word) {
				return entry.action
			}
		}
	}
	return ""
}

func (m *Media) Talk(ctx context.Context, _ proto.VoiceContext, spoken string) (proto.VoiceResult, error) {
	action := mediaAction(spoken)
	if action == "" {
		return proto.VoiceResult{}, proto.Fail(proto.BadRequest, m.phone.text(
			"Не понял. Скажите «громче», «следующая» или «пауза»", "Say “louder”, “next” or “pause”"))
	}
	if err := m.do(ctx, action); err != nil {
		return proto.VoiceResult{}, err
	}
	done := m.label(action)
	if action == "ring" {
		done = m.phone.text("Телефон звонит", "The phone is ringing")
	}
	return proto.VoiceResult{Text: spoken, Receipt: &proto.Receipt{Title: done}}, nil
}

func (m *Media) Tools() []core.Tool {
	return []core.Tool{{
		Name:        "media_control",
		Description: "Controls what the owner's phone plays, its volume, and makes a lost phone ring (ring, then quiet when it is found). Leave out action to learn what is playing.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["play","pause","next","previous","louder","quieter","ring","quiet"]}},"additionalProperties":false}`),
		Call:        m.tool,
	}}
}

func (m *Media) tool(ctx context.Context, args json.RawMessage) (core.ToolResult, error) {
	var in struct{ Action string }
	if err := json.Unmarshal(args, &in); err != nil {
		return core.ToolResult{}, fmt.Errorf("arguments: %w", err)
	}
	if in.Action != "" {
		if err := m.do(ctx, in.Action); err != nil {
			return core.ToolResult{}, err
		}
		return core.ToolResult{Text: "Done: " + in.Action}, nil
	}
	media, volume, _ := m.now()
	body, err := json.Marshal(map[string]any{"phoneConnected": m.phone.online(), "media": media, "volumePercent": volume})
	return core.ToolResult{Text: string(body)}, err
}
