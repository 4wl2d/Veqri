package phrase

import "testing"

func TestCut(t *testing.T) {
	for _, c := range []struct {
		text  string
		limit int
		want  string
	}{
		{" Обед\nс Леной ", 20, "Обед\nс Леной"},
		{"Обед с Леной", 12, "Обед с Леной"},
		{"Обед с Леной", 8, "Обед с…"},
	} {
		if got := Cut(c.text, c.limit); got != c.want {
			t.Errorf("Cut(%q, %d) = %q, want %q", c.text, c.limit, got, c.want)
		}
	}
}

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
