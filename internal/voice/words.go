package voice

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

// plain is text as it sounds: lower case words without punctuation.
func plain(text string) string {
	text = strings.ReplaceAll(strings.ToLower(text), "ё", "е")
	text = strings.NewReplacer("'", "", "’", "").Replace(text)
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

func phrases(lists ...string) map[string]bool {
	set := map[string]bool{}
	for _, list := range lists {
		for phrase := range strings.SplitSeq(list, "|") {
			set[phrase] = true
		}
	}
	return set
}

const stopWords = "стоп|остановись|останови|остановить|stop|stop it"

// Answers to an agent that asks for permission. Only a whole phrase counts:
// "разреши" inside a longer sentence may well follow a "не".
var (
	allow = phrases(
		"да|да конечно|да разреши|да разрешаю|да можно|разреши|разрешаю|разрешить|можно|одобряю|подтверждаю",
		"yes|yes please|yes allow|yes allow it|allow|allow it|approve|approved|yes approve")
	allowOnce = phrases(
		"да разреши один раз|разреши один раз|разрешаю один раз|разрешить один раз|разреши 1 раз|разрешить 1 раз|один раз|только один раз",
		"yes allow once|allow once|allow it once|allow this once|just once")
	allowSession = phrases(
		"разреши на сессию|разрешить на сессию|разреши на всю сессию|разреши до конца сессии|разреши до конца|разреши до конца задачи|разрешай до конца задачи",
		"allow for session|allow for this session|allow for the session|allow for the whole session|allow until the end")
	deny = phrases(
		"нет|нет запрети|нет запрещаю|нет не разрешаю|нет не разрешай|нет нельзя|нет не надо",
		"запрети|запрещаю|запретить|не разрешаю|не разрешай|не разрешать|нельзя|не надо|отклони|отклонить|отклоняю",
		"откажи|отказать|отказываю|отмена|отмени|не нужно|не делай|cancel|cancel it|nope",
		"no|no deny|no deny it|no dont|no dont allow|no dont allow it|deny|deny it|dont allow|dont allow it|do not allow|do not allow it|reject|reject it|no reject it")
	denyAndStop = phrases(stopWords, "нет остановись|нет стоп|запрети и остановись|запретить и остановить|no stop|deny and stop")

	// aboutPermission finds phrases that were probably meant as an answer.
	aboutPermission = regexp.MustCompile(`разреш|запре[тщ]|allow|deny|approve|reject`)
)

// verdict returns the key of the permission choice a phrase stands for, or "".
func verdict(text string, choices []proto.RequestChoice) string {
	words := plain(text)
	for _, c := range choices {
		if words != "" && plain(c.Label) == words {
			return c.Key
		}
	}
	switch {
	case allow[words]: // the first way to allow is the smallest one that is offered
		for _, c := range choices {
			if c.Allows {
				return c.Key
			}
		}
		return agent.ChoiceOnce
	case allowOnce[words]:
		return agent.ChoiceOnce
	case allowSession[words]:
		return agent.ChoiceSession
	case deny[words]:
		return agent.ChoiceDeny
	case denyAndStop[words]:
		return agent.ChoiceStop
	}
	return ""
}

var ordinals = []map[string]bool{
	phrases("1|первый|первое|первая|первую|один|one|first|the first"),
	phrases("2|второй|второе|вторая|вторую|два|two|second|the second"),
	phrases("3|третий|третье|третья|третью|три|three|third|the third"),
	phrases("4|четвертый|четвертое|четвертая|четвертую|четыре|four|fourth|the fourth"),
	phrases("5|пятый|пятое|пятая|пятую|пять|five|fifth|the fifth"),
}

var (
	optionWord = regexp.MustCompile(`^(вариант|номер|option|number) | (вариант|option|one)$`)
	bracketed  = regexp.MustCompile(`\([^)]*\)`)
)

// option returns the index of the option a phrase names, or -1.
func option(text string, options []proto.QuestionOption) int {
	words := plain(text)
	if words == "" {
		return -1
	}
	for i, o := range options {
		if words == plain(o.Label) || words == plain(bracketed.ReplaceAllString(o.Label, "")) {
			return i
		}
	}
	words = optionWord.ReplaceAllString(words, "")
	for i := range min(len(options), len(ordinals)) {
		if ordinals[i][words] {
			return i
		}
	}
	return -1
}

// Names of the agents as Whisper writes them, with Russian endings.
var (
	claude = regexp.MustCompile(`^(кл(о|оу|ау|ао|оо)(д|дд|т)(а|у|е|ом)?|[ck]l(au|a|o|ou|aw|ow)(d|de|dd|ed))$`)
	codex  = regexp.MustCompile(`^(к[оа][дт][еэыиао]кс(а|у|е|ом)?|[ck]o(d|dd|t)e?[eiay](x|cs|ks|cks))$`)

	// Words before the name: "эй, Клод", "попроси Кодекс", "ask Claude to".
	beforeName = phrases("эй|ей|хей|окей|ок|ну|так|а|слушай|привет|hey|hi|ok|okay|so",
		"хорошо|давай|значит|пожалуйста|please",
		"попроси|скажи|передай|поручи|пусть|спроси|ask|tell|let|have")
	hesitation = regexp.MustCompile(`^(э+м*|м+|u+[hm]+)$`)
)

type span struct {
	word       string
	start, end int
}

var wordPattern = regexp.MustCompile(`[\pL\pN]+`)

func spans(text string) []span {
	var all []span
	for _, at := range wordPattern.FindAllStringIndex(text, -1) {
		all = append(all, span{plain(text[at[0]:at[1]]), at[0], at[1]})
	}
	return all
}

// addressed reports whether text begins with an agent's name and returns what
// follows it.
func addressed(text string) (to proto.AgentID, rest string, ok bool) {
	words := spans(text)
	for len(words) > 1 && (beforeName[words[0].word] || hesitation.MatchString(words[0].word)) {
		words = words[1:]
	}
	if len(words) == 0 {
		return "", "", false
	}
	together := func(i int) bool { // no comma or full stop before words[i]
		return i < len(words) && strings.TrimSpace(text[words[i-1].end:words[i].start]) == ""
	}
	name := 0 // the last word of the name
	switch {
	case codex.MatchString(words[0].word):
		to = proto.Codex
	case len(words) > 1 && together(1) && codex.MatchString(words[0].word+words[1].word): // "код икс", "code x"
		to, name = proto.Codex, 1
	case claude.MatchString(words[0].word):
		to = proto.Claude
		if together(1) && (words[1].word == "code" || words[1].word == "код" && !together(2)) {
			name = 1
		} else if words[0].word == "cloud" && together(1) && !cyrillic(text) {
			return "", "", false // "Cloud storage is full" calls nobody
		}
	default:
		return "", "", false
	}
	rest = strings.TrimLeftFunc(text[words[name].end:], func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",.:;!?…—–-", r)
	})
	if name+1 < len(words) && words[name+1].word == "to" { // "ask Claude to fix it"
		rest = strings.TrimSpace(text[words[name+1].end:])
	}
	return to, sentence(rest), true
}

