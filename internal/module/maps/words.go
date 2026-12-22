package maps

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

// wish is what a phrase such as "до ближайшей аптеки пешком" asks for.
type wish struct {
	query string // what to look for, in the form a map uses
	heard string // the same words as they were said, when that differs
	by    mode   // "" when it was not named
}

var (
	byWords = []struct {
		by    mode
		words *regexp.Regexp
	}{
		{foot, regexp.MustCompile(`(?i)(^|\s)(пешком|walking|on foot)(\s|$)`)},
		{bike, regexp.MustCompile(`(?i)(^|\s)((на )?велосипеде?|(by )?bike|cycling)(\s|$)`)},
		{car, regexp.MustCompile(`(?i)(^|\s)((на )?машин[еа]|(by )?car|driving)(\s|$)`)},
	}
	lead = regexp.MustCompile(`(?i)^(найди|найти|покажи|где|есть|тут|здесь|маршрут|проложи|построй|дорог[ау]|как|пройти|дойти|доехать|` +
		`добраться|поехали|пойд[её]м|ид[её]м|веди|отведи|сходить|я|мне|хочу|нужн[аоы]?|ближайш\p{L}+|рядом|поблизости|find|show|where|is|the|a|an|nearest|closest|` +
		`route|way|directions|navigate|take|me|go|how|do|i|get)\s+`)
	toward = regexp.MustCompile(`(?i)^(до|в|во|на|к|ко|to)\s+`)
	trail  = regexp.MustCompile(`(?i)\s+(рядом|поблизости|неподал[её]ку|здесь|тут|рядом со мной|недалеко|nearby|near me|around here|please|пожалуйста)$`)
)

func understand(phrase string) wish {
	text := " " + strings.Map(func(r rune) rune {
		if strings.ContainsRune("?!«»\"", r) {
			return ' '
		}
		return r
	}, phrase)
	text = strings.Trim(strings.Join(strings.Fields(text), " "), " .,")
	var w wish
	for _, entry := range byWords {
		if entry.words.MatchString(text) {
			w.by = entry.by
			text = strings.TrimSpace(entry.words.ReplaceAllString(text, " "))
			break
		}
	}
	direction := ""
	for {
		shorter := trail.ReplaceAllString(lead.ReplaceAllString(text, ""), "")
		if found := toward.FindStringSubmatch(shorter); found != nil {
			direction = strings.ToLower(found[1])
			shorter = shorter[len(found[0]):]
		}
		if shorter == text {
			break
		}
		text = shorter
	}
	w.query, w.heard = text, ""
	switch direction {
	case "до":
		w.query = swapEnds(text, genitive)
	case "в", "во", "на":
		w.query = swapEnds(text, accusative)
	}
	if w.query != text {
		w.heard = text
	}
	return w
}

// caseEnds turns the ends of Russian words back into the nominative, which is
// how places are written on a map. Longer ends come first.
type caseEnds struct{ adjective, noun [][2]string }

var (
	genitive = caseEnds{
		adjective: [][2]string{{"ского", "ский"}, {"цкого", "цкий"}, {"шого", "шой"}, {"ого", "ый"}, {"его", "ий"}, {"ой", "ая"}, {"ей", "яя"}},
		noun: [][2]string{
			{"ии", "ия"}, {"еи", "ея"}, {"ки", "ка"}, {"ги", "га"}, {"хи", "ха"}, {"чи", "ча"}, {"щи", "ща"}, {"ши", "ша"}, {"жи", "жа"},
			{"и", "ь"}, {"ы", "а"}, {"ея", "ей"}, {"ая", "ай"}, {"а", ""}, {"я", "ь"},
		},
	}
	accusative = caseEnds{
		adjective: [][2]string{{"ую", "ая"}, {"юю", "яя"}},
		noun:      [][2]string{{"у", "а"}, {"ю", "я"}},
	}
)

// swapEnds changes the adjectives at the beginning and the first noun. What
// follows belongs to the name: "парка Горького" is "парк Горького".
func swapEnds(text string, ends caseEnds) string {
	words := strings.Fields(text)
	for i, word := range words {
		if changed := swapEnd(word, ends.adjective); changed != word && i+1 < len(words) {
			words[i] = changed
			continue
		}
		words[i] = swapEnd(word, ends.noun)
		break
	}
	return strings.Join(words, " ")
}

