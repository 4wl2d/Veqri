package cli

import (
	"sync"

	"github.com/veqri/veqri/internal/agent"
)

// Queue holds the events of a session until somebody reads them. Put never
// blocks, because one reader serves all threads of an agent.
type Queue struct {
	out  chan agent.Event
	wake chan struct{}
	drop chan struct{}
	once sync.Once

	mu    sync.Mutex
	items []agent.Event
	ended bool
}

func NewQueue() *Queue {
	q := &Queue{out: make(chan agent.Event), wake: make(chan struct{}, 1), drop: make(chan struct{})}
	go q.run()
	return q
}

func (q *Queue) Events() <-chan agent.Event { return q.out }

func (q *Queue) Put(event agent.Event) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ended {
		return
	}
	if n := len(q.items); n > 0 && event.Kind == agent.EventDelta && q.items[n-1].Kind == agent.EventDelta {
		q.items[n-1].Text += event.Text
	} else {
		q.items = append(q.items, event)
	}
	q.signal()
}

// End closes the channel after the events that are still waiting.
func (q *Queue) End() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.ended = true
	q.signal()
}

// Close closes the channel without the events nobody has read.
func (q *Queue) Close() {
	q.End()
	q.once.Do(func() { close(q.drop) })
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *Queue) run() {
	defer close(q.out)
	for {
		event, ok, ended := q.next()
		if !ok {
			if ended {
				return
			}
			select {
			case <-q.wake:
			case <-q.drop:
				return
			}
			continue
		}
		select {
		case q.out <- event:
		case <-q.drop:
			return
		}
	}
}

func (q *Queue) next() (event agent.Event, ok, ended bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return agent.Event{}, false, q.ended
	}
	event = q.items[0]
	q.items = q.items[1:]
	return event, true, false
}
