package when

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Found is a point in time that a sentence names.
type Found struct {
	At   time.Time
	Rest string // the sentence without the words that name the time
}

// Parse finds the time in a sentence such as "завтра в девять позвонить маме"
// or "call mum in half an hour", in the zone of now. An hour that may be meant
// twice a day becomes the next sensible one. At is in the past only when the
// sentence says so: "сегодня в 9 утра" at noon.
func Parse(sentence string, now time.Time) (Found, bool) {
	s := read(sentence, now)
	at, ok := s.find()
	if !ok {
		return Found{Rest: strings.Join(s.words, " ")}, false
	}
	var rest []string
	for i, raw := range s.words {
		if s.plain[i] != used {
			rest = append(rest, raw)
		}
	}
	text := strings.TrimLeft(strings.Join(rest, " "), " ,.;:—–-")
	return Found{At: at, Rest: strings.TrimRight(text, " ,.;:—–-")}, true
}

// Shift moves from by a length such as "на час", "на два дня" or "by a week".
// Days and longer keep the hour.
func Shift(length string, from time.Time) (time.Time, bool) {
	s := read(length, from)
	i := 0
	if s.is(0, "на") || s.is(0, "for") || s.is(0, "by") {
		i++
	}
	halves, u, n := s.amount(i, true)
	if n == 0 || i+n != len(s.plain) {
		return time.Time{}, false
	}
	return move(from, halves, u)
}

// move adds a number of half units. Half a day and the like are not understood.
func move(from time.Time, halves int, u unit) (time.Time, bool) {
	count := halves / 2
	switch u {
	case second:
		return from.Add(time.Duration(halves) * time.Second / 2), halves > 0
	case minute:
		return from.Add(time.Duration(halves) * time.Minute / 2), halves > 0
	case hour:
		return from.Add(time.Duration(halves) * time.Hour / 2), halves > 0
	case week:
		return from.AddDate(0, 0, 7*count), count > 0 && halves%2 == 0
	case month:
		return from.AddDate(0, count, 0), count > 0 && halves%2 == 0
	case year:
		return from.AddDate(count, 0, 0), count > 0 && halves%2 == 0
	}
	return from.AddDate(0, 0, count), count > 0 && halves%2 == 0
}

// used replaces a word that turned out to be a part of the time. Nothing
// matches it, so an expression never reaches across another one.
const used = "\x00"

