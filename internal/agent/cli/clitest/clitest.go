// Package clitest tests the adapters of command line agents: with a program that
// replays a recorded conversation, and with the real agents.
package clitest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/agent"
)

const (
	scriptVar  = "FAKE_AGENT_SCRIPT"
	problemVar = "FAKE_AGENT_PROBLEM"
)

// Main runs the tests, or plays the agent when a test has started this binary
// as one.
func Main(m *testing.M) {
	script := os.Getenv(scriptVar)
	if script == "" {
		os.Exit(m.Run())
	}
	code, err := play(script)
	if err != nil {
		_ = os.WriteFile(os.Getenv(problemVar), []byte(err.Error()), 0o600)
		code = 99
	}
	os.Exit(code)
}

// Agent makes the adapter start a program that replays testdata/<name>.jsonl and
// returns its path. A line of the script is one of
//
//	{"in": message}    wait for a message with at least these fields
//	{"out": message}   send a message
//	{"exit": code}     end
//
// A string "$name" keeps the value it meets first and stands for it from then on.
// The test fails when the adapter sends something else.
func Agent(t *testing.T, name string) string {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	problem := filepath.Join(t.TempDir(), "problem")
	t.Setenv(scriptVar, script)
	t.Setenv(problemVar, problem)
	t.Cleanup(func() {
		if text, err := os.ReadFile(problem); err == nil {
			t.Errorf("%s: %s", name, text)
		}
	})
	return os.Args[0]
}

func play(script string) (code int, err error) {
	file, err := os.Open(script)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	input := bufio.NewReader(os.Stdin)
	names := map[string]any{}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for n := 1; lines.Scan(); n++ {
		var step struct {
			In   any
			Out  any
			Exit *int
		}
		if err := json.Unmarshal(lines.Bytes(), &step); err != nil {
			return 0, fmt.Errorf("line %d: %w", n, err)
		}
		switch {
		case step.Exit != nil:
			return *step.Exit, nil
		case step.Out != nil:
			data, err := json.Marshal(fill(step.Out, names))
			if err != nil {
				return 0, err
			}
			fmt.Printf("%s\n", data)
		default:
			data, err := input.ReadBytes('\n')
			if err != nil {
				return 0, nil // the adapter has closed the session
			}
			var got any
			if err := json.Unmarshal(data, &got); err != nil {
				return 0, err
			}
			if !match(step.In, got, names) {
				return 0, fmt.Errorf("line %d: got %s", n, data)
			}
		}
	}
	for {
		data, err := input.ReadBytes('\n')
		if err != nil {
			return 0, lines.Err()
		}
		return 0, fmt.Errorf("after the end: got %s", data)
	}
}

func match(want, got any, names map[string]any) bool {
	switch want := want.(type) {
	case string:
		if strings.HasPrefix(want, "$") {
			if known, ok := names[want]; ok {
				return reflect.DeepEqual(known, got)
			}
			names[want] = got
			return got != nil
		}
	case map[string]any:
		fields, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range want {
			if !match(value, fields[key], names) {
				return false
			}
		}
		return true
	case []any:
		items, ok := got.([]any)
		if !ok || len(items) != len(want) {
			return false
		}
		for i, value := range want {
			if !match(value, items[i], names) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(want, got)
}

func fill(value any, names map[string]any) any {
	switch value := value.(type) {
	case string:
		if known, ok := names[value]; ok {
			return known
		}
	case map[string]any:
		filled := map[string]any{}
		for key, item := range value {
			filled[key] = fill(item, names)
		}
		return filled
	case []any:
		filled := make([]any, len(value))
		for i, item := range value {
			filled[i] = fill(item, names)
		}
		return filled
	}
	return value
}

// Next returns the first event of one of the kinds and everything before it.
func Next(t *testing.T, s agent.Session, limit time.Duration, kinds ...agent.EventKind) (agent.Event, []agent.Event) {
	t.Helper()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var before []agent.Event
	for {
		select {
		case event, ok := <-s.Events():
			if !ok {
				t.Fatalf("the session ended before %v; got %+v", kinds, before)
			}
			for _, kind := range kinds {
				if event.Kind == kind {
					return event, before
				}
			}
			if event.Kind == agent.EventFailed {
				t.Fatalf("failed before %v: %s; got %+v", kinds, event.Text, before)
			}
			before = append(before, event)
		case <-timer.C:
			t.Fatalf("no %v in %v; got %+v", kinds, limit, before)
		}
	}
}

// Until waits for something that no event tells about.
func Until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 1000 {
		if done() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("still waiting: %s", what)
}

// Rest returns the events up to the end of the session.
func Rest(t *testing.T, s agent.Session, limit time.Duration) []agent.Event {
	t.Helper()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var rest []agent.Event
	for {
		select {
		case event, ok := <-s.Events():
			if !ok {
				return rest
			}
			rest = append(rest, event)
		case <-timer.C:
			t.Fatalf("the session goes on after %+v", rest)
		}
	}
}

// Lines writes events down for a comparison. How an answer was cut into pieces
// is a matter of time, so they are put together.
func Lines(events []agent.Event) []string {
	var lines []string
	for i, event := range events {
		if event.Kind == agent.EventDelta && i > 0 && events[i-1].Kind == agent.EventDelta {
			lines[len(lines)-1] += event.Text
			continue
		}
		parts := []string{string(event.Kind), string(event.Log), event.Text}
		lines = append(lines, strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " "))
	}
	return lines
}
