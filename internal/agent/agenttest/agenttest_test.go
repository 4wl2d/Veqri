package agenttest

import (
	"context"
	"errors"
	"testing"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

func open(t *testing.T, p *Provider, o agent.Options) *Session {
	t.Helper()
	s, err := p.Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return s.(*Session)
}

func TestScriptedTurn(t *testing.T) {
	p := New(proto.Claude)
	p.Script = func(o agent.Options, text string) []agent.Event { return Says(o.Dir + ": " + text) }
	s := open(t, p, agent.Options{Dir: "/work/lamp", Resume: "old"})
	if err := s.Send(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s.Close()
	s.Emit(agent.Event{Kind: agent.EventDone})

	var got []agent.Event
	for event := range s.Events() {
		got = append(got, event)
	}
	if len(got) != 4 || got[0].Text != "old" || got[3].Kind != agent.EventDone || got[3].Text != "/work/lamp: hello" {
		t.Fatalf("events = %+v", got)
	}
}

func TestBusyAndInterrupt(t *testing.T) {
	ctx := context.Background()
	p := New(proto.Codex)
	p.NoSteer = true
	s := open(t, p, agent.Options{})
	if err := s.Send(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "two"); !errors.Is(err, agent.ErrBusy) {
		t.Fatalf("second Send = %v", err)
	}
	if err := s.Interrupt(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "three"); err != nil {
		t.Fatal(err)
	}
	if sent := s.Sent(); len(sent) != 2 || sent[1] != "three" {
		t.Fatalf("sent = %q", sent)
	}
}

func TestCloseReleasesEmit(t *testing.T) {
	s := open(t, New(proto.Codex), agent.Options{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 5000 {
			s.Emit(agent.Event{Kind: agent.EventActivity})
		}
	}()
	s.Close()
	<-finished
}
