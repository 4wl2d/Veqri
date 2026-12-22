package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/claude"
	"github.com/veqri/veqri/internal/agent/codex"
	"github.com/veqri/veqri/internal/console"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/calendar"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
	"github.com/veqri/veqri/internal/speech/whisper"
	"github.com/veqri/veqri/internal/tailnet"
	"github.com/veqri/veqri/internal/tasks"
)

// networkPart is the id by which the console page and "veqri tailnet" find the
// private network.
const networkPart = "network"

// parts tells what the core needs and whether it works.
type parts struct {
	settings core.Settings
	bus      core.Bus
	devices  *pairing.Registry
	tasks    *tasks.Service
	days     *calendar.Module
	speech   speech.Recognizer
	network  *tailnet.Node
}

func (p parts) text(ru, en string) string { return core.Text(p.settings.Get().Lang, ru, en) }

func (p parts) list(ctx context.Context) []console.Part {
	var all []console.Part
	for _, a := range p.tasks.Agents(ctx) {
		part := console.Part{ID: string(a.ID), Title: a.Label, State: console.Works, Text: p.text("Готов к задачам", "Ready for tasks")}
		if !a.Ready {
			part.State, part.Text = console.Wait, a.Problem
		}
		all = append(all, part)
	}
	return append(all, speechPart(p.settings.Get().Lang, p.speech.Check()), p.privateNetwork(ctx),
		p.device(ctx, proto.RoleGlasses, p.text("Очки", "Glasses")), p.device(ctx, proto.RolePhone, p.text("Телефон", "Phone")), p.calendar(ctx))
}

func speechPart(lang proto.Lang, err error) console.Part {
	part := console.Part{ID: "speech", Title: core.Text(lang, "Речь", "Speech"), State: console.Works,
		Text: core.Text(lang, "Распознаётся на этом компьютере", "Recognised on this computer")}
	problem, known := errors.AsType[*whisper.Problem](err)
	switch {
	case known:
		part.State, part.Text = console.Wait, problem.Text(lang)
	case err != nil:
		part.State, part.Text = console.Wait, err.Error()
	}
	return part
}

func (p parts) privateNetwork(ctx context.Context) console.Part {
	status := p.network.Status(ctx)
	part := console.Part{ID: networkPart, Title: p.text("Частная сеть", "Private network"), State: console.Wait,
		Text: status.Text(p.settings.Get().Lang), Link: status.Link}
	switch status.State {
	case tailnet.Off:
		part.State = console.Off
	case tailnet.Starting, tailnet.Certificate:
		part.State = console.Starting
	case tailnet.Ready:
		part.State = console.Works
	}
	return part
}

func (p parts) device(ctx context.Context, role proto.Role, title string) console.Part {
	part := console.Part{ID: string(role), Title: title, State: console.Wait, Text: p.text("Не добавлены. Получить код: veqri pair", "Not paired. Get a code: veqri pair")}
	if role == proto.RolePhone {
		part.Text = p.text("Не добавлен. Получить код: veqri pair", "Not paired. Get a code: veqri pair")
	}
	if p.bus.Online(role) {
		part.State, part.Text = console.Works, p.text("На связи", "Connected")
		return part
	}
	known, err := p.devices.Devices(ctx)
	if err != nil {
		part.Text = err.Error()
	}
	for _, device := range known {
		if device.Role == role {
			part.State, part.Text = console.Off, p.text("Сейчас не на связи", "Not connected now")
		}
	}
	return part
}

func (p parts) calendar(ctx context.Context) console.Part {
	part := console.Part{ID: "calendar", Title: p.text("Календарь", "Calendar"), State: console.Starting, Text: p.text("Читаю", "Reading it")}
	agenda, err := p.days.Agenda(ctx)
	switch {
	case err != nil:
		part.State, part.Text = console.Wait, err.Error()
	case agenda.Problem != "":
		part.State, part.Text = console.Wait, agenda.Problem
	case agenda.SyncedAt != nil:
		part.State = console.Works
		part.Text = p.text("Обновлён ", "Updated ") + agenda.SyncedAt.In(p.settings.Zone()).Format("02.01 15:04")
	}
	return part
}

// partsWithoutCore checks what can be checked while the core is stopped.
func partsWithoutCore(ctx context.Context, e env) []console.Part {
	log, c := quiet(), e.config
	codexAgent := codex.New(codex.Options{Bin: c.Codex, Log: log})
	defer codexAgent.Close()
	all := []console.Part{
		agentPart(ctx, e, claude.New(claude.Options{Bin: c.Claude, Log: log}), "claude"),
		agentPart(ctx, e, codexAgent, "codex login"),
	}
	var problem error
	server := c.Whisper
	if server == "" {
		server = "whisper-server"
	}
	if _, err := exec.LookPath(server); err != nil {
		problem = whisper.ErrNoServer
	} else if _, err := os.Stat(c.Model); err != nil {
		problem = whisper.ErrNoModel
	}
	return append(all, speechPart(e.lang, problem))
}

// agentPart asks an agent whether it can work. signIn is what the owner runs when
// it cannot.
func agentPart(ctx context.Context, e env, one agent.Provider, signIn string) console.Part {
	part := console.Part{ID: string(one.ID()), Title: one.Label(), State: console.Works, Text: e.text("Готов к задачам", "Ready for tasks")}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := one.Check(ctx)
	if err == nil {
		return part
	}
	part.State = console.Wait
	part.Text = e.text("Не установлен или без входа в аккаунт. Проверьте в терминале: ", "Not installed or not signed in. Look in a terminal: ") + signIn
	if rules, found := errors.AsType[*agent.RulesError](err); found {
		part.Text = e.text("Не начнёт задачу, пока команды разрешены без вопроса. Уберите разрешения из ",
			"Starts no task while commands are allowed without a question. Remove what allows them from ") + rules.File
	}
	return part
}
