// Package phrase shapes texts for the small screen.
package phrase

import (
	"strings"
	"unicode/utf8"
)

// Cut shortens a text to a number of characters.
func Cut(text string, limit int) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return strings.TrimSpace(string([]rune(text)[:limit-1])) + "…"
}

// Short is the first line of a text, cut to a number of characters.
func Short(text string, limit int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return Cut(line, limit)
}

// Capital makes the first letter large.
func Capital(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	if size == 0 {
		return text
	}
	return strings.ToUpper(string(first)) + text[size:]
}
