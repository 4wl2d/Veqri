package main

import (
	"log/slog"

	"github.com/veqri/veqri/internal/assistant"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/listen"
	"github.com/veqri/veqri/internal/module"
	"github.com/veqri/veqri/internal/module/calendar"
	"github.com/veqri/veqri/internal/module/maps"
	"github.com/veqri/veqri/internal/module/notes"
	"github.com/veqri/veqri/internal/module/phone"
	"github.com/veqri/veqri/internal/module/reminders"
	"github.com/veqri/veqri/internal/module/weather"
	"github.com/veqri/veqri/internal/store"
	"github.com/veqri/veqri/internal/tasks"
)

// shared is what a module may need.
type shared struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings
	plans    core.Plans
	alerts   core.Alerts
	phone    *phone.Phone
	log      *slog.Logger

	// Modules that other parts use too.
	tasks     *tasks.Service
	calendar  *calendar.Module
	chat      *assistant.Assistant
	listen    *listen.Service
	reminders *reminders.Module
	notes     *notes.Module
}

// modules lists what the assistant can do, in the order of the launcher. To add
// something, write a package with a core.Module and add it here.
func modules(s shared) []core.Module {
	return []core.Module{
		s.tasks,
		s.calendar,
		s.chat,
		s.listen,
		s.phone.Messages(s.plans),
		s.reminders,
		s.notes,
		maps.New(s.store, s.bus, s.settings, s.phone, s.log),
		s.phone.Media(),
		weather.New(s.store, s.bus, s.settings, s.phone, s.log),
		module.HomeOnly(s.phone),
	}
}
