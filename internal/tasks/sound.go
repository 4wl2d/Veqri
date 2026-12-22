package tasks

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A recogniser writes a project's name the way it hears it: "eve777" comes back
// as "Ив 777", "и в 7 7 7" or "ив семьсот семьдесят семь". Names and phrases are
// therefore compared by sound, in a small alphabet of their own: Latin letters
// for the sounds, C for ч, S for ш, Z for ж, and digits.

var cyrillic = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e", 'ж': "Z", 'з': "z",
	'и': "i", 'й': "i", 'к': "k", 'л': "l", 'м': "m", 'н': "n", 'о': "o", 'п': "p", 'р': "r",
	'с': "s", 'т': "t", 'у': "u", 'ф': "f", 'х': "h", 'ц': "ts", 'ч': "C", 'ш': "S", 'щ': "S",
	'ъ': "", 'ы': "i", 'ь': "", 'э': "e", 'ю': "iu", 'я': "ia",
}

// spelling reads a Latin word letter by letter, as in "еве" for "eve".
var spelling = strings.NewReplacer(
	"ch", "C", "sh", "S", "ph", "f", "th", "t", "ck", "k", "qu", "kv",
	"ce", "se", "ci", "si", "cy", "si", "c", "k",
	"j", "dZ", "q", "k", "w", "v", "x", "ks", "y", "i",
)

// english reads a Latin word roughly as it is pronounced: "ив" for "eve".
var english = strings.NewReplacer(
	"tion", "Sn", "eway", "evei", "away", "avei", "igh", "ai", "dge", "dZe", "dg", "dZ",
	"ee", "i", "ea", "i", "oo", "u", "ou", "au", "ow", "ou", "ai", "ei", "ay", "ei", "ey", "i",
	"ew", "iu", "au", "o", "aw", "o", "oa", "ou", "ie", "i",
	"ch", "C", "sh", "S", "ph", "f", "th", "t", "wh", "v", "ck", "k", "qu", "kv",
	"ce", "se", "ci", "si", "cy", "si", "c", "k", "ge", "dZe", "gi", "dZi", "gy", "dZi",
	"j", "dZ", "q", "k", "w", "v", "x", "ks", "y", "i",
)

var longVowels = map[byte]string{'a': "ei", 'e': "i", 'i': "ai", 'o': "ou", 'u': "iu"}

// word is a piece of a name or of a phrase: letters of one alphabet or digits.
type word struct {
	start, end int    // in the text it came from
	text       string // lower case
	spelled    string // by letters
	spoken     string // as English, the same as spelled for a Russian word
	stem       string // spelled without a case ending
	number     *number
}

func isRussian(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
}

// split cuts text into words at spaces, punctuation, camel case and between
// letters and digits.
func split(text string) []word {
	var words []word
	start, last := -1, rune(0)
	flush := func(end int) {
		if start >= 0 {
			words = append(words, newWord(text, start, end))
		}
		start = -1
	}
	for at, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(at)
			continue
		}
		if start >= 0 {
			next, _ := utf8.DecodeRuneInString(text[at+utf8.RuneLen(r):])
			switch {
			case unicode.IsDigit(r) != unicode.IsDigit(last),
				unicode.IsUpper(r) && unicode.IsLower(last),
				unicode.IsUpper(r) && unicode.IsUpper(last) && unicode.IsLower(next):
				flush(at)
			}
		}
		if start < 0 {
			start = at
		}
		last = r
	}
	flush(len(text))
	return words
}

func newWord(text string, start, end int) word {
	w := word{start: start, end: end, text: strings.ToLower(text[start:end])}
	if n, ok := numberOf(w.text); ok {
		w.number = &n
		return w
	}
	if isRussian(w.text) {
		w.spelled = russianSound(w.text)
		w.spoken = w.spelled
		w.stem = russianSound(withoutEnding(w.text))
		return w
	}
	plain := strings.Map(func(r rune) rune {
		if r < 'a' || r > 'z' {
			return -1
		}
		return r
	}, w.text)
	w.spelled = single(spelling.Replace(plain))
	w.spoken = englishSound(plain)
	w.stem = w.spelled
	if n := len(w.stem); n > 4 && vowel(w.stem[n-1]) {
		w.stem = w.stem[:n-1]
	}
	return w
}

func russianSound(text string) string {
	var out strings.Builder
	for _, r := range text {
		out.WriteString(cyrillic[r])
	}
	return single(out.String())
}