func cyrillic(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
}

// sentence starts Russian text with a capital letter. English text may start
// with a command or a file name.
func sentence(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	if !unicode.Is(unicode.Cyrillic, first) {
		return text
	}
	return string(unicode.ToUpper(first)) + text[size:]
}

// Questions about an agent rather than work for it: "Клод закончил?"
var progress = phrases(
	"закончил|ты закончил|уже закончил|ты там закончил|готов|ты готов|готово|работает|еще работает|ты работаешь|ты еще работаешь",
	"как дела|как там дела|что делает|что ты делаешь|что ты сейчас делаешь|что там|статус",
	"done|are you done|is it done|finished|have you finished|are you finished|still working|status|what are you doing|what are you doing now")

// halt is said to an agent that should stop: "Клод, хватит".
var halt = phrases(stopWords, "стой|хватит|отмена|отмени|отмени задачу|останови задачу|cancel|cancel it|cancel the task|stop the task")

// A phrase that names no project but speaks about one.
var someProject = regexp.MustCompile(`(^| )(проект[а-я]*|репозитори[а-я]*|project|repo|repository)( |$)`)

var leads = regexp.MustCompile(`^(в|во|на|для|по|in|on|for|at|inside|within) `)

// asProject reports whether the words that rest lacks were said of a project: "in the
// project garden", or "in garden" at the edge of the sentence. Elsewhere a name may
// be an ordinary word: "fix the title on the garden page".
func asProject(text, rest string) bool {
	all, left := strings.Fields(plain(text)), strings.Fields(plain(rest))
	at := 0
	for at < min(len(all), len(left)) && all[at] == left[at] {
		at++
	}
	cut := strings.Join(all[at:max(at, at+len(all)-len(left))], " ")
	return someProject.MatchString(cut) || leads.MatchString(cut) && (at == 0 || at == len(left))
}

// goTo matches the words in front of a screen's name: "открой мой …".
var goTo = regexp.MustCompile(`^(открой|открыть|покажи|показать|перейди|перейти|вернись|вернуться|зайди|иди|` +
	`open|show me|show|go back|go|back|take me)( (мне|в|во|на|к|to))?( (мой|мою|мои|мое|экран|раздел|my|the))* `)

// places are the screens of the launcher by the names people use for them.
var places = map[string]proto.Link{}

func init() {
	for _, p := range []struct {
		screen    proto.Screen
		id, names string
	}{
		{proto.ScreenHome, "", "домой|на главную|главную|главная|на главный экран|главный экран|home|home screen|main screen"},
		{proto.ScreenAgents, "", "агенты|агентов|агентам|список агентов|задачи|задачи агентов|список задач|agents|agent list|tasks|task list"},
		{proto.ScreenCalendar, "", "календарь|календаря|расписание|calendar|schedule|agenda"},
		{proto.ScreenChat, "", "чат|чата|чат с ассистентом|ассистента|ассистент|chat|assistant"},
		{proto.ScreenListen, "", "разговор|разговора|режим разговора|conversation|conversation mode"},
		{proto.ScreenView, "messages", "сообщения|сообщение|сообщениям|уведомления|уведомлениям|messages|notifications"},
		{proto.ScreenView, "notes", "заметки|заметкам|список заметок|notes"},
		{proto.ScreenView, "reminders", "напоминания|напоминаниям|список напоминаний|reminders"},
		{proto.ScreenView, "maps", "карту|карта|карты|карте|навигацию|навигация|map|maps|navigation"},
		{proto.ScreenView, "media", "музыку|музыка|музыке|плеер|music|player|music player"},
		{proto.ScreenView, "weather", "погоду|погода|погоде|weather"},
	} {
		for name := range phrases(p.names) {
			places[name] = proto.Link{Screen: p.screen, ID: p.id}
		}
	}
}

// place returns the screen a short phrase names. asked is false for a bare name
// such as "музыка", which may as well be meant for the open screen.
func place(text string) (to proto.Link, asked, known bool) {
	words := strings.Join(slices.DeleteFunc(strings.Fields(plain(text)), func(word string) bool {
		return word == "пожалуйста" || word == "please"
	}), " ")
	name := goTo.ReplaceAllString(words, "")
	to, known = places[name]
	asked = name != words || to.Screen == proto.ScreenHome && name != "домой" && name != "home"
	return to, asked, known
}
