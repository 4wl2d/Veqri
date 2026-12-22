package whisper

import (
	"math"
	"math/rand/v2"
	"testing"
)

// noise is even sound, loud from 0 to 1.
func noise(seconds, loud float64) []int16 {
	random := rand.New(rand.NewPCG(1, 2))
	pcm := make([]int16, int(seconds*rate))
	for i := range pcm {
		pcm[i] = int16(random.NormFloat64() * loud * 10000)
	}
	return pcm
}

// voice is a tone that comes and goes like syllables, over a quiet room.
func voice(seconds, loud float64) []int16 {
	pcm := noise(seconds, 0.003)
	for i := range pcm {
		at := float64(i) / rate
		pcm[i] += int16(loud * 10000 * math.Sin(2*math.Pi*180*at) * max(0, math.Sin(2*math.Pi*2*at)))
	}
	return pcm
}

func TestInventedText(t *testing.T) {
	quiet, street, spoken := noise(2, 0.003), noise(2, 0.06), voice(2, 0.3)
	for _, c := range []struct {
		name string
		pcm  []int16
		text string
		want string
	}{
		{"nothing", nil, " Продолжение следует...", ""},
		{"zeros", make([]int16, rate), " Продолжение следует...", ""},
		{"quiet room", quiet, " Продолжение следует... Продолжение следует...", ""},
		{"quiet room", quiet, "Субтитры сделал DimaTorzok", ""},
		{"quiet room", quiet, "Редактор субтитров А.Семкин Корректор А.Егорова", ""},
		{"quiet room", quiet, " Thank you for watching!", ""},
		{"quiet room", quiet, " Спасибо.", ""},
		{"quiet room", quiet, " Разреши один раз.", "Разреши один раз."},
		{"street", street, "ДИНАМИЧНАЯ МУЗЫКА", ""},
		{"street", street, "Продолжение следует...", ""},
		{"street", street, "Кодекс, открой проект.", ""},
		{"speech", spoken, "Кодекс, открой проект.", "Кодекс, открой проект."},
		{"knocks", spoken, "Продолжение следует... Продолжение следует...", ""},
		{"knocks", spoken, "Субтитры создавал DimaTorzok", ""},
		{"knocks", spoken, "Редактор субтитров А.Семкин Корректор А.Егорова", ""},
		{"knocks", spoken, "КОНЕЦ", ""},
		{"speech", spoken, "Конец.", "Конец."},
		{"speech", spoken, "Первая часть готова. Продолжение следует.", "Первая часть готова. Продолжение следует."},
		{"speech", spoken, "Субтитры сделал, проверь перевод", "Субтитры сделал, проверь перевод"},
		{"speech", spoken, "Continue the subtitles.", "Continue the subtitles."},
		{"speech", spoken, "Субтитры не видны на  тёмном фоне", "Субтитры не видны на тёмном фоне"},
		{"speech", spoken, "Спасибо.", "Спасибо."},
		{"quiet speech", voice(2, 0.04), "Спасибо.", "Спасибо."},
		{"speech", spoken, " [BLANK_AUDIO]", ""},
		{"rustling", spoken, " А.", ""},
		{"a number", spoken, "5", "5"},
		{"speech", spoken, "(смех)", ""},
		{"speech", spoken, " .", ""},
		{"speech", spoken, "Функция main() (в файле main.go)", "Функция main() (в файле main.go)"},
	} {
		if got := clean(c.text, "Погода, API. Кодекс, открой проект.", c.pcm); got != c.want {
			t.Errorf("%s, %q: got %q", c.name, c.text, got)
		}
	}
}
