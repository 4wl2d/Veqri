// Package even serves what the Even App fetches by itself while the glasses app
// is closed: the dashboard widget and pop-ups.
//
// The two requests are authorised differently, because the Even App fixes the
// body of the second one. The widget request carries a read-only key from the
// app's settings and, once pop-ups are allowed, the id of the phone and glasses
// (X-EvenHub-Recipient-Id). Pop-ups go to ids that came with the right key.
package even

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	keyKey        = "even.key"
	recipientsKey = "even.recipients"
	recipientName = "X-EvenHub-Recipient-Id"

	// A pop-up that could not be shown for this long says something old.
	alertLife     = 30 * time.Minute
	maxRecipients = 4 // a new phone or a reinstalled app gets a new id
	maxFailures   = 10
	failureWindow = time.Minute
	maxField      = 512 // bytes of one text on the widget
)

type Even struct {
	store    *store.Store
	settings core.Settings
	now      func(context.Context) proto.Now
	agenda   func(context.Context) ([]proto.Event, error)
	log      *slog.Logger

	mu       sync.Mutex // guards the two kv values and failures
	failures map[string]failure
}

// failure counts wrong keys from one address.
type failure struct {
	count int
	since time.Time
}

type recipient struct {
	ID     string    `json:"id"`
	SeenAt time.Time `json:"seenAt"`
}

func New(st *store.Store, settings core.Settings, now func(context.Context) proto.Now,
	agenda func(context.Context) ([]proto.Event, error), log *slog.Logger) *Even {
	return &Even{store: st, settings: settings, now: now, agenda: agenda, log: log, failures: map[string]failure{}}
}

// Key is the widget's key. It opens the widget and the pop-ups and nothing else.
func (e *Even) Key(ctx context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.key(ctx)
}

func (e *Even) key(ctx context.Context) (string, error) {
	var key string
	if _, err := e.store.Get(ctx, keyKey, &key); err != nil {
		return "", fmt.Errorf("read the widget key: %w", err)
	}
	if key == "" {
		key = rand.Text()
		if err := e.store.Put(ctx, keyKey, key); err != nil {
			return "", fmt.Errorf("save the widget key: %w", err)
		}
	}
	return key, nil
}

// Raise queues a pop-up in place of a waiting one with the same topic. An empty
// title and body only take the waiting one back.
func (e *Even) Raise(ctx context.Context, topic, title, body string) error {
	title, body = strings.TrimSpace(title), strings.TrimSpace(body)
	if body == "" {
		title, body = "", title // the Even App refuses a pop-up without a body
	}
	now := time.Now()
	return e.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM alerts WHERE (topic = ? AND received_at IS NULL) OR expires_at < ?",
			topic, store.Millis(now)); err != nil {
			return fmt.Errorf("replace an alert: %w", err)
		}
		if body == "" {
			return nil
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO alerts(id, topic, title, body, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)",
			ids.New(), topic, cut(title, 100), cut(body, 1000), store.Millis(now), store.Millis(now.Add(alertLife)))
		if err != nil {
			return fmt.Errorf("add an alert: %w", err)
		}
		return nil
	})
}

// Notify answers the Even App's question for pop-ups. A pop-up is offered again
// until the app says that it has taken it.
func (e *Even) Notify() http.Handler {
	return e.handler(func(ctx context.Context, r *http.Request, body []byte) (any, error) {
		known, err := e.known(ctx, r.Header.Get(recipientName))
		if err != nil {
			return nil, err
		}
		if !known {
			return nil, errKey
		}
		var in struct {
			ReceivedIDs []string `json:"receivedIds"`
		}
		if json.Unmarshal(body, &in) != nil {
			return nil, errBody
		}
		return e.exchange(ctx, in.ReceivedIDs)
	})
}

type notification struct {
	Available   bool   `json:"available"`
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description"`
}

type offer struct {
	Notification *notification `json:"notification,omitempty"`
}

