// Package reminders keeps what the owner must not forget: with a time it
// calls at that time, without one it is a thing to do.
package reminders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/module/phrase"
	"github.com/veqri/veqri/internal/module/when"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	home     = "reminders"
	undoKey  = "reminders.undo"
	undoTime = 10 * time.Minute
	maxText  = 1000 // characters
	listed   = 100
	atHome   = 3
)

type Module struct {
	store    *store.Store
	bus      core.Bus
	settings core.Settings
	alerts   core.Alerts
	wake     chan struct{}
}

type reminder struct {
	ID      string     `json:"id"`
	Text    string     `json:"text"`
	Due     *time.Time `json:"due,omitempty"`
	Done    *time.Time `json:"done,omitempty"`
	Alerted *time.Time `json:"alerted,omitempty"`
	Created time.Time  `json:"created"`
}

// change is the last thing the owner did, to take it back. It is stored, so
// that it survives a restart.
type change struct {
	Kind   string    `json:"kind"` // "added", "done" or "moved"
	Before reminder  `json:"before"`
	At     time.Time `json:"at"`
}

func New(store *store.Store, bus core.Bus, settings core.Settings, alerts core.Alerts) *Module {
	return &Module{store: store, bus: bus, settings: settings, alerts: alerts, wake: make(chan struct{}, 1)}
}

func (m *Module) text(ru, en string) string { return core.Text(m.settings.Get().Lang, ru, en) }

func (m *Module) now() time.Time { return time.Now().In(m.settings.Zone()) }

func (m *Module) at(t time.Time) string { return when.At(m.settings.Get().Lang, t, m.now()) }

func (m *Module) changed() {
	m.bus.Changed("modules")
	m.bus.Changed("now")
	m.bus.Changed("view:" + home)
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Module) Info(ctx context.Context) proto.ModuleInfo {
	info := proto.ModuleInfo{ID: home, Title: m.text("Напоминания", "Reminders"), Screen: proto.ScreenView}
	open, err := m.open(ctx)
	if err != nil {
		return info
	}
	now := m.now()
	for _, r := range open {
		if r.due(now) {
			info.Badge++
		}
	}
	if info.Badge > 0 {
		return info
	}
	for _, r := range open {
		if r.Due != nil && r.Due.Sub(now) < 24*time.Hour {
			info.Glance = r.Due.In(now.Location()).Format("15:04") + " " + phrase.Short(r.Text, 20)
			break
		}
	}
	return info
}

func (r reminder) due(now time.Time) bool { return r.Due != nil && !r.Due.After(now) }

// Home shows what is due.
func (m *Module) Home(ctx context.Context, now *proto.Now) {
	open, err := m.open(ctx)
	if err != nil {
		return
	}
	for _, r := range open {
		if len(now.Attention) == atHome || !r.due(time.Now()) {
			break
		}
		now.Attention = append(now.Attention, proto.Attention{
			ID: "reminder:" + r.ID, Text: phrase.Short(r.Text, 80), Open: proto.Link{Screen: proto.ScreenView, ID: home},
		})
	}
}

func (m *Module) View(ctx context.Context, path string) (proto.View, error) {
	if path != home {
		return proto.View{}, proto.Fail(proto.NotFound, m.text("Такого экрана нет.", "There is no such screen."))
	}
	open, err := m.open(ctx)
	if err != nil {
		return proto.View{}, err
	}
	view := proto.View{
		Title: m.text("Напоминания", "Reminders"),
		Talk:  m.text("скажите, о чём и когда напомнить", "say what to remind you of and when"),
		Empty: m.text("Напоминаний нет.", "No reminders."),
	}
	if len(open) > 0 {
		view.Status = strconv.Itoa(len(open))
	}
	now := m.now()
	for _, r := range open {
		row := proto.Row{ID: r.ID, Title: r.Text, Actions: []proto.Action{{ID: "done", Label: m.text("Готово", "Done")}}}
		if r.Due != nil {
			due := r.Due.In(now.Location())
			row.Lead, row.Meta = due.Format("15:04"), when.Day(m.settings.Get().Lang, due, now)
			if r.due(now) && when.Midnight(due).Equal(when.Midnight(now)) {
				row.Meta = m.text("пора", "now")
			}
		}
		view.Rows = append(view.Rows, row)
	}
	last, ok, err := m.undoable(ctx)
	if err != nil {
		return proto.View{}, err
	}
	if ok {
		label := map[string]string{
			"added": m.text("Убрать: ", "Remove: "),
			"done":  m.text("Вернуть: ", "Bring back: "),
			"moved": m.text("Вернуть время: ", "Bring back the time: "),
		}[last.Kind]
		view.Actions = []proto.Action{{ID: "undo", Label: label + phrase.Short(last.Before.Text, 24)}}
	}
	return view, nil
}

