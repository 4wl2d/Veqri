package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/launchd"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/securefs"
)

func installCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "install", args); err != nil {
		return err
	}
	if err := onlyMac(e); err != nil {
		return err
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	if temp, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
		if real, err := filepath.EvalSymlinks(program); err == nil && strings.HasPrefix(real, temp+"/") {
			return proto.Fail(proto.BadRequest, e.text(
				"программа лежит во временной папке. Соберите её: make build", "the program is in a temporary folder. Build it: make build"))
		}
	}
	if !launchd.Loaded(ctx) {
		// A core in a terminal would keep the new one from starting.
		if err := securefs.EnsurePrivateDir(e.config.Home); err != nil {
			return err
		}
		release, err := lock(e)
		if err != nil {
			return err
		}
		release()
	}
	if err := securefs.EnsurePrivateDir(e.config.Logs()); err != nil {
		return err
	}
	agent := launchd.Agent{Program: program, Home: e.config.Home, Path: launchd.Path("codex", "claude", "node", "git", "whisper-server")}
	if err := agent.Install(ctx); err != nil {
		return err
	}
	if err := awaitCore(ctx, e); err != nil {
		return err
	}
	e.say("Ядро работает и будет запускаться само. Что дальше: veqri doctor", "The core runs and will start by itself. What comes next: veqri doctor")
	return nil
}

func awaitCore(ctx context.Context, e env) error {
	for range 60 {
		_, err := coreStatus(ctx, e)
		if !errors.Is(err, errStopped) {
			return err
		}
		if err := sleep(ctx, 250*time.Millisecond); err != nil {
			return err
		}
	}
	return proto.Fail(proto.Unavailable, e.text("ядро не отвечает, причина в журнале: ", "the core does not answer, the log says why: ")+e.config.Logs())
}

func uninstallCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "uninstall", args); err != nil {
		return err
	}
	if err := onlyMac(e); err != nil {
		return err
	}
	if err := launchd.Uninstall(ctx); err != nil {
		return err
	}
	e.say("Автозапуск убран, ядро остановлено. Данные остались в %s", "The core is stopped and will not start by itself. The data stays in %s", e.config.Home)
	return nil
}

func onlyMac(e env) error {
	if runtime.GOOS == "darwin" {
		return nil
	}
	return proto.Fail(proto.Unavailable, e.text(
		"автозапуск настраивается только на Mac. Здесь запускайте veqri serve", "this works on a Mac only. Here, run veqri serve"))
}