func (e *Even) exchange(ctx context.Context, received []string) (offer, error) {
	var out offer
	now := store.Millis(time.Now())
	err := e.store.Tx(ctx, func(tx *sql.Tx) error {
		for _, id := range received {
			if _, err := tx.ExecContext(ctx, "UPDATE alerts SET received_at = ? WHERE id = ? AND received_at IS NULL", now, id); err != nil {
				return err
			}
		}
		next := notification{Available: true}
		err := tx.QueryRowContext(ctx, `SELECT id, title, body FROM alerts WHERE received_at IS NULL AND expires_at > ?
ORDER BY created_at, id LIMIT 1`, now).Scan(&next.ID, &next.Title, &next.Description)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		out.Notification = &next
		return err
	})
	if err != nil {
		return offer{}, fmt.Errorf("alerts: %w", err)
	}
	return out, nil
}

// Widget answers with the texts of the dashboard widget.
func (e *Even) Widget() http.Handler {
	return e.handler(func(ctx context.Context, r *http.Request, body []byte) (any, error) {
		var in struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(body, &in) != nil {
			return nil, errBody
		}
		if err := e.admit(ctx, in.Key, r.Header.Get(recipientName)); err != nil {
			return nil, err
		}
		return e.board(ctx), nil
	})
}

var (
	errKey  = errors.New("the key is wrong")
	errBody = errors.New("the body is not valid")
)

func (e *Even) handler(answer func(ctx context.Context, r *http.Request, body []byte) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		if wait := e.blocked(peer); wait > 0 {
			w.Header().Set("Retry-After", fmt.Sprintf("%.0f", wait.Seconds()+1))
			http.Error(w, "too many wrong keys", http.StatusTooManyRequests)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			http.Error(w, "the body cannot be read", http.StatusBadRequest)
			return
		}
		out, err := answer(r.Context(), r, body)
		switch {
		case errors.Is(err, errKey):
			e.failed(peer)
			http.Error(w, errKey.Error(), http.StatusUnauthorized)
		case errors.Is(err, errBody):
			http.Error(w, errBody.Error(), http.StatusBadRequest)
		case err != nil:
			e.log.Error("answer the Even App", "path", r.URL.Path, "error", err)
			http.Error(w, "internal", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			if err := json.NewEncoder(w).Encode(out); err != nil {
				e.log.Debug("the Even App went away", "error", err)
			}
		}
	})
}

// blocked tells how long an address with too many wrong keys has to wait.
func (e *Even) blocked(peer string) time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	if f := e.failures[peer]; f.count >= maxFailures {
		return failureWindow - time.Since(f.since)
	}
	return 0
}

func (e *Even) failed(peer string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for known, f := range e.failures {
		if time.Since(f.since) >= failureWindow {
			delete(e.failures, known)
		}
	}
	f, ok := e.failures[peer]
	if !ok {
		f.since = time.Now()
	}
	f.count++
	e.failures[peer] = f
}

// admit checks the key and remembers who came with it.
func (e *Even) admit(ctx context.Context, key, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	want, err := e.key(ctx)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(key), []byte(want)) != 1 {
		return errKey
	}
	if id == "" || len(id) > 256 {
		return nil
	}
	recipients, err := e.recipients(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(recipients, func(r recipient) bool { return r.ID == id })
	if i == 0 && time.Since(recipients[0].SeenAt) < 24*time.Hour {
		return nil
	}
	if i >= 0 {
		recipients = slices.Delete(recipients, i, i+1)
	}
	recipients = slices.Insert(recipients, 0, recipient{ID: id, SeenAt: time.Now()})
	if err := e.store.Put(ctx, recipientsKey, recipients[:min(len(recipients), maxRecipients)]); err != nil {
		return fmt.Errorf("save the recipients: %w", err)
	}
	return nil
}

func (e *Even) known(ctx context.Context, id string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	recipients, err := e.recipients(ctx)
	return id != "" && slices.ContainsFunc(recipients, func(r recipient) bool { return r.ID == id }), err
}

func (e *Even) recipients(ctx context.Context) ([]recipient, error) {
	var list []recipient
	if _, err := e.store.Get(ctx, recipientsKey, &list); err != nil {
		return nil, fmt.Errorf("read the recipients: %w", err)
	}
	return list, nil
}