func (m *Module) Act(ctx context.Context, act proto.ViewAct) (proto.Outcome, error) {
	var receipt proto.Receipt
	var err error
	switch {
	case act.Path == home && act.Action == "done" && act.Row != "":
		receipt, err = m.done(ctx, act.Row)
	case act.Path == home && act.Action == "undo":
		receipt, err = m.undo(ctx)
	default:
		err = proto.Fail(proto.BadRequest, m.text("С напоминанием так нельзя.", "A reminder cannot do that."))
	}
	if err != nil {
		return proto.Outcome{}, err
	}
	return proto.Outcome{Receipt: &receipt}, nil
}

func (m *Module) done(ctx context.Context, id string) (proto.Receipt, error) {
	r, err := m.get(ctx, id)
	if err != nil {
		return proto.Receipt{}, err
	}
	if r.Done == nil {
		after, now := r, time.Now()
		after.Done = &now
		if err := m.save(ctx, "done", r, after); err != nil {
			return proto.Receipt{}, err
		}
	}
	return m.receipt(m.text("Готово", "Done"), r.Text), nil
}

func (m *Module) receipt(title, detail string) proto.Receipt {
	return proto.Receipt{Title: title, Detail: detail, Open: &proto.Link{Screen: proto.ScreenView, ID: home}}
}

func (m *Module) undo(ctx context.Context) (proto.Receipt, error) {
	last, ok, err := m.undoable(ctx)
	if err != nil {
		return proto.Receipt{}, err
	}
	if !ok {
		return proto.Receipt{}, proto.Fail(proto.Expired, m.text("Отменять уже нечего.", "There is nothing left to undo."))
	}
	err = m.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM kv WHERE key = ?", undoKey); err != nil {
			return err
		}
		if last.Kind == "added" {
			_, err := tx.ExecContext(ctx, "DELETE FROM reminders WHERE id = ?", last.Before.ID)
			return err
		}
		return write(ctx, tx, last.Before)
	})
	if err != nil {
		return proto.Receipt{}, fmt.Errorf("undo reminder: %w", err)
	}
	m.changed()
	return m.receipt(m.text("Отменено", "Undone"), last.Before.Text), nil
}

func (m *Module) undoable(ctx context.Context) (last change, ok bool, err error) {
	ok, err = m.store.Get(ctx, undoKey, &last)
	if err != nil {
		return last, false, fmt.Errorf("read last change: %w", err)
	}
	return last, ok && time.Since(last.At) <= undoTime, nil
}

// AddReminder saves a reminder. Without a due time it uses the one the text
// names, if any.
func (m *Module) AddReminder(ctx context.Context, text string, due *time.Time) (proto.Receipt, error) {
	if due == nil {
		if found, ok := when.Parse(text, m.now()); ok {
			if found.At.Before(time.Now()) {
				return proto.Receipt{}, m.over(found.At)
			}
			text, due = trimmed(found.Rest), &found.At
			if text == "" {
				text = m.text("Напоминание", "Reminder")
			}
		}
	}
	return m.add(ctx, text, due)
}

func (m *Module) over(at time.Time) error {
	day := when.At(m.settings.Get().Lang, at, m.now())
	return proto.Fail(proto.BadRequest, m.text("Это время уже прошло: "+day+". Назовите другое.",
		"That time is over: "+day+". Name another one."))
}

