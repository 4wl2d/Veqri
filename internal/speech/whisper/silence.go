package whisper

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Captions of films and single letters that Whisper hears in knocks and rustling, too.
// Nobody says one of them and nothing else.
var caption = regexp.MustCompile(`^(\pL|(продолжение следует ?)+|субтитры \pL+ dimatorzok|редактор субтитров .*корректор .*)$`)

// What Whisper says when nobody speaks: it learned from films and videos.
var invented = regexp.MustCompile(`^(субтитры|редактор субтитров|корректор |` +
	`спасибо|благодарю за|подписывайтесь|подпишитесь|до новых встреч|до свидания|всем пока|пока$|конец$|` +
	`.*музыка$|thank you|thanks for|please subscribe|subtitles|bye|you$)`)

// "[BLANK_AUDIO]", "(смех)", "*кашель*": a description of the sound, not speech.
var described = regexp.MustCompile(`^(\[[^\]]*\]|\([^)]*\)|\*[^*]*\*|[♪♫\s]+)$`)

// clean tidies up recognised text and removes what was never said.
func clean(text, prompt string, pcm []int16) string {
	text = strings.Join(strings.Fields(text), " ")
	said := words(text)
	if said == "" || described.MatchString(text) || caption.MatchString(said) || text == "КОНЕЦ" {
		return ""
	}
	// In silence Whisper may also repeat its prompt.
	repeated := strings.Contains(" "+words(prompt)+" ", " "+said+" ")
	if (repeated || invented.MatchString(said)) && silent(pcm) {
		return ""
	}
	return text
}

// words is text in lower case without punctuation.
func words(text string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

// silent reports that nobody speaks: the sound is very low, or as even as the
// noise of a street or a fan. Speech is loud and quiet in turns.
func silent(pcm []int16) bool {
	const step = rate / 20
	var loud []float64
	for part := range slices.Chunk(pcm, step) {
		sum := 0.0
		for _, sample := range part {
			sum += float64(sample) * float64(sample)
		}
		loud = append(loud, math.Sqrt(sum/float64(len(part))))
	}
	if len(loud) == 0 {
		return true
	}
	slices.Sort(loud)
	// One click must not count as speech.
	peak, floor := loud[len(loud)*19/20], loud[len(loud)/4]
	return peak < 150 || peak < 3*floor
}
