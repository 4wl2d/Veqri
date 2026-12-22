package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"syscall"

	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/securefs"
)

// lock makes sure that one core works with a home folder. The system releases
// it when the process ends in any way.
func lock(e env) (release func(), err error) {
	path := filepath.Join(e.config.Home, "lock")
	if err := securefs.CreateOrSecurePrivateFile(path); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, proto.Fail(proto.Conflict, e.text("ядро уже запущено, смотрите veqri status", "the core already runs, see veqri status"))
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

const (
	oldLogs   = 5
	launchLog = 1 << 20
)

// openLog starts a new log file and keeps the last few. A terminal shows the
// log as well.
func openLog(c config.Config) (*slog.Logger, func(), error) {
	if err := securefs.EnsurePrivateDir(c.Logs()); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(c.Logs(), "veqri.log")
	for n := oldLogs; n > 0; n-- {
		from := path
		if n > 1 {
			from += "." + strconv.Itoa(n-1)
		}
		if err := os.Rename(from, path+"."+strconv.Itoa(n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
	}
	// launchd writes here only when the core fails before this point.
	launch := filepath.Join(c.Logs(), "launchd.log")
	if info, err := os.Stat(launch); err == nil && info.Size() > launchLog {
		_ = os.Truncate(launch, 0)
	}
	if err := securefs.CreateOrSecurePrivateFile(path); err != nil {
		return nil, nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil, nil, err
	}
	_ = debug.SetCrashOutput(file, debug.CrashOptions{})
	handlers := []slog.Handler{slog.NewTextHandler(file, nil)}
	if info, err := os.Stderr.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		handlers = append(handlers, slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewMultiHandler(handlers...)), func() { _ = file.Close() }, nil
}
