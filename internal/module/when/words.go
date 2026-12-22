package when

import (
	"strings"
	"time"
)

type unit int

const (
	second unit = iota + 1
	minute
	hour
	day
	week
	month
	year
)

// span is a part of the day: its usual hour, and the hour it is over.
type span struct {
	name        string
	usual, over int
}

var (
	morning   = &span{"morning", 9, 12}
	afternoon = &span{"afternoon", 14, 17}
	evening   = &span{"evening", 19, 23}
	night     = &span{"night", 23, 24}
	tonight   = &span{"evening", 20, 23}
	am        = &span{name: "am"}
	pm        = &span{name: "pm"}
)

var units = table(map[unit]string{
	second: "секунду секунды секунд сек second seconds sec",
	minute: "минуту минуты минут минутку минуток мин minute minutes min mins",
	hour:   "час часа часов часик ч hour hours hr hrs",
	day:    "день дня дней сутки суток day days",
	week:   "неделю недели недель week weeks",
	month:  "месяц месяца месяцев month months",
	year:   "год года лет year years",
})

var months = table(map[time.Month]string{
	time.January:   "января янв january jan",
	time.February:  "февраля фев february feb",
	time.March:     "марта мар march mar",
	time.April:     "апреля апр april apr",
	time.May:       "мая may",
	time.June:      "июня июн june jun",
	time.July:      "июля июл july jul",
	time.August:    "августа авг august aug",
	time.September: "сентября сен september sep sept",
	time.October:   "октября окт october oct",
	time.November:  "ноября ноя november nov",
	time.December:  "декабря дек december dec",
})

var weekdays = table(map[time.Weekday]string{
	time.Monday:    "понедельник понедельнику понедельника monday",
	time.Tuesday:   "вторник вторнику вторника tuesday",
	time.Wednesday: "среда среду среде среды wednesday",
	time.Thursday:  "четверг четвергу четверга thursday",
	time.Friday:    "пятница пятницу пятнице пятницы friday",
	time.Saturday:  "суббота субботу субботе субботы saturday",
	time.Sunday:    "воскресенье воскресенью воскресенья sunday",
})

var spans = table(map[*span]string{
	morning:   "утром morning",
	afternoon: "днем afternoon",
	evening:   "вечером evening",
	night:     "ночью night",
	tonight:   "tonight",
})

// ofDay follows an hour: "девять утра", "9 pm".
var ofDay = table(map[*span]string{
	morning:   "утра",
	afternoon: "дня",
	evening:   "вечера",
	night:     "ночи",
	am:        "am a.m",
	pm:        "pm p.m",
})

var (
	cardinals = numbers(
		"ноль zero",
		"один одна одно одну одного одной one", "два две двух two", "три трех three",
		"четыре четырех four", "пять five", "шесть six", "семь seven", "восемь восьми eight",
		"девять nine", "десять ten", "одиннадцать eleven", "двенадцать twelve",
		"тринадцать thirteen", "четырнадцать fourteen", "пятнадцать fifteen",
		"шестнадцать sixteen", "семнадцать seventeen", "восемнадцать eighteen",
		"девятнадцать nineteen", "двадцать twenty")
	ordinals = numbers(
		"",
		"первого first", "второго second", "третьего third", "четвертого fourth", "пятого fifth",
		"шестого sixth", "седьмого seventh", "восьмого eighth", "девятого ninth", "десятого tenth",
		"одиннадцатого eleventh", "двенадцатого twelfth", "тринадцатого thirteenth",
		"четырнадцатого fourteenth", "пятнадцатого fifteenth", "шестнадцатого sixteenth",
		"семнадцатого seventeenth", "восемнадцатого eighteenth", "девятнадцатого nineteenth",
		"двадцатого twentieth")
)

func init() {
	for value, words := range map[int]string{
		30: "тридцать thirty", 40: "сорок сорока forty", 50: "пятьдесят пятидесяти fifty",
	} {
		addNumber(cardinals, value, words)
	}
	addNumber(ordinals, 30, "тридцатого thirtieth")
}

// set holds words for a yes or no question.
type set map[string]bool

func words(list string) set {
	s := set{}
	for _, word := range strings.Fields(list) {
		s[word] = true
	}
	return s
}

var (
	// before stands in front of an hour that is a point in time.
	before = words("в во к ко на около at by around")
	// toDay stands in front of a day and belongs to it.
	toDay = words("в во на к ко до on by the for")
	// notDue means the time after it belongs to the text: "отчет за понедельник".
	notDue = words("с со от до за после из from since after until till")
	// notHour follows a number that counts or names something else.
	notHour = words("раз раза этаж этаже корпус корпусе кабинет кабинете подъезд подъезде " +
		"магазин магазине офис офисе комната комнате квартира квартире школа школе классе доме ряду " +
		"зале вагоне экземплярах человек году times")
	thisDay = words("этот эту это эти этих ближайший ближайшую ближайшее this")
	nextDay = words("следующий следующую следующее следующей next")
)

func table[T comparable](lists map[T]string) map[string]T {
	found := map[string]T{}
	for value, list := range lists {
		for _, word := range strings.Fields(list) {
			found[word] = value
		}
	}
	return found
}

func numbers(lists ...string) map[string]int {
	found := map[string]int{}
	for value, list := range lists {
		addNumber(found, value, list)
	}
	return found
}

func addNumber(found map[string]int, value int, list string) {
	for _, word := range strings.Fields(list) {
		found[word] = value
		// девять, девяти
		if stem, ok := strings.CutSuffix(word, "ь"); ok && word != "ноль" {
			found[stem+"и"] = value
		}
	}
}
