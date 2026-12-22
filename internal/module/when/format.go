// Package when writes times the way people say them, in Russian and English, and
// reads the ones that a model writes.
package when

import (
	"fmt"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

var (
	daysRu   = [...]string{"вс", "пн", "вт", "ср", "чт", "пт", "сб"}
	monthsRu = [...]string{"янв", "фев", "мар", "апр", "мая", "июн", "июл", "авг", "сен", "окт", "ноя", "дек"}
)

// Date is "пт 25 дек" or "Fri 25 Dec".
func Date(lang proto.Lang, t time.Time) string {
	return core.Text(lang,
		fmt.Sprintf("%s %d %s", daysRu[t.Weekday()], t.Day(), monthsRu[t.Month()-1]),
		t.Format("Mon 2 Jan"))
}

// Day names the day of t next to now: "завтра", or the date when it is further
// away. The year is there when the date alone could mean another one.
func Day(lang proto.Lang, t, now time.Time) string {
	t = t.In(now.Location())
	switch Midnight(t) {
	case Midnight(now).AddDate(0, 0, -1):
		return core.Text(lang, "вчера", "yesterday")
	case Midnight(now):
		return core.Text(lang, "сегодня", "today")
	case Midnight(now).AddDate(0, 0, 1):
		return core.Text(lang, "завтра", "tomorrow")
	}
	date := Date(lang, t)
	if t.Before(now.AddDate(0, -6, 0)) || t.After(now.AddDate(0, 6, 0)) {
		date += fmt.Sprintf(" %d", t.Year())
	}
	return date
}

// At is "завтра в 09:00".
func At(lang proto.Lang, t, now time.Time) string {
	return Day(lang, t, now) + core.Text(lang, " в ", " at ") + t.In(now.Location()).Format("15:04")
}

// Midnight is the start of t's day in t's zone.
func Midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}
