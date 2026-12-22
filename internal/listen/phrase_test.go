package listen

import (
	"math"
	"math/rand/v2"
	"testing"
)

// room makes sound: noise of a level, and a voice on top of it.
type room struct{ noise float64 }

// silence is n milliseconds of the background alone.
func (r room) silence(ms int) []int16 {
	pcm := make([]int16, ms*rate/1000)
	for i := range pcm {
		pcm[i] = int16(rand.NormFloat64() * r.noise)
	}
	return pcm
}

// voice is a tone that swells and fades like syllables, four in a second.
func (r room) voice(ms int, level float64) []int16 {
	pcm := r.silence(ms)
	for i := range pcm {
		at := float64(i) / rate
		pcm[i] += int16(level * math.Abs(math.Sin(2*math.Pi*2*at)) * math.Sin(2*math.Pi*180*at))
	}
	return pcm
}

func join(parts ...[]int16) []int16 {
	var all []int16
	for _, part := range parts {
		all = append(all, part...)
	}
	return all
}

func split(pcm []int16, hint byte) []*utterance {
	var s splitter
	var found []*utterance
	for len(pcm) > 0 {
		n := min(len(pcm), 700) // frames do not match the windows
		found = append(found, s.feed(pcm[:n], hint)...)
		pcm = pcm[n:]
	}
	if p := s.end(); p != nil {
		found = append(found, p)
	}
	return found
}

func seconds(p *utterance) float64 { return float64(len(p.pcm)) / rate }

func TestPhrasesEndWithAPause(t *testing.T) {
	for name, noise := range map[string]float64{"quiet room": 15, "office": 120, "street": 600} {
		t.Run(name, func(t *testing.T) {
			r := room{noise}
			loud := max(3000, noise*12)
			got := split(join(r.silence(5000), r.voice(2000, loud), r.silence(700), r.voice(1000, loud), r.silence(300), r.voice(1000, loud), r.silence(2000)), 0)
			if len(got) != 2 {
				t.Fatalf("%d phrases, want 2", len(got))
			}
			for i, want := range []float64{2, 2.3} {
				if d := seconds(got[i]); d < want || d > want+1 {
					t.Errorf("phrase %d lasts %.1f s, want about %.1f", i, d, want)
				}
			}
		})
	}
}

func TestNoiseIsNotSpeech(t *testing.T) {
	quiet, street := room{20}, room{700}
	click := quiet.voice(60, 9000)
	if got := split(join(quiet.silence(5000), click, quiet.silence(3000), click, quiet.silence(3000)), 0); len(got) != 0 {
		t.Errorf("clicks became %d phrases", len(got))
	}
	// A door opens to the street: after a few seconds it is the new background.
	got := split(join(quiet.silence(5000), street.silence(10000), street.voice(2000, 9000), street.silence(2000)), 0)
	if len(got) != 2 || seconds(got[0]) > 6 || seconds(got[1]) > 3 {
		for _, p := range got {
			t.Logf("%.1f s", seconds(p))
		}
		t.Errorf("%d phrases, want the change and the voice", len(got))
	}
	if got := split(make([]int16, 5*rate), 0); len(got) != 0 {
		t.Error("digital silence became speech")
	}
	offset := quiet.silence(5000)
	for i := range offset {
		offset[i] += 4000
	}
	if got := split(offset, 0); len(got) != 0 {
		t.Error("an offset of the microphone became speech")
	}
}

func TestLongSpeechIsCut(t *testing.T) {
	r := room{30}
	total := 0.0
	got := split(join(r.silence(1000), r.voice(40000, 6000), r.silence(1000)), 0)
	for _, p := range got {
		if seconds(p) > 15 {
			t.Errorf("a phrase of %.1f s", seconds(p))
		}
		total += seconds(p)
	}
	if len(got) < 3 || total < 39.5 {
		t.Errorf("%d phrases with %.1f s of 40", len(got), total)
	}
	// After ten seconds a breath is enough.
	got = split(join(r.silence(1000), r.voice(11000, 6000), r.silence(300), r.voice(2000, 6000), r.silence(1000)), 0)
	if len(got) != 2 {
		t.Errorf("%d phrases, want a cut at the breath", len(got))
	}
}

func TestWhoSpeaks(t *testing.T) {
	r := room{30}
	speak := func(hint func(i int) byte) string {
		var s splitter
		s.feed(r.silence(1000), 0)
		voice := r.voice(3000, 6000)
		for i := range 75 {
			s.feed(voice[i*640:(i+1)*640], hint(i))
		}
		return s.end().who()
	}
	for _, test := range []struct {
		name string
		hint func(i int) byte
		want string
	}{
		{"no hints", func(int) byte { return 0 }, whoUnknown},
		{"another person", func(int) byte { return speakerOther }, whoOther},
		{"another person with one wrong frame", func(i int) byte {
			if i == 20 {
				return speakerSelf
			}
			return speakerOther
		}, whoOther},
		{"the wearer, recognised in a fifth of the frames", func(i int) byte {
			if i%5 == 0 {
				return speakerSelf
			}
			return speakerOther
		}, whoYou},
		{"the wearer, otherwise without hints", func(i int) byte {
			if i%4 == 0 {
				return speakerSelf
			}
			return 0
		}, whoYou},
		{"another person, rarely recognised", func(i int) byte {
			if i%10 == 0 {
				return speakerOther
			}
			return 0
		}, whoOther},
	} {
		if got := speak(test.hint); got != test.want {
			t.Errorf("%s: %s, want %s", test.name, got, test.want)
		}
	}
}
