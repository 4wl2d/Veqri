// Package cli holds what the adapters of command line agents share: a child
// process that takes everything it started with it, a queue of events, and the
// rules that tell which requests are risky.
package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/veqri/veqri/internal/ids"
)

// MarkVar is inherited by everything an agent starts. It finds the servers an
// agent left behind after their parents are gone.
const MarkVar = "VEQRI_AGENT"

const (
	writeLimit = 10 * time.Second // an agent that stops reading must not hang the core
	stopLimit  = 3 * time.Second
)

// Process is a running agent that speaks JSON lines on its standard streams.
type Process struct {
	pid  int
	mark string

	writing sync.Mutex
	stdin   *os.File

	stdout *os.File
	done   chan struct{}
	exited chan struct{}
	status string // set before exited is closed
	stop   sync.Once
}

// Command describes the process to start. Env is added to a cleaned copy of the
// core's environment.
type Command struct {
	Bin  string
	Args []string
	Dir  string
	Env  []string
}

// guard is a shell that becomes the agent and leaves a watcher in its group. The
// pipe on descriptor 3 closes when this program dies without cleaning up. An
// agent would go on with its command then, beside the one that resumes the task.
const guard = `(trap "" TERM; read -r _ <&3; kill -TERM -$$; sleep 3; kill -9 -$$) </dev/null >/dev/null 2>&1 &
exec 3<&-
exec "$@"`

// Start runs the command in a process group of its own. The caller has to Read
// its output. What it says on standard error is dropped: it may quote the
// owner's texts.
func Start(c Command) (*Process, error) {
	in, stdin, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdout, out, err := os.Pipe()
	if err != nil {
		in.Close()
		stdin.Close()
		return nil, err
	}
	alive, here, err := os.Pipe()
	if err != nil {
		for _, file := range []*os.File{in, stdin, stdout, out} {
			file.Close()
		}
		return nil, err
	}
	p := &Process{mark: ids.New(), stdin: stdin, stdout: stdout, done: make(chan struct{}), exited: make(chan struct{})}
	cmd := exec.Command("/bin/sh", append([]string{"-c", guard, "sh", c.Bin}, c.Args...)...)
	cmd.ExtraFiles = []*os.File{alive}
	cmd.Dir = c.Dir
	cmd.Env = append(append(Environ(), c.Env...), MarkVar+"="+p.mark)
	cmd.Stdin, cmd.Stdout = in, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = cmd.Start()
	in.Close()
	out.Close()
	alive.Close()
	if err != nil {
		here.Close()
		stdin.Close()
		stdout.Close()
		return nil, fmt.Errorf("start %s: %w", filepath.Base(c.Bin), err)
	}
	p.pid = cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
		here.Close()
		p.status = cmd.ProcessState.String()
		close(p.exited)
		// Something it started may still hold the pipe open.
		_ = stdout.SetReadDeadline(time.Now().Add(time.Second))
	}()
	return p, nil
}

// Read passes every line of the output to line and returns when the process has
// ended.
func (p *Process) Read(line func([]byte)) {
	defer close(p.done)
	defer p.stdout.Close()
	defer p.closeInput()
	reader := bufio.NewReaderSize(p.stdout, 64<<10)
	for {
		data, err := reader.ReadBytes('\n')
		if data = bytes.TrimSpace(data); len(data) > 0 {
			line(data)
		}
		if err != nil {
			return
		}
	}
}

// Done is closed when Read has returned.
func (p *Process) Done() <-chan struct{} { return p.done }

// Status tells how the process ended.
func (p *Process) Status() string {
	select {
	case <-p.exited:
		return p.status
	case <-time.After(time.Second):
		return "closed its output"
	}
}

// Write sends one message.
func (p *Process) Write(message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	p.writing.Lock()
	defer p.writing.Unlock()
	if p.stdin == nil {
		return errors.New("the agent has ended")
	}
	_ = p.stdin.SetWriteDeadline(time.Now().Add(writeLimit))
	if _, err := p.stdin.Write(append(data, '\n')); err != nil {
		// Half a line may be out, so nothing after it would be understood.
		p.stdin.Close()
		p.stdin = nil
		return fmt.Errorf("write to the agent: %w", err)
	}
	return nil
}

func (p *Process) closeInput() {
	p.writing.Lock()
	defer p.writing.Unlock()
	if p.stdin != nil {
		p.stdin.Close()
		p.stdin = nil
	}
}

// Stop ends the process and everything it started, also what has moved to
// another process group or lost its parent.
func (p *Process) Stop() {
	p.stop.Do(func() {
		before := family(p.pid)
		p.closeInput()
		select {
		case <-p.done:
		default:
			_ = syscall.Kill(p.pid, syscall.SIGTERM)
			select {
			case <-p.done:
			case <-time.After(stopLimit):
				_ = syscall.Kill(-p.pid, syscall.SIGKILL)
			}
		}
		p.killIf(func(q proc) bool { return before[q.pid] == q.pgid || q.has(p.mark) })
	})
	<-p.done
}

// Mark returns a new value of MarkVar for a part of the agent's work.
func (p *Process) Mark() string { return p.mark + "." + ids.New() }

// KillMarked ends every process that carries the mark.
func (p *Process) KillMarked(mark string) {
	p.killIf(func(q proc) bool { return q.has(mark) })
}

func (p *Process) killIf(match func(proc) bool) {
	table, _ := processes(true)
	for _, q := range table {
		if q.pid == os.Getpid() || !match(q) {
			continue
		}
		// The group takes along what neither of the two ways can see.
		if q.pgid > 1 && q.pgid != p.pid && q.pgid != syscall.Getpgrp() {
			_ = syscall.Kill(-q.pgid, syscall.SIGKILL)
		} else if q.pid != p.pid {
			_ = syscall.Kill(q.pid, syscall.SIGKILL)
		}
	}
}

type proc struct {
	pid, parent, pgid int
	command           string // with the environment, when it was asked for
}

func (p proc) has(mark string) bool {
	return mark != "" && strings.Contains(p.command, MarkVar+"="+mark)
}

// family returns the groups of all descendants of pid.
func family(pid int) map[int]int {
	table, _ := processes(false)
	groups := map[int]int{}
	for parents := map[int]bool{pid: true}; len(parents) > 0; {
		children := map[int]bool{}
		for _, q := range table {
			if parents[q.parent] {
				groups[q.pid] = q.pgid
				children[q.pid] = true
			}
		}
		parents = children
	}
	return groups
}

// processes lists the owner's processes. macOS shows their environment, except
// that of programs that belong to the system.
func processes(environment bool) ([]proc, error) {
	args := []string{"-U" + strconv.Itoa(os.Getuid()), "-ww", "-o", "pid=,ppid=,pgid="}
	if environment {
		args[3] += ",command="
		if runtime.GOOS == "linux" {
			args = append(args, "e")
		} else {
			args = append(args, "-E")
		}
	}
	out, err := exec.Command("/bin/ps", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	var table []proc
	for line := range strings.Lines(string(out)) {
		var q proc
		if n, _ := fmt.Sscan(line, &q.pid, &q.parent, &q.pgid); n == 3 {
			q.command = line
			table = append(table, q)
		}
	}
	return table, nil
}