func swapEnd(word string, ends [][2]string) string {
	for _, end := range ends {
		if stem, ok := strings.CutSuffix(word, end[0]); ok && utf8.RuneCountInString(stem) > 2 {
			return stem + end[1]
		}
	}
	return word
}

// favourite recognises the two places that have a name of their own.
func favourite(query string) string {
	switch strings.ToLower(query) {
	case "home", "дом", "домой", "дома", "дому":
		return "home"
	case "work", "office", "работа", "работу", "работы", "работе", "офис", "офиса":
		return "work"
	}
	return ""
}

var (
	remember = regexp.MustCompile(`(?i)(запомни|сохрани|remember|save)`)
	homeWord = regexp.MustCompile(`(?i)(дом|home)`)
	workWord = regexp.MustCompile(`(?i)(работ|офис|work|office)`)
)

// toRemember recognises "запомни это место как дом".
func toRemember(phrase string) (name string, ok bool) {
	if !remember.MatchString(phrase) {
		return "", false
	}
	switch {
	case homeWord.MatchString(phrase):
		return "home", true
	case workWord.MatchString(phrase):
		return "work", true
	}
	return "", true
}

// says reports whether the phrase is one of the commands and nothing more:
// "поехали" starts a route, "поехали домой" names a place.
func says(phrase string, commands ...string) bool {
	return slices.Contains(commands, strings.ToLower(strings.TrimFunc(phrase, func(r rune) bool { return !unicode.IsLetter(r) })))
}

// far writes a distance the way people say it.
func far(lang proto.Lang, metres float64) string {
	switch {
	case metres < 995:
		return fmt.Sprintf("%.0f ", max(10, math.Round(metres/10)*10)) + core.Text(lang, "м", "m")
	case metres < 9950:
		number := strings.TrimSuffix(fmt.Sprintf("%.1f", metres/1000), ".0")
		return core.Text(lang, strings.Replace(number, ".", ",", 1)+" км", number+" km")
	default:
		return fmt.Sprintf("%.0f ", metres/1000) + core.Text(lang, "км", "km")
	}
}

func lasting(lang proto.Lang, d time.Duration) string {
	minutes := max(1, int(math.Round(d.Minutes())))
	text := ""
	if hours := minutes / 60; hours > 0 {
		text = fmt.Sprintf("%d ", hours) + core.Text(lang, "ч", "h")
		if minutes %= 60; minutes == 0 {
			return text
		}
		text += " "
	}
	return text + fmt.Sprintf("%d ", minutes) + core.Text(lang, "мин", "min")
}

func (by mode) word(lang proto.Lang) string {
	switch by {
	case bike:
		return core.Text(lang, "велосипед", "bike")
	case car:
		return core.Text(lang, "машина", "car")
	default:
		return core.Text(lang, "пешком", "on foot")
	}
}

// words names the manoeuvre, starting with a capital letter.
func (t turn) words(lang proto.Lang) string {
	text := func(ru, en string) string { return core.Text(lang, ru, en) }
	side := map[string]string{
		"left":         text("налево", "left"),
		"right":        text("направо", "right"),
		"slight left":  text("левее", "slightly left"),
		"slight right": text("правее", "slightly right"),
		"sharp left":   text("резко налево", "sharp left"),
		"sharp right":  text("резко направо", "sharp right"),
		"uturn":        text("развернитесь", "turn round"),
		"straight":     text("прямо", "straight on"),
	}[t.side]
	words := cmp.Or(side, text("прямо", "straight on"))
	switch t.kind {
	case "arrive":
		words = text("цель", "destination")
	case "depart":
		words = text("начало", "start")
	case "fork", "merge", "on ramp", "off ramp":
		if strings.Contains(t.side, "left") {
			words = text("держитесь левее", "keep left")
		} else if strings.Contains(t.side, "right") {
			words = text("держитесь правее", "keep right")
		}
	case "roundabout", "rotary":
		words = text("круговое движение", "roundabout")
		if t.exit > 0 {
			words = fmt.Sprintf(text("на кольце %d-й съезд", "roundabout, exit %d"), t.exit)
		}
	}
	return capital(words)
}

func capital(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	if size == 0 {
		return text
	}
	return string(unicode.ToUpper(first)) + text[size:]
}