func (m *Module) add(ctx context.Context, text string, due *time.Time) (proto.Receipt, error) {
	text = phrase.Capital(strings.TrimSpace(text))
	if text == "" {
		return proto.Receipt{}, proto.Fail(proto.BadRequest, m.text("Скажите, о чём напомнить.", "Say what to remind you of."))
	}
	if utf8.RuneCountInString(text) > maxText {
		return proto.Receipt{}, proto.Fail(proto.BadRequest, m.text("Слишком длинно для напоминания. Сохраните это заметкой.",
			"That is too long for a reminder. Save it as a note."))
	}
	r := reminder{ID: ids.New(), Text: text, Due: due, Created: time.Now()}
	if err := m.save(ctx, "added", r, r); err != nil {
		return proto.Receipt{}, err
	}
	if due == nil {
		return m.receipt(m.text("Добавлено в дела", "Added to your list"), text), nil
	}
	detail := text
	if repeats.MatchString(text) {
		detail += "\n" + m.text("Один раз: повторять я не умею.", "Once only: I cannot repeat it.")
	}
	return m.receipt(m.text("Напомню ", "I will remind you ")+m.at(*due), detail), nil
}

// save writes a reminder together with the way back.
func (m *Module) save(ctx context.Context, kind string, before, after reminder) error {
	err := m.store.Put(ctx, undoKey, change{Kind: kind, Before: before, At: time.Now()})
	if err == nil && before.Alerted != nil {
		// The pop-up may still wait for the glasses.
		err = m.alerts.Raise(ctx, "reminder:"+before.ID, "", "")
	}
	if err == nil {
		err = write(ctx, m.store.DB(), after)
	}
	if err != nil {
		return fmt.Errorf("save reminder: %w", err)
	}
	m.changed()
	return nil
}