var (
	meridiem = regexp.MustCompile(`(?i)\b(\d{1,2}(?:[:.]\d{2})?)([ap]\.?m\b\.?)`)
	hhmm     = regexp.MustCompile(`^(\d{1,2})([:.])([0-5]\d)$`)
	numeric  = regexp.MustCompile(`^(\d{1,2})\.(\d{2})(?:\.(\d{4}))?$`)
	iso      = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})$`)
	nth      = regexp.MustCompile(`^(\d{1,2})-?(?:го|е|ое|му|st|nd|rd|th)$`)
	digits   = regexp.MustCompile(`^\d{1,3}$`)
	digits2  = regexp.MustCompile(`^[0-5]\d$`)
)

func plain(raw string) string {
	word := strings.ReplaceAll(strings.ToLower(raw), "ё", "е")
	return strings.TrimFunc(word, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// scan holds a sentence. Its methods look at one place of it and return how
// many words they understood there, 0 for none.
type scan struct {
	now   time.Time
	words []string
	plain []string
}

func read(sentence string, now time.Time) *scan {
	s := &scan{now: now, words: strings.Fields(meridiem.ReplaceAllString(sentence, "$1 $2"))}
	for _, raw := range s.words {
		s.plain = append(s.plain, plain(raw))
	}
	return s
}

func (s *scan) at(i int) string {
	if i < 0 || i >= len(s.plain) {
		return ""
	}
	return s.plain[i]
}

func (s *scan) is(i int, phrase ...string) bool {
	for n, word := range phrase {
		if s.at(i+n) != word {
			return false
		}
	}
	return true
}

func (s *scan) take(i, n int) {
	for ; n > 0; n-- {
		s.plain[i+n-1] = used
	}
}

// first tries match at every word and takes the words of the first success.
func (s *scan) first(match func(i int) int) bool {
	for i := range s.plain {
		if n := match(i); n > 0 {
			s.take(i, n)
			return true
		}
	}
	return false
}

func (s *scan) find() (time.Time, bool) {
	var (
		date  time.Time // midnight of the named day
		clock hourMinute
		part  *span
		later time.Duration
	)
	if s.first(func(i int) (n int) { date, later, n = s.relative(i); return n }) && later > 0 {
		return s.now.Add(later), true
	}
	hasDay := !date.IsZero()
	if !hasDay {
		hasDay = s.first(func(i int) (n int) { date, part, n = s.day(i); return n })
	}
	hasClock := s.first(func(i int) (n int) { clock, n = s.clock(i); return n })
	if part == nil {
		s.first(func(i int) (n int) { part, n = s.part(i); return n })
	}
	if !hasDay {
		hasDay = s.first(func(i int) (n int) { date, n = s.looseDay(i); return n })
	}
	switch {
	case hasClock:
		if clock.part == nil {
			clock.part = part
		}
		return s.resolve(date, hasDay, clock), true
	case part != nil:
		return s.usual(date, hasDay, part), true
	case hasDay:
		return s.usual(date, true, morning), true
	}
	return time.Time{}, false
}

// usual picks the hour when only a day or a part of it was named.
func (s *scan) usual(date time.Time, hasDay bool, part *span) time.Time {
	today := Midnight(s.now)
	if hasDay && !date.Equal(today) {
		return onDay(date, part.usual, 0)
	}
	if at := onDay(today, part.usual, 0); at.After(s.now) {
		return at
	}
	soon := s.now.Add(time.Hour).Truncate(time.Minute)
	switch {
	case s.now.Hour() < part.over:
		return soon
	case !hasDay:
		return onDay(today.AddDate(0, 0, 1), part.usual, 0)
	}
	// "сегодня позвонить маме" after the morning: the evening, or soon.
	if at := onDay(today, evening.usual, 0); at.After(s.now) {
		return at
	}
	return soon
}

// hourMinute is a named hour. It is exact when it can only be meant once a day.
type hourMinute struct {
	hour, minute int
	exact        bool
	part         *span
}

func (s *scan) resolve(date time.Time, hasDay bool, c hourMinute) time.Time {
	today := Midnight(s.now)
	if !hasDay {
		date = today
	}
	if c.part != nil && c.hour <= 12 {
		c.hour, c.exact = c.part.hour(c.hour), true
	}
	at := func(day time.Time, hour int) time.Time { return onDay(day, hour, c.minute) }
	if c.exact || c.hour > 12 || c.hour == 0 {
		t := at(date, c.hour)
		// "сегодня ночью в два" said in the evening is the coming night.
		coming := c.part == night && c.hour < 6 && date.Equal(today)
		if !t.After(s.now) && (!hasDay || coming) {
			t = at(date.AddDate(0, 0, 1), c.hour)
		}
		return t
	}
	// Both halves of the day are possible: people mean the waking one.
	waking := c.hour
	if waking <= 6 {
		waking += 12
	}
	if !date.Equal(today) {
		return at(date, waking)
	}
	if near := at(today, c.hour); near.After(s.now) && near.Sub(s.now) <= 3*time.Hour {
		return near
	}
	if t := at(today, waking); t.After(s.now) {
		return t
	}
	if t := at(today, c.hour+12); c.hour < 12 && t.After(s.now) {
		return t
	}
	if hasDay {
		return at(today, waking)
	}
	return at(today.AddDate(0, 0, 1), waking)
}

// hour turns an hour of this part of the day into one of 24, where 24 is the
// midnight at the end of the day.
func (p *span) hour(h int) int {
	switch p {
	case am:
		return h % 12
	case pm:
		return h%12 + 12
	case afternoon:
		if h < 7 {
			return h + 12
		}
	case evening, tonight:
		if h > 0 {
			return h + 12
		}
	case night:
		if h > 7 {
			return h + 12
		}
	}
	return h
}

func onDay(day time.Time, hour, minute int) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, day.Location())
}

// relative understands "через два часа" and "in three days". Hours and minutes
// give a duration, longer units give a day.
func (s *scan) relative(i int) (date time.Time, later time.Duration, n int) {
	var halves int
	var u unit
	switch {
	case s.is(i, "через") || s.is(i, "спустя") || s.is(i, "in"):
		halves, u, n = s.amount(i+1, s.at(i) != "in")
		if n == 0 {
			return
		}
		n++
	case units[s.at(i)] != 0 && s.is(i+1, "через"): // "минут через десять"
		value, m := s.cardinal(i + 2)
		if m == 0 {
			return
		}
		halves, u, n = value*2, units[s.at(i)], 2+m
	default:
		if halves, u, n = s.amount(i, false); n == 0 || !s.is(i+n, "from", "now") {
			return date, 0, 0
		}
		n += 2
	}
	moved, ok := move(s.now, halves, u)
	if !ok {
		return date, 0, 0
	}
	if u > hour {
		date = Midnight(moved)
		if u == week {
			if w, m := s.weekday(i + n); m > 0 { // "через неделю в среду"
				date, n = date.AddDate(0, 0, (int(w)+6)%7-(int(date.Weekday())+6)%7), n+m
			}
		}
		return date, 0, n
	}
	later = moved.Sub(s.now)
	if u == hour { // "через час двадцать", "in 2 hours and 15 minutes"
		next := i + n
		if s.is(next, "и") || s.is(next, "and") {
			next++
		}
		if value, m := s.cardinal(next); m > 0 && value < 60 {
			if units[s.at(next+m)] == minute {
				later += time.Duration(value) * time.Minute
				n = next + m + 1 - i
			} else if value >= 10 && next == i+n && units[s.at(next+m)] == 0 && !notHour[s.at(next+m)] {
				later += time.Duration(value) * time.Minute
				n += m
			}
		}
	}
	return date, later, n
}

// amount understands "два часа", "полчаса", "полтора часа" and "an hour and a
// half", counted in halves of the unit. bare allows a unit without a number.
func (s *scan) amount(i int, bare bool) (halves int, u unit, n int) {
	half := func(i int) int {
		if s.is(i, "с", "половиной") {
			return 2
		}
		if s.is(i, "and", "a", "half") {
			return 3
		}
		return 0
	}
	switch word := s.at(i); {
	case word == "полчаса" || word == "полчасика":
		return 1, hour, 1
	case word == "полгода":
		return 12, month, 1
	case s.is(i, "half", "an", "hour"):
		return 1, hour, 3
	case word == "полтора" || word == "полторы" || word == "полутора":
		halves, n = 3, 1
	case word == "пару":
		halves, n = 4, 1
	case s.is(i, "a", "couple", "of"):
		halves, n = 4, 3
	case word == "a" || word == "an":
		halves, n = 2, 1
	default:
		if value, m := s.cardinal(i); m > 0 {
			halves, n = value*2, m
			if m := half(i + n); m > 0 {
				halves, n = halves+1, n+m
			}
		} else if bare {
			halves = 2
		} else {
			return 0, 0, 0
		}
	}
	u = units[s.at(i+n)]
	if u == 0 {
		return 0, 0, 0
	}
	n++
	if m := half(i + n); m > 0 && halves%2 == 0 {
		halves, n = halves+1, n+m
	}
	return halves, u, n
}

func (s *scan) cardinal(i int) (value, n int) { return s.number(i, cardinals, digits) }

// number reads digits or one or two words: "сорок", "сорок пять", "forty-five".
func (s *scan) number(i int, last map[string]int, figure *regexp.Regexp) (value, n int) {
	word := s.at(i)
	if figure.MatchString(word) {
		value, _ = strconv.Atoi(strings.TrimRightFunc(word, func(r rune) bool { return !unicode.IsDigit(r) }))
		return value, 1
	}
	if tens, ones, ok := strings.Cut(word, "-"); ok {
		if t, o := cardinals[tens], last[ones]; t >= 20 && o > 0 && o < 10 {
			return t + o, 1
		}
		return 0, 0
	}
	if t := cardinals[word]; t >= 20 {
		if o := last[s.at(i+1)]; o > 0 && o < 10 {
			return t + o, 2
		}
	}
	if value, ok := last[word]; ok {
		return value, 1
	}
	return 0, 0
}

// ordinal reads "25-го", "двадцать пятого", "25th".
func (s *scan) ordinal(i int) (value, n int) {
	if m := nth.FindStringSubmatch(s.at(i)); m != nil {
		value, _ = strconv.Atoi(m[1])
		return value, 1
	}
	return s.number(i, ordinals, nth)
}

// day understands a day that is named for certain. English may name a part of
// the day right after it: "tomorrow morning".
func (s *scan) day(i int) (date time.Time, part *span, n int) {
	if notDue[s.at(i-1)] {
		return
	}
	lead := 0
	if toDay[s.at(i)] {
		lead++
	}
	if s.is(i, "on", "the") {
		lead++
	}
	date, n = s.exactDay(i+lead, lead > 0)
	if n == 0 {
		return date, nil, 0
	}
	n += lead
	if exact, m := s.monthDay(i + n); m > 0 { // "в пятницу, 25 декабря"
		date, n = exact, n+m
	}
	switch s.at(i + n) {
	case "morning", "afternoon", "evening", "night":
		part = spans[s.at(i+n)]
		if part == night {
			part = tonight
		}
		n++
	}
	return date, part, n
}

func (s *scan) exactDay(i int, led bool) (time.Time, int) {
	today := Midnight(s.now)
	word := s.at(i)
	switch {
	case word == "сегодня" || word == "today":
		return today, 1
	case word == "завтра" || word == "tomorrow":
		return today.AddDate(0, 0, 1), 1
	case word == "послезавтра":
		return today.AddDate(0, 0, 2), 1
	case s.is(i, "day", "after", "tomorrow"):
		return today.AddDate(0, 0, 2), 3
	}
	if m := iso.FindStringSubmatch(word); m != nil {
		if date, ok := s.date(atoi(m[3]), time.Month(atoi(m[2])), atoi(m[1])); ok {
			return date, 1
		}
	}
	if m := numeric.FindStringSubmatch(word); m != nil && (m[3] != "" || !before[s.at(i-1)] || s.at(i-1) == "на") {
		if date, ok := s.date(atoi(m[1]), time.Month(atoi(m[2])), atoi(m[3])); ok {
			return date, 1
		}
	}
	if date, n := s.monthDay(i); n > 0 {
		return date, n
	}
	if number, n := s.ordinal(i); n > 0 && (led || s.is(i+n, "числа")) {
		if s.is(i+n, "числа") {
			n++
		} else if !nth.MatchString(word) {
			return today, 0 // "в первого" is no date
		}
		return s.nextNumber(number, n)
	}
	if number, n := s.cardinal(i); n > 0 && s.is(i+n, "числа") {
		return s.nextNumber(number, n+1)
	}

	// The Monday of the next week, to count weekdays from.
	monday := today.AddDate(0, 0, 7-(int(today.Weekday())+6)%7)
	inWeek := func(w time.Weekday) time.Time { return monday.AddDate(0, 0, (int(w)+6)%7) }
	if nextDay[word] {
		if s.at(i+1) == "неделе" || s.at(i+1) == "неделю" || s.at(i+1) == "week" {
			if w, n := s.weekday(i + 2); n > 0 {
				return inWeek(w), n + 2
			}
			return monday, 2
		}
		if w, ok := weekdays[s.at(i+1)]; ok {
			return inWeek(w), 2
		}
	}
	n := 0
	if thisDay[word] {
		n, led = 1, true
	}
	if !led {
		return today, 0
	}
	switch s.at(i + n) {
	case "выходные", "выходных", "weekend":
		if day := today.Weekday(); day == time.Saturday || day == time.Sunday {
			return today, n + 1
		}
		return s.coming(time.Saturday), n + 1
	}
	w, ok := weekdays[s.at(i+n)]
	if !ok {
		return today, 0
	}
	n++
	if s.is(i+n, "на", "следующей", "неделе") {
		return inWeek(w), n + 3
	}
	if s.is(i+n, "next", "week") {
		return inWeek(w), n + 2
	}
	return s.coming(w), n
}

// looseDay understands what is a day only when nothing better was found: a bare
// weekday, or "пятого" at an end of the sentence.
func (s *scan) looseDay(i int) (time.Time, int) {
	if notDue[s.at(i-1)] {
		return time.Time{}, 0
	}
	if w, ok := weekdays[s.at(i)]; ok {
		return s.coming(w), 1
	}
	word := s.at(i)
	if n := ordinals[word]; n > 0 && word[0] < unicode.MaxASCII {
		return time.Time{}, 0 // "do this first"
	}
	if number, n := s.ordinal(i); n > 0 && (i == 0 || s.at(i-1) == used || s.at(i+n) == "" || s.at(i+n) == used) {
		return s.nextNumber(number, n)
	}
	return time.Time{}, 0
}

func (s *scan) weekday(i int) (time.Weekday, int) {
	n := 0
	if toDay[s.at(i)] {
		n++
	}
	if w, ok := weekdays[s.at(i+n)]; ok {
		return w, n + 1
	}
	return 0, 0
}

// coming is the next such weekday after today: for today people say "сегодня".
func (s *scan) coming(w time.Weekday) time.Time {
	today := Midnight(s.now)
	return today.AddDate(0, 0, (int(w)-int(today.Weekday())+6)%7+1)
}

// monthDay understands "25 декабря", "двадцать пятого декабря 2027 года",
// "December 25th" and "the 25th of December".
func (s *scan) monthDay(i int) (time.Time, int) {
	number := func(i int) (int, int) {
		if value, n := s.ordinal(i); n > 0 {
			return value, n
		}
		return s.cardinal(i)
	}
	var value, n int
	m, first := months[s.at(i)]
	if first {
		n = 1
		if s.is(i+1, "the") {
			n++
		}
		found, k := number(i + n)
		if k == 0 {
			return time.Time{}, 0
		}
		value, n = found, n+k
	} else {
		if value, n = number(i); n == 0 {
			return time.Time{}, 0
		}
		if s.is(i+n, "of") {
			n++
		}
		var ok bool
		if m, ok = months[s.at(i+n)]; !ok {
			return time.Time{}, 0
		}
		n++
	}
	named := 0
	if word := s.at(i + n); len(word) == 4 {
		if y, err := strconv.Atoi(word); err == nil && y >= s.now.Year() && y < s.now.Year()+100 {
			named = y
			n++
			if s.is(i+n, "года") {
				n++
			}
		}
	}
	date, ok := s.date(value, m, named)
	if !ok {
		return time.Time{}, 0
	}
	return date, n
}

// date checks the calendar. Without a year it is the next such day.
func (s *scan) date(number int, m time.Month, named int) (time.Time, bool) {
	today := Midnight(s.now)
	exists := func(y int) (time.Time, bool) {
		date := time.Date(y, m, number, 0, 0, 0, 0, today.Location())
		return date, date.Day() == number && date.Month() == m
	}
	if named != 0 {
		return exists(named)
	}
	for y := today.Year(); y <= today.Year()+8; y++ { // 29 February may be that far
		if date, ok := exists(y); ok && !date.Before(today) {
			return date, true
		}
	}
	return time.Time{}, false
}

// nextNumber is the next day with this number, in this month or a later one.
func (s *scan) nextNumber(number, n int) (time.Time, int) {
	today := Midnight(s.now)
	for ahead := range 3 {
		date := time.Date(today.Year(), today.Month()+time.Month(ahead), number, 0, 0, 0, 0, today.Location())
		if date.Day() == number && !date.Before(today) {
			return date, n
		}
	}
	return today, 0
}

// part understands a part of the day that stands alone.
func (s *scan) part(i int) (*span, int) {
	if notDue[s.at(i-1)] {
		return nil, 0
	}
	switch {
	case s.is(i, "с", "утра"), s.is(i, "на", "утро"), s.is(i, "this", "morning"):
		return morning, 2
	case s.is(i, "на", "вечер"), s.is(i, "this", "evening"):
		return evening, 2
	case s.is(i, "this", "afternoon"):
		return afternoon, 2
	case s.is(i, "at", "night"):
		return night, 2
	case s.is(i, "in", "the") && spans[s.at(i+2)] != nil:
		return spans[s.at(i+2)], 3
	}
	switch word := s.at(i); word {
	case "утром", "днем", "вечером", "ночью", "tonight":
		return spans[word], 1
	}
	return nil, 0
}

// clock understands an hour: "в девять утра", "полдевятого", "at 9:30 pm".
func (s *scan) clock(i int) (c hourMinute, n int) {
	if notDue[s.at(i-1)] {
		return c, 0
	}
	lead := 0
	for lead < 2 && (before[s.at(i+lead)] || s.is(i+lead, "ровно")) {
		lead++
	}
	c, n = s.namedHour(i+lead, lead > 0)
	if n == 0 {
		return c, 0
	}
	// "стол на пять человек" counts people, "на девять" alone is an hour.
	if s.at(i) == "на" && i > 0 && !c.exact && c.part == nil && s.at(i-1) != used {
		if next := s.at(i + lead + n); next != "" && next != used && s.plainHour(i+lead, n) {
			return c, 0
		}
	}
	return c, lead + n
}

// plainHour reports that the n words at i are only a number.
func (s *scan) plainHour(i, n int) bool {
	_, m := s.cardinal(i)
	return m == n
}

func (s *scan) namedHour(i int, led bool) (c hourMinute, n int) {
	switch word := s.at(i); {
	case word == "полдень" || word == "noon" || led && word == "обед":
		hour := 12
		if word == "обед" {
			hour = 13
		}
		return hourMinute{hour: hour, exact: true}, 1
	case word == "полночь" || word == "midnight":
		return hourMinute{hour: 24, exact: true}, 1
	}
	c, n = s.fraction(i)
	if n == 0 {
		c, n = s.figures(i)
	}
	if n == 0 {
		if c, n = s.spoken(i, led); n == 0 {
			return c, 0
		}
	} else if p := ofDay[s.at(i+n)]; p != nil {
		c.part = p
		n++
	}
	if c.part != nil && c.hour > 12 {
		c.part = nil // "21:00 вечера" is clear without it
	}
	return c, n
}

// fraction understands an hour told by its minutes: "полдевятого", "без десяти
// девять", "четверть девятого", "half past eight", "ten to nine".
func (s *scan) fraction(i int) (hourMinute, int) {
	// minute may be negative: minutes before the hour.
	tell := func(hour, minute, n int) (hourMinute, int) {
		if n == 0 || hour < 1 || hour > 12 || minute < -59 || minute > 59 {
			return hourMinute{}, 0
		}
		if minute < 0 {
			hour, minute = hour-1, minute+60
		}
		if hour == 0 {
			hour = 12
		}
		return hourMinute{hour: hour, minute: minute}, n
	}
	word := s.at(i)
	if rest, ok := strings.CutPrefix(word, "пол"); ok && ordinals[rest] > 0 {
		return tell(ordinals[rest], -30, 1)
	}
	switch word {
	case "пол", "половина", "половине", "половину":
		hour, n := s.ordinal(i + 1)
		if n > 0 {
			return tell(hour, -30, n+1)
		}
	case "четверть":
		hour, n := s.ordinal(i + 1)
		if n > 0 {
			return tell(hour, -45, n+1)
		}
	case "без":
		minutes, n := 15, 1
		if !s.is(i+1, "четверти") {
			if minutes, n = s.cardinal(i + 1); n == 0 {
				return hourMinute{}, 0
			}
			if units[s.at(i+1+n)] == minute {
				n++
			}
		}
		hour, m := s.cardinal(i + 1 + n)
		if m == 0 && s.is(i+1+n, "час") {
			hour, m = 1, 1
		}
		if m > 0 {
			return tell(hour, -minutes, 1+n+m)
		}
	case "half":
		if s.is(i+1, "past") {
			hour, n := s.cardinal(i + 2)
			if n > 0 {
				return tell(hour, 30, n+2)
			}
		}
	}
	minutes, n := s.cardinal(i)
	if s.is(i, "a", "quarter") {
		minutes, n = 15, 2
	} else if s.is(i, "quarter") {
		minutes, n = 15, 1
	}
	if n == 0 {
		return hourMinute{}, 0
	}
	if units[s.at(i+n)] == minute {
		n++
		if hour, m := s.ordinal(i + n); m > 0 { // "десять минут девятого"
			return tell(hour, minutes-60, n+m)
		}
	}
	past := s.is(i+n, "past")
	if !past && !s.is(i+n, "to") {
		return hourMinute{}, 0
	}
	hour, m := s.cardinal(i + n + 1)
	if m == 0 {
		return hourMinute{}, 0
	}
	if !past {
		minutes = -minutes
	}
	return tell(hour, minutes, n+1+m)
}

// figures understands "9:30" and "21.05".
func (s *scan) figures(i int) (hourMinute, int) {
	m := hhmm.FindStringSubmatch(s.at(i))
	if m == nil {
		return hourMinute{}, 0
	}
	hour, minute := atoi(m[1]), atoi(m[3])
	// "2.50" may be a price: a dot needs a word that says it is a time.
	if hour > 24 || hour == 24 && minute > 0 || m[2] == "." && !before[s.at(i-1)] && ofDay[s.at(i+1)] == nil {
		return hourMinute{}, 0
	}
	return hourMinute{hour: hour, minute: minute, exact: hour > 12 || m[1][0] == '0'}, 1
}

// spoken understands an hour as a number: "девять", "9 часов 15 минут", "9 30".
func (s *scan) spoken(i int, led bool) (c hourMinute, n int) {
	if s.is(i, "час") { // "в час", "час дня"
		c.hour, n = 1, 1
	} else if c.hour, n = s.cardinal(i); n == 0 || c.hour > 24 {
		return c, 0
	}
	c.exact = c.hour > 12 || c.hour == 0
	named := n
	if word := s.at(i + n); units[word] == hour && c.hour != 1 || word == "o'clock" {
		n++
	}
	if value, m := s.minutes(i + n); m > 0 {
		c.minute, n = value, n+m
		if units[s.at(i+n)] == minute {
			n++
		}
	}
	if p := ofDay[s.at(i+n)]; p != nil {
		c.part = p
		return c, n + 1
	}
	next := s.at(i + n)
	_, isMonth := months[next]
	if !led || isMonth || n == named && (notHour[next] || units[next] != 0) {
		return c, 0
	}
	return c, n
}

// minutes after an hour are two digits, or words that cannot count something
// else: "тридцать", "ноль пять", "ноль ноль".
func (s *scan) minutes(i int) (value, n int) {
	word := s.at(i)
	if word == "ноль" || word == "oh" {
		if value, n = s.cardinal(i + 1); n > 0 && value < 10 {
			return value, n + 1
		}
		return 0, 0
	}
	if digits.MatchString(word) && !digits2.MatchString(word) {
		return 0, 0
	}
	value, n = s.cardinal(i)
	if n == 0 || value > 59 || value < 10 && !digits2.MatchString(word) {
		return 0, 0
	}
	if _, isMonth := months[s.at(i+n)]; isMonth || notHour[s.at(i+n)] {
		return 0, 0
	}
	return value, n
}

func atoi(text string) int {
	value, _ := strconv.Atoi(text)
	return value
}
