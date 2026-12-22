package voice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech"
)

const (
	rate     = 16000 // samples a second
	longest  = 180 * rate
	shortest = rate / 4

	keepStream   = 10 * time.Minute // after its last frame
	waitFrames   = 5 * time.Second  // that are still on their way when the client closes
	understandIn = time.Minute
	partialEvery = 500 * time.Millisecond
	// Partial text of a long recording is decoded in pieces of this size, so the
	// last words appear as quickly as the first ones.
	pieceFrom, pieceTo = 15 * rate, 25 * rate
)

type streamKey struct {
	device string
	number uint16
}

// stream is one recording. It outlives the connection it came through. The
// service's mutex guards it.
type stream struct {
	purpose string
	where   proto.VoiceContext
	prompt  string
	expire  *time.Timer

	frames  map[uint32]frame // a listen stream keeps only its first one
	next    uint32           // everything before it has arrived
	samples int
	grown   chan struct{} // closed when a frame arrives; nil when nobody waits

	partial   partial
	outcome   *outcome
	cancelled bool
}

type frame struct {
	speaker byte
	pcm     []int16 // nil beyond the longest recording
}

// partial is the text shown while the wearer speaks.
type partial struct {
	stop    context.CancelFunc // set while one is decoded
	off     bool               // the recording is over
	at      time.Time          // when the last one started
	samples int                // how much sound it covered
	shown   string
	lang    string // known after some seconds of speech
	settled int    // samples whose text will not change
	text    string // the text of those
}

// outcome is what a finished recording led to. Its results are set before done
// closes.
type outcome struct {
	frames uint32
	done   chan struct{}
	result proto.VoiceResult
	err    error
}

func (s *Service) open(ctx context.Context, from core.Client, body json.RawMessage) (any, error) {
	var o proto.SpeechOpen
	if err := json.Unmarshal(body, &o); err != nil || !slices.Contains([]string{purposeCommand, purposeChat, purposeListen}, o.Purpose) {
		return nil, s.badRequest()
	}
	// Better to say now that speech does not work than after the wearer spoke.
	if err := s.o.Recognizer.Check(); err != nil {
		return nil, s.explain(err)
	}
	prompt := ""
	if o.Purpose != purposeListen {
		prompt = s.prompt(ctx)
	}
	key := streamKey{from.DeviceID, o.Stream}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.streams[key]; old != nil {
		if old.purpose == o.Purpose && old.where == o.Context {
			old.expire.Reset(keepStream) // the client came back
			return nil, nil
		}
		s.drop(key, old)
	}
	s.add(key, &stream{purpose: o.Purpose, where: o.Context, prompt: prompt})
	return nil, nil
}

func (s *Service) add(key streamKey, st *stream) {
	st.frames = map[uint32]frame{}
	st.expire = time.AfterFunc(keepStream, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.drop(key, st)
	})
	s.streams[key] = st
}

func (s *Service) drop(key streamKey, st *stream) {
	st.expire.Stop()
	st.endPartial()
	if s.streams[key] == st {
		delete(s.streams, key)
	}
}

func (st *stream) endPartial() {
	st.partial.off = true
	if st.partial.stop != nil {
		st.partial.stop()
	}
}

// audio receives every frame of a device in the order it was sent.
func (s *Service) audio(from core.Client, f proto.AudioFrame) {
	key := streamKey{from.DeviceID, f.Stream}
	pcm := make([]int16, len(f.PCM)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(f.PCM[2*i:]))
	}
	s.mu.Lock()
	st := s.streams[key]
	if st == nil {
		s.mu.Unlock()
		return
	}
	st.expire.Reset(keepStream)
	if old, known := st.frames[f.Seq]; known && old.pcm != nil && !slices.Equal(old.pcm, pcm) {
		// Not a repeat but another recording: the app was started again and counts
		// its streams from the beginning.
		st = s.renew(key, st, f.Seq)
	}
	if st.purpose == purposeListen {
		fresh := f.Seq >= st.next
		if fresh {
			if len(st.frames) == 0 {
				st.frames[f.Seq] = frame{pcm: pcm}
			}
			st.next = f.Seq + 1
		}
		s.mu.Unlock()
		if fresh {
			s.o.Conversation.Audio(f)
		}
		return
	}
	defer s.mu.Unlock()
	if _, known := st.frames[f.Seq]; known {
		return
	}
	st.put(f.Seq, frame{f.Speaker, pcm})
	if st.grown != nil {
		close(st.grown)
		st.grown = nil
	}
	s.startPartial(key, st)
}