// board is the content of the widget. Every field is ready to be shown and is
// empty when there is nothing to say. Times are absolute, because the glasses
// keep the last text for as long as the Even App does not run.
type board struct {
	Next    string `json:"next"`    // the current or next event
	Waiting string `json:"waiting"` // what waits for the owner, a line each
	Weather string `json:"weather"`
	Later   string `json:"later"` // events after the next one, a line each
	Updated string `json:"updated"`
}

func (e *Even) board(ctx context.Context) board {
	lang, zone := e.settings.Get().Lang, e.settings.Zone()
	at := time.Now().In(zone)
	now := e.now(ctx)
	out := board{
		Next:    core.Text(lang, "На сегодня всё", "Nothing more today"),
		Updated: core.Text(lang, "в ", "at ") + at.Format("15:04"),
	}
	if now.Next != nil {
		out.Next = cut(line(lang, at, *now.Next), 46) // two lines, one more is for the next text
		if now.Next.LeaveAt != nil && now.Next.LeaveAt.After(at) {
			out.Next += "\n" + core.Text(lang, "выйти в ", "leave at ") + now.Next.LeaveAt.In(zone).Format("15:04")
		} else if now.Next.Place != "" {
			out.Next += "\n" + now.Next.Place
		}
	}
	var waiting []string
	for _, a := range now.Attention[:min(len(now.Attention), 2)] {
		waiting = append(waiting, "◆ "+cut(a.Text, 40))
	}
	out.Waiting = strings.Join(waiting, "\n")
	if w := now.Weather; w != nil {
		out.Weather = strings.Replace(fmt.Sprintf("%.0f° %s", w.Temp, w.Text), "-", "−", 1)
		if w.Later != "" {
			out.Weather += "\n" + w.Later // the small view shows only the first line
		}
	}
	events, err := e.agenda(ctx)
	if err != nil {
		e.log.Info("the widget has no agenda", "error", err)
	}
	out.Later = later(lang, at, now.Next, events)
	for _, field := range []*string{&out.Next, &out.Waiting, &out.Weather, &out.Later} {
		*field = fit(*field)
	}
	return out
}

// later lists what follows today and tomorrow.
func later(lang proto.Lang, at time.Time, next *proto.Event, events []proto.Event) string {
	end := time.Date(at.Year(), at.Month(), at.Day()+2, 0, 0, 0, 0, at.Location())
	events = slices.DeleteFunc(slices.Clone(events), func(event proto.Event) bool {
		return !event.End.After(at) || !event.Start.Before(end) || next != nil && event.ID == next.ID
	})
	slices.SortStableFunc(events, func(a, b proto.Event) int { return a.Start.Compare(b.Start) })
	var lines []string
	for _, event := range events[:min(len(events), 4)] {
		lines = append(lines, cut(line(lang, at, event), 46))
	}
	return strings.Join(lines, "\n")
}

// line is one event: "15:00 Созвон", "до 15:30 Созвон", "завтра 10:00 Созвон".
func line(lang proto.Lang, at time.Time, event proto.Event) string {
	start := event.Start.In(at.Location())
	title := cmp.Or(event.Title, core.Text(lang, "без названия", "untitled"))
	day := ""
	switch start.Format(time.DateOnly) {
	case at.Format(time.DateOnly):
	case at.AddDate(0, 0, 1).Format(time.DateOnly):
		day = core.Text(lang, "завтра ", "tomorrow ")
	default:
		if start.After(at) {
			day = start.Format("02.01 ")
		}
	}
	switch {
	case event.AllDay:
		return day + core.Text(lang, "весь день ", "all day ") + title
	case !start.After(at):
		return core.Text(lang, "до ", "until ") + event.End.In(at.Location()).Format("15:04") + " " + title
	default:
		return day + start.Format("15:04") + " " + title
	}
}

func cut(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}

// fit keeps a text within the bytes the Even App takes for one container.
func fit(text string) string {
	if len(text) <= maxField {
		return text
	}
	return strings.ToValidUTF8(text[:maxField-len("…")], "") + "…"
}
