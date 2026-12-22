package notes

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

const selectMatching = `SELECT notes.id, notes.text, notes.created_at FROM notes_text
JOIN notes ON notes.n = notes_text.rowid WHERE notes_text MATCH ? ORDER BY rank, notes.n DESC LIMIT ?`

// search prefers notes with all the words and settles for some of them.
func (m *Module) search(ctx context.Context, query string, limit int) ([]note, error) {
	terms := terms(query)
	if len(terms) == 0 {
		if strings.TrimSpace(query) != "" {
			return nil, nil // only signs, nothing to look for
		}
		return m.recent(ctx, limit)
	}
	found, err := m.query(ctx, selectMatching, strings.Join(terms, " AND "), limit)
	if err != nil || len(found) > 0 || len(terms) == 1 {
		return found, err
	}
	return m.query(ctx, selectMatching, strings.Join(terms, " OR "), limit)
}

// small words say nothing about a note.
var small = map[string]bool{}

func init() {
	for _, word := range strings.Fields("а в во и из к ко на о об от по с со у я про для что где как это мне мой моя мои " +
		"заметка заметку заметки a an and the of in on to for my about with note notes") {
		small[word] = true
	}
}

// endings of Russian nouns and adjectives and the English plural, longest first.
var endings = strings.Fields("ями ами ого его ому ему ыми ими ах ях ов ев ей ой ый ий ая яя ое ее ом ем ам ям ую юю ою ею " +
	"ых их ым им ы и а я о е у ю ь й es s")

// stem cuts off what the grammar changes: "врача" becomes "врач", which begins
// "врачу" and "врачом" too.
func stem(word string) string {
	for _, ending := range endings {
		if cut, ok := strings.CutSuffix(word, ending); ok && utf8.RuneCountInString(cut) >= 3 {
			return cut
		}
	}
	return word
}

const consonants = "бвгджзклмнпрстфхцчшщ"

// fleeting adds the stems whose last vowel comes and goes: "рынок" and "рынка",
// "окно" and "окон". Shorter ones would begin too many other words.
func fleeting(stem string) []string {
	stems := []string{stem}
	letters := []rune(stem)
	last := len(letters) - 1
	if last < 2 || !strings.ContainsRune(consonants, letters[last]) {
		return stems
	}
	start, end := string(letters[:last]), string(letters[last])
	switch before := letters[last-1]; {
	case (before == 'о' || before == 'е') && last > 2:
		stems = append(stems, string(letters[:last-1])+end)
	case strings.ContainsRune(consonants, before):
		stems = append(stems, start+"о"+end, start+"е"+end)
	}
	return stems
}

// term looks for words that begin with the stem. The index tells ё from е and
// people rarely do, so every е may also be a ё.
func term(word string) string {
	var forms []string
	for _, base := range fleeting(stem(strings.ReplaceAll(word, "ё", "е"))) {
		forms = append(forms, `"`+base+`"*`)
		for i, r := range base {
			if r == 'е' {
				forms = append(forms, `"`+base[:i]+"ё"+base[i+len("е"):]+`"*`)
			}
		}
	}
	return "(" + strings.Join(forms, " OR ") + ")"
}

// terms are the telling words of the query, or all when none tells much.
func terms(query string) []string {
	split := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	var all, telling []string
	for _, word := range split {
		all = append(all, term(word))
		if !small[word] {
			telling = append(telling, term(word))
		}
	}
	if len(telling) > 0 {
		return telling
	}
	return all
}
