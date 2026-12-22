package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/agent/claude"
	"github.com/veqri/veqri/internal/agent/codex"
	"github.com/veqri/veqri/internal/assistant"
	"github.com/veqri/veqri/internal/buildinfo"
	"github.com/veqri/veqri/internal/console"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/even"
	"github.com/veqri/veqri/internal/httpd"
	"github.com/veqri/veqri/internal/hub"
	"github.com/veqri/veqri/internal/listen"
	"github.com/veqri/veqri/internal/module"
	"github.com/veqri/veqri/internal/module/calendar"
	"github.com/veqri/veqri/internal/module/keeper"
	"github.com/veqri/veqri/internal/module/notes"
	"github.com/veqri/veqri/internal/module/phone"
	"github.com/veqri/veqri/internal/module/reminders"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/plan"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/securefs"
	"github.com/veqri/veqri/internal/settings"
	"github.com/veqri/veqri/internal/speech"
	"github.com/veqri/veqri/internal/speech/whisper"
	"github.com/veqri/veqri/internal/store"
	"github.com/veqri/veqri/internal/tailnet"
	"github.com/veqri/veqri/internal/tasks"
	"github.com/veqri/veqri/internal/voice"
)

const (
	stopWithin     = 10 * time.Second // launchd waits 15
	requestsWithin = 2 * time.Second
)

func version() string {
	info, err := buildinfo.Current()
	if err != nil {
		return buildinfo.Unknown
	}
	return info.Version
}

func serveCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "serve", args); err != nil {
		return err
	}
	if err := securefs.EnsurePrivateDir(e.config.Home); err != nil {
		return err
	}
	release, err := lock(e)
	if err != nil {
		return err
	}
	defer release()
	log, closeLog, err := openLog(e.config)
	if err != nil {
		return err
	}
	defer closeLog()
	ended := make(chan struct{})
	defer close(ended)
	context.AfterFunc(ctx, func() {
		select {
		case <-ended:
		case <-time.After(stopWithin):
			// What matters is stored before anybody hears of it, so this is safe.
			log.Error("did not stop in time")
			os.Exit(1)
		}
	})
	c := e.config
	codexAgent := codex.New(codex.Options{Bin: c.Codex, Log: log})
	defer codexAgent.Close()
	err = serve(ctx, e, log, outside{
		agents:    []agent.Provider{claude.New(claude.Options{Bin: c.Claude, Log: log}), codexAgent},
		connector: codexAgent,
		speech:    whisper.New(whisper.Options{Bin: c.Whisper, Model: c.Model, Log: log}),
	})
	if err != nil {
		log.Error("the core ended", "error", err)
		return err
	}
	log.Info("stopped")
	return nil
}

// outside is what the core uses of other programs. A test brings its own.
type outside struct {
	agents    []agent.Provider
	connector calendar.Connector
	speech    interface {
		speech.Recognizer
		core.Runner
	}
}

