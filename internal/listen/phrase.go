package listen

import (
	"math"
	"slices"

	"github.com/veqri/veqri/internal/ids"
)

const (
	rate   = 16000
	window = rate / 50 // 20 ms

	startsAbove = 12.0 // dB over the background
	goesOnAbove = 8.0
	startsAfter = 3  // loud windows
	leadIn      = 15 // windows kept from before the first loud ones
	pause       = 30 // silent windows that end a phrase
	shortPause  = 12 // the same once the phrase is long
	longPhrase  = 10 * 50
	maxPhrase   = 15 * 50
	minVoiced   = 6 // less is a click
)

// What the glasses think who speaks in a frame; 0 is unknown.
const (
	speakerSelf  = 1
	speakerOther = 2
)

const (
	whoYou     = "you"
	whoOther   = "other"
	whoUnknown = "unknown"
)

// utterance is what somebody said between two pauses.
type utterance struct {
	id     string
	pcm    []int16
	quiet  int // windows since the last voiced one
	voiced int // windows with speech, by who the glasses think speaks
	self   int
	other  int
}

// who decides whose phrase it is. The glasses recognise other people nearly
// always but the wearer only in 20-70% of the frames, so a few frames of the
// wearer are enough.
func (p *utterance) who() string {
	switch {
	case p.self+p.other == 0:
		return whoUnknown
	case p.self*100 >= p.voiced*15:
		return whoYou
	default:
		return whoOther
	}
}

func (p *utterance) windows() int { return len(p.pcm) / window }

// splitter cuts sound into phrases by its loudness.
type splitter struct {
	rest       []int16 // not yet a whole window
	before     []int16 // the last moments before a phrase
	loud       int     // windows in a row that could be a phrase
	background background
	phrase     *utterance // being spoken, or nil
}

// feed adds sound and returns the phrases that it ended.
func (s *splitter) feed(pcm []int16, speaker byte) (ended []*utterance) {
	s.rest = append(s.rest, pcm...)
	for len(s.rest) >= window {
		if p := s.window(s.rest[:window], speaker); p != nil {
			ended = append(ended, p)
		}
		s.rest = s.rest[window:]
	}
	return ended
}

func (s *splitter) window(pcm []int16, speaker byte) *utterance {
	level := loudness(pcm)
	above := level - s.background.add(level)
	if s.phrase == nil {
		s.before = append(s.before, pcm...)
		if above < startsAbove {
			s.loud = 0
			s.before = s.before[max(0, len(s.before)-leadIn*window):]
			return nil
		}
		if s.loud++; s.loud < startsAfter {
			return nil
		}
		s.phrase = &utterance{id: ids.New(), pcm: slices.Clone(s.before)}
		s.before, s.loud = nil, 0
		s.phrase.voice(speaker)
		return nil
	}
	p := s.phrase
	p.pcm = append(p.pcm, pcm...)
	if above >= goesOnAbove {
		p.quiet = 0
		p.voice(speaker)
	} else {
		p.quiet++
	}
	if n := p.windows(); p.quiet >= pause || n >= longPhrase && p.quiet >= shortPause || n >= maxPhrase {
		return s.end()
	}
	return nil
}

func (p *utterance) voice(speaker byte) {
	p.voiced++
	switch speaker {
	case speakerSelf:
		p.self++
	case speakerOther:
		p.other++
	}
}

// end closes the phrase that is being spoken and returns it, or nil when there
// is none worth recognising.
func (s *splitter) end() *utterance {
	p := s.phrase
	s.phrase = nil
	if p == nil || p.voiced < minVoiced {
		return nil
	}
	if extra := p.quiet - leadIn; extra > 0 {
		p.pcm = p.pcm[:len(p.pcm)-extra*window]
	}
	return p
}

// background follows the level of the noise: the quietest moment of the last
// four seconds. People pause between words, so speech does not raise it, and a
// louder street raises it within seconds.
type background struct {
	quietest [8]float64 // of every half second
	filled   bool
	slot, n  int
}

func (b *background) add(level float64) float64 {
	const (
		most  = 50.0 // of the first seconds, when somebody may already be speaking
		least = 20.0 // digital silence is not a background to compare with
	)
	if !b.filled {
		for i := range b.quietest {
			b.quietest[i] = most
		}
		b.filled = true
	}
	if b.n++; b.n > 25 {
		b.slot, b.n = (b.slot+1)%len(b.quietest), 1
		b.quietest[b.slot] = level
	}
	b.quietest[b.slot] = min(b.quietest[b.slot], level)
	return max(least, slices.Min(b.quietest[:]))
}

// loudness is the level around the mean in dB, so a constant offset of the
// microphone does not count.
func loudness(pcm []int16) float64 {
	var sum, squares float64
	for _, sample := range pcm {
		v := float64(sample)
		sum += v
		squares += v * v
	}
	n := float64(len(pcm))
	mean := sum / n
	return 10 * math.Log10(max(1, squares/n-mean*mean))
}