func (st *stream) put(seq uint32, f frame) {
	if st.samples+len(f.pcm) > longest {
		f.pcm = nil
	}
	st.samples += len(f.pcm)
	st.frames[seq] = f
	for _, ok := st.frames[st.next]; ok; _, ok = st.frames[st.next] {
		st.next++
	}
}

// renew replaces st with a recording that has the same frames before seq.
func (s *Service) renew(key streamKey, st *stream, seq uint32) *stream {
	s.drop(key, st)
	fresh := &stream{purpose: st.purpose, where: st.where, prompt: st.prompt}
	s.add(key, fresh)
	if st.purpose != purposeListen {
		for i := range min(seq, st.next) {
			fresh.put(i, st.frames[i])
		}
	}
	return fresh
}

// sound joins the first frames of the recording.
func (st *stream) sound(frames uint32) []int16 {
	pcm := make([]int16, 0, st.samples)
	for i := range frames {
		pcm = append(pcm, st.frames[i].pcm...)
	}
	return pcm
}

// stranger reports that the glasses heard somebody speak and it was never the
// wearer.
func (st *stream) stranger(frames uint32) bool {
	other := false
	for i := range frames {
		switch st.frames[i].speaker {
		case 1:
			return false
		case 2:
			other = true
		}
	}
	return other
}

