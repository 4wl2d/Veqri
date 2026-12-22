package when

import (
	"fmt"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/proto"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skip("no time zone data")
	}
	return loc
}

func TestISO(t *testing.T) {
	moscow := zone(t, "Europe/Moscow")
	for text, want := range map[string]string{
		"2026-12-25T15:00:00+03:00": "2026-12-25 15:00 false",
		"2026-12-25T15:00":          "2026-12-25 15:00 false",
		"2026-12-25T15:00+03:00":    "2026-12-25 15:00 false",
		"2026-12-25":                "2026-12-25 00:00 true",
		"2026-12-25T15:00:00Z":      "",
		"2026-02-30T15:00":          "",
		"tomorrow at nine":          "",
		"":                          "",
	} {
		got := ""
		if at, date, err := ISO(text, moscow); err == nil {
			got = fmt.Sprint(at.Format("2006-01-02 15:04"), " ", date)
		}
		if got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestFormat(t *testing.T) {
	now := time.Date(2026, 12, 22, 14, 32, 0, 0, time.UTC)
	for _, c := range []struct {
		at     time.Time
		ru, en string
	}{
		{now.Add(time.Hour), "сегодня в 15:32", "today at 15:32"},
		{now.Add(10 * time.Hour), "завтра в 00:32", "tomorrow at 00:32"},
		{now.Add(-15 * time.Hour), "вчера в 23:32", "yesterday at 23:32"},
		{now.AddDate(0, 0, 3), "пт 25 дек в 14:32", "Fri 25 Dec at 14:32"},
		{now.AddDate(1, 0, 0), "ср 22 дек 2027 в 14:32", "Wed 22 Dec 2027 at 14:32"},
	} {
		if ru, en := At(proto.Russian, c.at, now), At(proto.English, c.at, now); ru != c.ru || en != c.en {
			t.Errorf("%q %q, want %q %q", ru, en, c.ru, c.en)
		}
	}
}