func englishSound(text string) string {
	// The last e is silent and makes the vowel before it long: site, code, notes.
	body, plural := text, ""
	if strings.HasSuffix(text, "es") {
		body, plural = text[:len(text)-1], "s"
	}
	n := len(body)
	if n < 3 || body[n-1] != 'e' || vowel(body[n-2]) {
		return single(english.Replace(text))
	}
	long, ok := longVowels[body[n-3]]
	if ok && (n == 3 || !vowel(body[n-4])) {
		return single(english.Replace(body[:n-3]) + long + strings.TrimSuffix(english.Replace(body[n-2:]), "e") + plural)
	}
	return single(strings.TrimSuffix(english.Replace(body), "e") + plural)
}

// single drops doubled letters: nobody hears them.
func single(sound string) string {
	out := make([]byte, 0, len(sound))
	for i := range len(sound) {
		if i == 0 || sound[i] != sound[i-1] {
			out = append(out, sound[i])
		}
	}
	return string(out)
}

func vowel(c byte) bool { return strings.IndexByte("aeiou", c) >= 0 }

// Longest first.
var endings = strings.Fields(`ами ями ого его ому ему ыми ими
ах ях ам ям ом ем ём ой ей ов ев ую юю ая яя ое ее ые ие ый ий ых их ым им
а я у ю е и ы о й ь`)

func withoutEnding(text string) string {
	for _, ending := range endings {
		if stem, ok := strings.CutSuffix(text, ending); ok && utf8.RuneCountInString(stem) >= 3 {
			return stem
		}
	}
	return text
}

// number is a word that means a number. A literal is written in digits.
type number struct {
	digits  string
	value   int
	literal bool
	times   bool // "hundred", "тысячи": multiplies what stands before it
}

var numbers = func() map[string]number {
	all := map[string]number{}
	add := func(value int, names string) {
		for _, name := range strings.Fields(names) {
			all[name] = number{digits: strconv.Itoa(value), value: value}
		}
	}
	for value, names := range []string{
		"ноль нуль zero", "один одна одно one", "два две two", "три three", "четыре four", "пять five",
		"шесть six", "семь seven", "восемь eight", "девять nine", "десять ten", "одиннадцать eleven",
		"двенадцать twelve", "тринадцать thirteen", "четырнадцать fourteen", "пятнадцать fifteen",
		"шестнадцать sixteen", "семнадцать seventeen", "восемнадцать eighteen", "девятнадцать nineteen",
	} {
		add(value, names)
	}
	for i, names := range []string{
		"двадцать twenty", "тридцать thirty", "сорок forty", "пятьдесят fifty", "шестьдесят sixty",
		"семьдесят seventy", "восемьдесят eighty", "девяносто ninety",
	} {
		add(20+10*i, names)
	}
	for i, name := range strings.Fields("сто двести триста четыреста пятьсот шестьсот семьсот восемьсот девятьсот") {
		add(100+100*i, name)
	}
	for name, value := range map[string]int{"hundred": 100, "thousand": 1000, "тысяча": 1000, "тысячи": 1000, "тысяч": 1000} {
		all[name] = number{digits: strconv.Itoa(value), value: value, times: true}
	}
	return all
}()

func numberOf(text string) (number, bool) {
	if strings.Trim(text, "0123456789") == "" {
		return number{digits: text, literal: true}, true
	}
	n, ok := numbers[text]
	return n, ok
}

// digitsOf joins numbers spoken one after another: "четыре четыре четыре" and
// "семьсот семьдесят семь" are both 777.
func digitsOf(run []number) string {
	var parts []number
	for _, n := range run {
		if len(parts) > 0 && !n.literal {
			last := &parts[len(parts)-1]
			joins := !last.literal && n.value > 0 &&
				(last.value >= 20 && last.value%10 == 0 && n.value < 10 ||
					last.value >= 100 && last.value%100 == 0 && n.value < 100 ||
					last.value >= 1000 && last.value%1000 == 0 && n.value < 1000)
			if n.times && !last.literal && last.value > 0 {
				last.value *= n.value
				last.digits = strconv.Itoa(last.value)
				continue
			}
			if joins {
				last.value += n.value
				last.digits = strconv.Itoa(last.value)
				continue
			}
		}
		parts = append(parts, n)
	}
	var out strings.Builder
	for _, part := range parts {
		out.WriteString(part.digits)
	}
	return out.String()
}

// sounds joins words into the ways they may sound: by letters, as English, and
// by letters without the last case ending. Word borders do not count.
func sounds(words []word) [3]string {
	var out [3]string
	for i := 0; i < len(words); i++ {
		if words[i].number != nil {
			var run []number
			for ; i < len(words) && words[i].number != nil; i++ {
				run = append(run, *words[i].number)
			}
			i--
			digits := digitsOf(run)
			for way := range out {
				out[way] += digits
			}
			continue
		}
		out[0] += words[i].spelled
		out[1] += words[i].spoken
		if i == len(words)-1 {
			out[2] += words[i].stem
		} else {
			out[2] += words[i].spelled
		}
	}
	return out
}

