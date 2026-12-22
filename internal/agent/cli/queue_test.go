package cli

import (
	"testing"
	"testing/synctest"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

func TestQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewQueue()
		q.Put(agent.Event{Kind: agent.EventThread, Text: "1"})
		synctest.Wait()
		for _, text := range []string{"a", "b", "c"} { // nobody reads, nobody waits
			q.Put(agent.Event{Kind: agent.EventDelta, Text: text})
		}
		q.Put(agent.Event{Kind: agent.EventDone, Text: "abc"})
		q.End()
		q.Put(agent.Event{Kind: agent.EventDone, Text: "late"})
		var got []string
		for event := range q.Events() {
			got = append(got, event.Text)
		}
		if len(got) != 3 || got[1] != "abc" || got[2] != "abc" {
			t.Errorf("events = %q", got)
		}
		q.Close()
		q.Close()
	})
}

func TestQueueClosedUnread(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := NewQueue()
		q.Put(agent.Event{Kind: agent.EventDone})
		synctest.Wait()
		q.Close()
		synctest.Wait()
		if _, ok := <-q.Events(); ok {
			t.Error("an event after Close")
		}
	})
}

func TestGrants(t *testing.T) {
	request := func(kind proto.RequestKind, detail, reason string, risky bool) *proto.AgentRequest {
		return NewRequest(proto.AgentRequest{Kind: kind, Detail: detail, Reason: reason, Risky: risky})
	}
	var g Grants
	command := request(proto.RequestCommand, "brew list", "", false)
	host := request(proto.RequestNetwork, "example.com", "curl example.com", false)
	g.Add(command, agent.ChoiceOnce)
	g.Add(host, agent.ChoiceOnce)
	if g.Cover(command) || !g.Cover(host) {
		t.Error("once has to be one command, or one host for one command")
	}
	g.Add(request(proto.RequestCommand, "curl https://tea.example/list", "", true), agent.ChoiceOnce)
	if !g.Cover(request(proto.RequestNetwork, "tea.example", "curl https://tea.example/list", true)) {
		t.Error("the host stood in the command that was allowed")
	}
	for _, other := range []*proto.AgentRequest{
		request(proto.RequestNetwork, "milk.example", "curl https://tea.example/list", false),
		request(proto.RequestNetwork, "a.example", "curl https://tea.example/list", false),
		request(proto.RequestNetwork, "tea.example", "curl https://tea.example/other", false),
		request(proto.RequestCommand, "curl https://tea.example/list", "", false),
	} {
		if g.Cover(other) {
			t.Errorf("nobody allowed %s %s", other.Kind, other.Detail)
		}
	}
	if g.Cover(request(proto.RequestNetwork, "example.com", "curl -d @notes example.com", true)) {
		t.Error("another command uses the host")
	}
	push := request(proto.RequestCommand, "git push https://code.example/lamp.git", "code.example", true)
	again := request(proto.RequestNetwork, "code.example", push.Detail, true)
	for _, allowed := range []*proto.AgentRequest{push, again} {
		g.Add(allowed, agent.ChoiceOnce)
		if !g.Cover(again) {
			t.Error("the push that was allowed is asked about again while it runs")
		}
		g.Ended(push.Detail)
		if g.Cover(push) || g.Cover(again) {
			t.Error("the next push goes out without a question")
		}
	}
	g.Add(request(proto.RequestCommand, push.Detail+"\n"+push.Reason, "", true), agent.ChoiceOnce)
	if g.Cover(push) {
		t.Error("a longer command that was allowed covers the push it begins with")
	}
	g.Add(command, agent.ChoiceSession)
	g.EndTurn()
	if !g.Cover(command) || g.Cover(host) {
		t.Error("after the turn only the session's choice stays")
	}
	if g.Cover(request(proto.RequestCommand, "brew list", "", true)) || g.Cover(request(proto.RequestEdit, "brew list", "", false)) {
		t.Error("a risky or another kind of request is covered")
	}
	if risky := request(proto.RequestCommand, "git push", "", true); len(risky.Choices) != 3 {
		t.Errorf("choices = %+v", risky.Choices)
	}
}