// startPartial decodes what has arrived if there is enough that is new. It
// is called for every frame, so it needs no timer.
func (s *Service) startPartial(key streamKey, st *stream) {
	p := &st.partial
	// Half a second of sound is enough to go on and too little to begin with.
	if p.off || p.stop != nil || time.Since(p.at) < partialEvery || st.samples < rate || st.samples-p.samples < rate/2 {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	p.stop, p.at, p.samples = stop, time.Now(), st.samples
	pcm := st.sound(st.next)[p.settled:]
	options := speech.Options{Lang: p.lang, Prompt: st.prompt}
	if p.lang == "" {
		options.Lang = s.o.Settings.Get().Speech
	}
	settled := p.text
	go func() {
		defer stop()
		cut := 0
		if len(pcm) > pieceTo {
			cut = quietest(pcm, pieceFrom, pieceTo)
			pcm = pcm[:cut]
		}
		text, err := s.o.Recognizer.Partial(ctx, pcm, options)
		s.mu.Lock()
		p.stop = nil
		if err != nil || p.off {
			s.mu.Unlock()
			return // the finished recording reports what is wrong
		}
		if len(pcm) >= 3*rate {
			p.lang = text.Lang
		}
		line := strings.TrimSpace(settled + " " + text.Text)
		if cut > 0 {
			p.settled += cut
			p.text = line
		}
		changed := line != "" && line != p.shown
		if changed {
			p.shown = line
		}
		s.mu.Unlock()
		if changed {
			s.o.Bus.EmitTo(key.device, "speech.partial", proto.SpeechPartial{Stream: key.number, Text: line})
		}
	}()
}

// quietest returns the middle of the quietest moment between two samples: a cut
// there goes through no word.
func quietest(pcm []int16, from, to int) int {
	const step = rate / 5
	best, least := from, -1
	for at := from; at+step <= to; at += step / 2 {
		sum := 0
		for _, sample := range pcm[at : at+step] {
			sum += int(sample) * int(sample)
		}
		if least < 0 || sum < least {
			best, least = at+step/2, sum
		}
	}
	return best
}

// close answers with what the recording led to. The client may ask again with
// another request id after a lost link and gets the same answer.
func (s *Service) close(ctx context.Context, from core.Client, body json.RawMessage) (any, error) {
	var c proto.SpeechClose
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, s.badRequest()
	}
	key := streamKey{from.DeviceID, c.Stream}
	s.mu.Lock()
	st := s.streams[key]
	if st != nil && (c.Cancel || st.purpose == purposeListen) {
		st.cancelled = c.Cancel
		s.drop(key, st)
	}
	s.mu.Unlock()
	switch {
	case c.Cancel || st != nil && st.purpose == purposeListen:
		return proto.VoiceResult{}, nil
	case st == nil:
		// Unavailable is not remembered by the bus: the client may open the stream
		// again, send the sound and close it with the same request id.
		return nil, s.fail(proto.Unavailable, "Запись не сохранилась. Скажите ещё раз.", "The recording is gone. Say it again.")
	}
	if err := s.await(ctx, st, c.Frames); err != nil {
		return nil, err
	}

	s.mu.Lock()
	st.endPartial()
	o := st.outcome
	if o == nil || o.frames != c.Frames {
		o = &outcome{frames: c.Frames, done: make(chan struct{})}
		st.outcome = o
		pcm, stranger := st.sound(c.Frames), st.stranger(c.Frames)
		// The work goes on without this request: a repeat waits for the same outcome.
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), understandIn)
			defer cancel()
			o.result, o.err = s.understand(ctx, st, pcm, stranger)
			if o.err != nil {
				s.mu.Lock()
				if st.outcome == o {
					st.outcome = nil // the next repeat may have more luck
				}
				s.mu.Unlock()
			}
			close(o.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-o.done:
		return o.result, o.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// await returns when the first frames have arrived. After a lost link some of
// them may still be on their way.
func (s *Service) await(ctx context.Context, st *stream, frames uint32) error {
	limit := time.NewTimer(waitFrames)
	defer limit.Stop()
	for {
		s.mu.Lock()
		if st.next >= frames {
			s.mu.Unlock()
			return nil
		}
		if st.grown == nil {
			st.grown = make(chan struct{})
		}
		grown := st.grown
		s.mu.Unlock()
		select {
		case <-grown:
		case <-limit.C:
			return s.fail(proto.Unavailable, "Часть записи не дошла. Скажите ещё раз.", "Part of the recording is missing. Say it again.")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) understand(ctx context.Context, st *stream, pcm []int16, stranger bool) (proto.VoiceResult, error) {
	switch {
	case len(pcm) == 0:
		return proto.VoiceResult{}, s.fail(proto.BadRequest, "Микрофон ничего не записал. Скажите ещё раз.", "The microphone recorded nothing. Say it again.")
	case len(pcm) < shortest:
		return proto.VoiceResult{}, s.fail(proto.BadRequest, "Слишком коротко. Держите, пока говорите.", "Too short. Hold while you speak.")
	}
	text, err := s.o.Recognizer.Transcribe(ctx, pcm, speech.Options{Lang: s.o.Settings.Get().Speech, Prompt: st.prompt})
	s.mu.Lock()
	cancelled := st.cancelled
	s.mu.Unlock()
	if cancelled { // while the words were recognised
		return proto.VoiceResult{}, nil
	}
	if err != nil {
		return proto.VoiceResult{}, s.explain(err)
	}
	if plain(text.Text) == "" {
		return proto.VoiceResult{}, s.fail(proto.BadRequest, "Ничего не расслышал. Скажите ещё раз.", "I heard nothing. Say it again.")
	}
	return s.route(ctx, st.purpose, st.where, phrase{text: text.Text, stranger: stranger})
}
