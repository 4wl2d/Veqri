package tasks

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/proto"
)

func set(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

var (
	projectWords = set(`проект проекта проекту проекте проектом папка папки папку папке папкой
репозиторий репозитория репозитории репозиторию репо репа репе репу project repo repository folder app`)
	pointers = set("мой моя моё моем моём моего моей нашем нашего нашей этом этого этой the my our this")
	// Words that lead to the project and mean nothing without its name. "Из" and
	// "к" are not here: "перенеси код из лампы" needs its lamp.
	leads = set("в во на для по in on for at inside within")
	// "В 555 строке" is a line and not kit555.
	lines = set("строке строчке")
)

// mention is the place in a phrase that sounds like a project's name.
type mention struct {
	project  proto.Project
	like     int // 0 to 100
	cost     int // differences from the name
	partial  bool
	score    int // like, and how the words around speak for a project
	from, to int // words of the name
	// The part to cut out together with the connecting words, as bytes. It is
	// empty when the sentence needs the name.
	start, end int
}

// clear reports whether the phrase means this project if no other fits.
// "In the project" makes up for a name that was heard worse.
func (m mention) clear() bool {
	heard := m.partial || m.like >= 85 || m.like >= 80 && m.score >= 110
	return heard && m.score >= 95 && (m.cost == 0 || m.end > 0)
}

// inside reports whether m is only a piece of a longer name.
func (m mention) inside(long mention) bool {
	return !long.partial && long.from <= m.from && m.to <= long.to && long.to-long.from > m.to-m.from
}

// find returns the projects a phrase may mean, best first, and whether the first
// is clearly meant.
func find(projects []proto.Project, phrase string) (found []mention, sure bool) {
	heard := listen(phrase)
	for _, project := range projects {
		if m, ok := bestMention(project, heard); ok {
			found = append(found, m)
		}
	}
	// "Лампа сайт" means lamp-site and not lamp, unless "сайт" is a guess.
	for i := range found {
		for _, long := range found {
			if !found[i].inside(long) {
				continue
			}
			lead := 5
			if long.cost <= found[i].cost {
				lead = 25
			}
			found[i].score = min(found[i].score, long.score-lead)
		}
	}
	slices.SortStableFunc(found, func(a, b mention) int { return cmp.Compare(b.score, a.score) })
	sure = len(found) > 0 && found[0].clear() && (len(found) == 1 || found[0].score-found[1].score >= 10)
	return found, sure
}

// speech is a phrase with the sounds of its parts, which every name asks for.
type speech struct {
	words []word
	parts map[[2]int][3]string
}

func listen(phrase string) speech { return speech{split(phrase), map[[2]int][3]string{}} }

func (s speech) part(from, to int) [3]string {
	part, ok := s.parts[[2]int{from, to}]
	if !ok {
		part = sounds(s.words[from:to])
		s.parts[[2]int{from, to}] = part
	}
	return part
}

func bestMention(project proto.Project, heard speech) (best mention, ok bool) {
	words := heard.words
	value := 0
	consider := func(name []word, partial bool) {
		want := sounds(name)
		length := len(want[0])
		enough := 75
		switch {
		case length <= 2:
			enough = 98
		case length <= 4:
			enough = 85
		}
		for from := range words {
			for to := from + 1; to <= min(len(words), from+len(name)+3); to++ {
				if to < len(words) && lines[words[to].text] {
					continue
				}
				m := mention{project: project, partial: partial, from: from, to: to}
				m.like, m.cost = alike(want, heard.part(from, to))
				if m.like < enough {
					continue
				}
				m.score = m.like
				if partial {
					m.score = m.score * 3 / 4
				}
				m.score += m.connect(words)
				// A longer name that fits says more than a short one.
				if v := m.score + 4*length; m.score >= 80 && v > value {
					best, value, ok = m, v, true
				}
			}
		}
	}
	name := split(project.Name)
	consider(name, false)
	for _, alias := range project.Aliases {
		consider(split(alias), false)
	}
	// "В проекте лампа" may mean lamp-site: a part needs the word "project".
	if len(name) > 1 {
		for i := range name {
			consider(name[i:i+1], true)
		}
	}
	return best, ok
}

// connect finds the connecting words around the name, "в моём проекте …" or
// "in the … project", and returns how much they speak for a project.
func (m *mention) connect(words []word) (bonus int) {
	from, to := m.from, m.to
	project := false
	if from > 0 && projectWords[words[from-1].text] {
		project = true
		from--
	} else if to < len(words) && projectWords[words[to].text] {
		project = true
		to++
	}
	if from > 0 && pointers[words[from-1].text] {
		from--
	}
	if project {
		bonus += 20
	}
	if from > 0 && leads[words[from-1].text] {
		from--
	} else if from > 0 {
		return bonus
	}
	m.start, m.end = words[from].start, words[to-1].end
	return bonus + 10
}

// caseEnding is written after a number: "в kit 555-м".
var caseEnding = regexp.MustCompile(`^(-\p{Cyrillic}{1,2})(?:\P{L}|$)`)

// without returns the phrase with the mention cut out.
func (m mention) without(phrase string) string {
	if m.end == 0 {
		return strings.TrimSpace(phrase)
	}
	before, after := strings.TrimSpace(phrase[:m.start]), phrase[m.end:]
	if ending := caseEnding.FindStringSubmatch(after); ending != nil {
		after = after[len(ending[1]):]
	}
	after = strings.TrimSpace(after)
	if before == "" {
		return capitalLike(phrase, strings.TrimLeft(after, " ,.;:!?—–-"))
	}
	if first, _ := utf8.DecodeRuneInString(after); after == "" || unicode.IsPunct(first) && first != '«' && first != '"' {
		before = strings.TrimRight(before, " ,;:—–-")
		return before + after
	}
	return before + " " + after
}

// capitalLike starts text with a capital letter if original did.
func capitalLike(original, text string) string {
	if first, _ := utf8.DecodeRuneInString(strings.TrimSpace(original)); !unicode.IsUpper(first) {
		return text
	}
	first, size := utf8.DecodeRuneInString(text)
	if size == 0 {
		return text
	}
	return string(unicode.ToUpper(first)) + text[size:]
}

const titleLength = 60

// titleOf names a task after the first sentence of its text, without the agent
// and the project, which stand next to the title anyway.
func titleOf(text string, project proto.Project, agents []string) string {
	text = strings.TrimSpace(text)
	title := withoutAgent(text, agents)
	if found, _ := find([]proto.Project{project}, title); len(found) > 0 {
		title = found[0].without(title)
	}
	title = firstSentence(title)
	if title == "" {
		title = firstSentence(text)
	}
	return capitalLike("A", shorten(title, titleLength))
}

// withoutAgent drops an agent's name from the start: "Клод, почини…".
func withoutAgent(text string, agents []string) string {
	words := split(text)
	if len(words) == 0 {
		return text
	}
	for _, agent := range agents {
		if like, _ := alike(sounds(split(agent)), sounds(words[:1])); like >= 85 {
			return capitalLike(text, strings.TrimLeft(text[words[0].end:], " ,.;:!?—–-"))
		}
	}
	return text
}

func firstSentence(text string) string {
	text = strings.TrimSpace(text)
	for at, r := range text {
		if r == '\n' {
			text = text[:at]
			break
		}
		if r != '.' && r != '!' && r != '?' && r != '…' {
			continue
		}
		// A point inside main.go or 1.2 ends nothing.
		if next, _ := utf8.DecodeRuneInString(text[at+utf8.RuneLen(r):]); at > 0 && (next == utf8.RuneError || unicode.IsSpace(next)) {
			text = text[:at]
			break
		}
	}
	return strings.Join(strings.Fields(strings.TrimRight(text, " .,;:!?…—–-")), " ")
}

// shorten cuts text to at most limit characters, at a space if there is one.
func shorten(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	cut := string([]rune(text)[:limit-1])
	if at := strings.LastIndexByte(cut, ' '); at > len(cut)/2 {
		cut = cut[:at]
	}
	return strings.TrimRight(cut, " ,;:—–-") + "…"
}