func write(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, r reminder) error {
	millis := func(t *time.Time) any {
		if t == nil {
			return nil
		}
		return store.Millis(*t)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO reminders(id, text, due_at, done_at, alerted_at, created_at) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET text = excluded.text, due_at = excluded.due_at, done_at = excluded.done_at, alerted_at = excluded.alerted_at`,
		r.ID, r.Text, millis(r.Due), millis(r.Done), millis(r.Alerted), store.Millis(r.Created))
	return err
}

func (m *Module) get(ctx context.Context, id string) (reminder, error) {
	found, err := m.query(ctx, "WHERE id = ?", id)
	if err != nil {
		return reminder{}, err
	}
	if len(found) == 0 {
		return reminder{}, proto.Fail(proto.NotFound, m.text("Этого напоминания уже нет.", "This reminder no longer exists."))
	}
	return found[0], nil
}

// open lists what is not done: by time, then the things without one.
func (m *Module) open(ctx context.Context) ([]reminder, error) {
	return m.query(ctx, "WHERE done_at IS NULL ORDER BY due_at IS NULL, due_at, created_at DESC LIMIT ?", listed)
}

func (m *Module) query(ctx context.Context, where string, args ...any) ([]reminder, error) {
	rows, err := m.store.DB().QueryContext(ctx, "SELECT id, text, due_at, done_at, alerted_at, created_at FROM reminders "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read reminders: %w", err)
	}
	defer rows.Close()
	var found []reminder
	for rows.Next() {
		var r reminder
		var due, done, alerted sql.NullInt64
		var created int64
		if err := rows.Scan(&r.ID, &r.Text, &due, &done, &alerted, &created); err != nil {
			return nil, fmt.Errorf("read reminders: %w", err)
		}
		r.Due, r.Done, r.Alerted, r.Created = store.NullTime(due), store.NullTime(done), store.NullTime(alerted), store.Time(created)
		found = append(found, r)
	}
	return found, rows.Err()
}

var (
	lead = regexp.MustCompile(`(?i)^(?:(?:пожалуйста|please)[\s,]+)?(?:напомни(?:те|ть)?(?:\s+мне)?|` +
		`(?:поставь|создай|добавь|сделай)\s+(?:мне\s+)?(?:новое\s+)?напоминание|(?:новое\s+)?напоминание|не\s+забудь|не\s+забыть|` +
		`remind\s+me|(?:set|add|create|make)\s+(?:me\s+)?(?:a\s+)?(?:new\s+)?reminder|reminder|don['’]t\s+forget)(?:$|[\s:,.—-]+)`)
	link    = regexp.MustCompile(`(?i)^(?:о\s+том,?\s+)?(?:что|чтобы|to|that)\s+`)
	shift   = regexp.MustCompile(`(?i)^(?:перенеси|отложи|передвинь|сдвинь|move|postpone|snooze|delay)(?:\s+(?:его|это|напоминание|it|this))?(?:\s+(?:to|until))?\s+`)
	repeats = regexp.MustCompile(`(?i)(?:^|\s)(?:кажд(?:ый|ую|ое|ые)|ежедневно|еженедельно|every)(?:\s|$)`)
)

// trimmed drops what only joins the request with its subject.
func trimmed(text string) string { return text[len(link.FindString(text)):] }

// Talk adds a reminder, or moves the one under the marker: "отложи на час".
func (m *Module) Talk(ctx context.Context, where proto.VoiceContext, text string) (proto.VoiceResult, error) {
	said := strings.TrimSpace(text)
	if verb := shift.FindString(said); verb != "" && where.Row != "" {
		receipt, ok, err := m.move(ctx, where.Row, said[len(verb):])
		if err != nil {
			return proto.VoiceResult{}, err
		}
		if ok {
			return proto.VoiceResult{Text: text, Receipt: &receipt}, nil
		}
	}
	receipt, err := m.AddReminder(ctx, trimmed(said[len(lead.FindString(said)):]), nil)
	if err != nil {
		return proto.VoiceResult{}, err
	}
	return proto.VoiceResult{Text: text, Receipt: &receipt}, nil
}

// move is false when the words name no time: "отложи деньги на отпуск" is a
// reminder of its own.
func (m *Module) move(ctx context.Context, id, to string) (proto.Receipt, bool, error) {
	r, err := m.get(ctx, id)
	if err != nil {
		return proto.Receipt{}, false, err
	}
	now := m.now()
	from := now
	if r.Due != nil && r.Due.After(now) {
		from = r.Due.In(now.Location())
	}
	at, ok := when.Shift(strings.TrimRight(to, " .!"), from)
	if !ok {
		found, named := when.Parse(to, now)
		if !named || found.Rest != "" {
			return proto.Receipt{}, false, nil
		}
		at = found.At
	}
	if at.Before(now) {
		return proto.Receipt{}, false, m.over(at)
	}
	after := r
	after.Due, after.Done, after.Alerted = &at, nil, nil
	if err := m.save(ctx, "moved", r, after); err != nil {
		return proto.Receipt{}, false, err
	}
	return m.receipt(m.text("Напомню ", "I will remind you ")+m.at(at), r.Text), true, nil
}

// Run calls when a reminder is due.
func (m *Module) Run(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	day := when.Midnight(m.now())
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-m.wake:
		case <-timer.C:
		}
		if today := when.Midnight(m.now()); !today.Equal(day) {
			day = today // the words "завтра" and "вчера" moved
			m.bus.Changed("view:" + home)
			m.bus.Changed("modules")
		}
		next, err := m.ring(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		// A timer stands still while the computer sleeps, so look at the clock
		// at least every minute.
		wait := time.Minute
		if next != nil {
			wait = max(0, min(wait, time.Until(*next)))
		}
		timer.Reset(wait)
	}
}

// ring raises an alert for everything due and returns the next due time.
func (m *Module) ring(ctx context.Context) (next *time.Time, err error) {
	waiting, err := m.query(ctx, "WHERE done_at IS NULL AND alerted_at IS NULL AND due_at IS NOT NULL ORDER BY due_at LIMIT ?", listed)
	if err != nil {
		return nil, err
	}
	var failed error
	for _, r := range waiting {
		if !r.due(time.Now()) {
			next = r.Due
			break
		}
		if err := m.alerts.Raise(ctx, "reminder:"+r.ID, phrase.Short(r.Text, 80), m.text("Напоминание, ", "Reminder, ")+m.at(*r.Due)); err != nil {
			failed = errors.Join(failed, fmt.Errorf("raise alert: %w", err))
			continue
		}
		if _, err := m.store.DB().ExecContext(ctx, "UPDATE reminders SET alerted_at = ? WHERE id = ? AND due_at = ?",
			store.Millis(time.Now()), r.ID, store.Millis(*r.Due)); err != nil {
			return nil, fmt.Errorf("mark reminder: %w", err)
		}
		m.bus.Changed("modules")
		m.bus.Changed("now")
		m.bus.Changed("view:" + home)
	}
	return next, failed
}
