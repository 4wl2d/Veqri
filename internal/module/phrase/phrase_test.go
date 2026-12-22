package phrase

import "testing"

func TestShort(t *testing.T) {
	for _, c := range []struct {
		text  string
		limit int
		want  string
	}{
		{"", 5, ""},
		{"Обед", 4, "Обед"},
		{"Обед с Леной", 6, "Обед…"},
		{"  Список\nмолоко", 20, "Список"},
	} {
		if got := Short(c.text, c.limit); got != c.want {
			t.Errorf("Short(%q, %d) = %q, want %q", c.text, c.limit, got, c.want)
		}
	}
}

func TestCapital(t *testing.T) {
	for text, want := range map[string]string{"": "", "обед": "Обед", "call": "Call", "1 мая": "1 мая"} {
		if got := Capital(text); got != want {
			t.Errorf("Capital(%q) = %q", text, got)
		}
	}
}