// costs holds the price of hearing one sound instead of another in half steps,
// and at [0] the price of a sound too many. Sounds that are easily confused cost
// half, a wrong digit never passes.
var costs = func() (table ['z' + 1]['z' + 1]int) {
	price := func(c int) int {
		switch {
		case c >= '0' && c <= '9':
			return 8
		case vowel(byte(c)):
			return 1
		}
		return 2
	}
	for a := 1; a < len(table); a++ {
		table[a][0], table[0][a] = price(a), price(a)
		for b := 1; b < len(table); b++ {
			if a != b {
				table[a][b] = max(price(a), price(b))
			}
		}
	}
	for _, pair := range []string{"bp", "dt", "gk", "zs", "vf", "SZ", "SC", "Ss", "gh", "kh"} {
		table[pair[0]][pair[1]], table[pair[1]][pair[0]] = 1, 1
	}
	return table
}()

// distance is the edit distance between two sounds in half steps.
func distance(a, b string) int {
	var space [64]int
	row := append(space[:0], 0)
	for j := range len(b) {
		row = append(row, row[j]+costs[0][b[j]])
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] += costs[a[i]][0]
		for j := range len(b) {
			best := min(diagonal+costs[a[i]][b[j]], row[j+1]+costs[a[i]][0], row[j]+costs[0][b[j]])
			diagonal, row[j+1] = row[j+1], best
		}
	}
	return row[len(b)]
}

// alike compares two names in every way they may sound. like is 100 for the same
// sound and falls with every difference, cost is the distance.
func alike(want, heard [3]string) (like, cost int) {
	compare := func(a, b string, extra int) {
		length := max(len(a), len(b))
		if length == 0 || length > 2*min(len(a), len(b)) {
			return // too different to look closer
		}
		d := distance(a, b)
		if l := 100 - 50*d/length - extra; l > like {
			like, cost = l, d+min(extra, 1)
		}
	}
	for _, a := range want[:2] {
		for _, b := range heard[:2] {
			compare(a, b, 0)
		}
	}
	compare(want[2], heard[2], 2) // the same but for the case ending
	return like, cost
}

// aliases are other ways to say or write a name: as separate words, in Russian
// letters, in Latin letters.
func aliases(name string) []string {
	words := split(name)
	way := func(write func(word) string) string {
		parts := make([]string, len(words))
		for i, w := range words {
			if w.number != nil && w.number.literal {
				parts[i] = w.text
			} else {
				parts[i] = write(w)
			}
		}
		return strings.Join(parts, " ")
	}
	latin := func(sound func(word) string) func(word) string {
		return func(w word) string {
			if isRussian(w.text) || sound(w) == "" {
				return w.text
			}
			return inRussian(sound(w))
		}
	}
	found := []string{
		way(func(w word) string { return w.text }),
		way(latin(func(w word) string { return w.spoken })),
		way(latin(func(w word) string { return w.spelled })),
		way(func(w word) string { return inLatin(w.text) }),
	}
	var out []string
	for _, alias := range found {
		if alias != "" && alias != strings.ToLower(name) && !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return out
}

var russianLetters = map[byte]string{
	'a': "а", 'b': "б", 'v': "в", 'g': "г", 'd': "д", 'e': "е", 'Z': "ж", 'z': "з", 'i': "и", 'k': "к",
	'l': "л", 'm': "м", 'n': "н", 'o': "о", 'p': "п", 'r': "р", 's': "с", 't': "т", 'u': "у", 'f': "ф",
	'h': "х", 'C': "ч", 'S': "ш",
}

func inRussian(sound string) string {
	var out strings.Builder
	for i := 0; i < len(sound); i++ {
		switch {
		case sound[i] == 'e' && i == 0:
			out.WriteString("э")
		case sound[i] == 'i' && i > 0 && vowel(sound[i-1]):
			out.WriteString("й")
		case strings.HasPrefix(sound[i:], "iu"):
			out.WriteString("ю")
			i++
		default:
			out.WriteString(russianLetters[sound[i]])
		}
	}
	return out.String()
}

var latinLetters = strings.NewReplacer(
	"а", "a", "б", "b", "в", "v", "г", "g", "д", "d", "е", "e", "ё", "yo", "ж", "zh", "з", "z", "и", "i",
	"й", "y", "к", "k", "л", "l", "м", "m", "н", "n", "о", "o", "п", "p", "р", "r", "с", "s", "т", "t",
	"у", "u", "ф", "f", "х", "h", "ц", "ts", "ч", "ch", "ш", "sh", "щ", "sch", "ъ", "", "ы", "y", "ь", "",
	"э", "e", "ю", "yu", "я", "ya",
)

func inLatin(text string) string { return latinLetters.Replace(text) }