// serve puts the core together and runs it until ctx ends.
func serve(ctx context.Context, e env, log *slog.Logger, with outside) error {
	c := e.config
	listener, err := net.Listen("tcp", c.Listen)
	if errors.Is(err, syscall.EADDRINUSE) {
		return proto.Fail(proto.Conflict, e.text("адрес занят другой программой: ", "another program uses the address ")+c.Listen)
	}
	if err != nil {
		return err
	}
	defer listener.Close()
	address := "http://" + listener.Addr().String()

	db, err := store.Open(ctx, c.Database())
	if err != nil {
		return err
	}
	defer db.Close()
	devices := pairing.New(db)
	bus := hub.New(db, devices, log)
	prefs, err := settings.New(ctx, db, bus)
	if err != nil {
		return err
	}
	bus.OnHello(prefs.Hello)
	plans := plan.New(bus, prefs)

	network := tailnet.New(tailnet.Options{Dir: c.Tailnet(), Hostname: c.Hostname, Log: log})

	// Some parts need each other. The later one is reached through a function,
	// and nothing calls it before everything exists.
	var (
		days    *calendar.Module
		hearing *listen.Service
		all     *module.Set
	)
	glasses := even.New(db, prefs,
		func(ctx context.Context) proto.Now { return all.Now(ctx) },
		func(ctx context.Context) ([]proto.Event, error) {
			now := time.Now()
			return days.Events(ctx, now, now.AddDate(0, 0, 1))
		}, log)
	days = calendar.New(calendar.Options{Store: db, Bus: bus, Settings: prefs, Plans: plans, Alerts: glasses, Connector: with.connector, Log: log})
	work := tasks.New(tasks.Options{Store: db, Bus: bus, Settings: prefs, Agents: with.agents, Alerts: glasses, Log: log})
	chat := assistant.New(assistant.Options{Store: db, Bus: bus, Settings: prefs, Agents: with.agents, Plans: plans, Log: log,
		Tools: func() []core.Tool { return all.Tools() }, MCPURL: address + "/mcp",
		Heard: func() string { return hearing.ChatContext() }})
	companion := phone.New(bus, prefs, log)
	written := notes.New(db, bus, prefs)
	due := reminders.New(db, bus, prefs, glasses)
	hearing = listen.New(listen.Options{Store: db, Bus: bus, Settings: prefs, Recognizer: with.speech, Quick: chat, Plans: plans,
		Tasks: work, Projects: work.Projects(), Calendar: days, Keeper: keeper.New(written, due), Log: log})
	all = module.NewSet(bus, prefs, log, modules(shared{store: db, bus: bus, settings: prefs, plans: plans, alerts: glasses, phone: companion, log: log,
		tasks: work, calendar: days, chat: chat, listen: hearing, reminders: due, notes: written})...)
	voice.New(voice.Options{Bus: bus, Settings: prefs, Recognizer: with.speech, Plans: plans, Tasks: work, Projects: work.Projects(),
		Assistant: chat, Modules: all, Conversation: hearing, Log: log})

	origin := func() string {
		if private := network.Origin(); private != "" {
			return private
		}
		return address
	}
	local := control{URL: address, Token: rand.Text(), Lang: prefs.Get().Lang}
	page := console.New(console.Options{Version: version(), Token: local.Token, Store: db, Settings: prefs, Log: log,
		Projects: work.Projects(), Tasks: work, TaskLog: work.Log, Devices: paired{devices, bus, prefs}, Network: network, Origin: origin,
		Parts: parts{prefs, bus, devices, work, days, with.speech, network}.list,
		Notes: written.Markdown, WidgetKey: glasses.Key})
	handler := httpd.New(httpd.Options{Hub: bus, Registry: devices, Origin: origin, Version: version(), Log: log,
		Console: page, MCP: chat.MCP(), Widget: glasses.Widget(), Notify: glasses.Notify()})

	if err := local.write(controlFile(c)); err != nil {
		return err
	}
	prefs.OnChange(func(now proto.Settings) {
		if now.Lang == local.Lang {
			return
		}
		local.Lang = now.Lang
		if err := local.write(controlFile(c)); err != nil {
			log.Warn("cannot store the language for the commands", "error", err)
		}
	})

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var running sync.WaitGroup
	failed := make(chan error, 1)
	web := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	running.Go(func() {
		if err := web.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	})
	running.Go(func() { _ = all.Run(ctx) })
	running.Go(func() { _ = with.speech.Run(ctx) })
	running.Go(func() { _ = network.Run(ctx, handler) })
	log.Info("VEQRI is running", "version", version(), "address", address)
	e.say("VEQRI %s работает. Консоль: veqri console. Остановить: Ctrl-C", "VEQRI %s is running. Console: veqri console. Stop: Ctrl-C", version())

	select {
	case <-ctx.Done():
	case err = <-failed:
		stop()
	}
	log.Info("stopping")
	running.Go(func() {
		limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestsWithin)
		defer cancel()
		if web.Shutdown(limited) != nil {
			_ = web.Close()
		}
	})
	bus.Close()
	running.Wait()
	return err
}
