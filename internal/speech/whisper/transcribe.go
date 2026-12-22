package whisper

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/speech"
)

const (
	rate = 16000 // samples a second

	russian = "ru"
	english = "en"
	// Whisper hears English, Icelandic or Malay in short Russian phrases. Trusting
	// it made every tenth word wrong; Russian unless it is sure of English, every
	// fifteenth.
	sureEnglish = 0.8

	// The model hears 30 seconds at a time. Longer sound needs timestamps, or the
	// sentence at the border is lost.
	window = 28 * rate
)

// A minute of sound takes a second, so a server that needs longer hangs.
var patience = 15 * time.Second

// Transcribe recognises a finished recording. It goes before partial ones, and
// a server that fails is replaced and asked once more.
func (s *Server) Transcribe(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	s.mu.Lock()
	s.finals++
	if s.stopPartial != nil {
		s.stopPartial(ErrStale)
	}
	s.mu.Unlock()
	err := s.take(ctx)
	s.mu.Lock()
	s.finals--
	s.mu.Unlock()
	if err != nil {
		return speech.Text{}, err
	}
	defer s.give()
	text, err := s.recognise(ctx, pcm, o)
	if err != nil && ctx.Err() == nil && s.Check() == nil {
		text, err = s.recognise(ctx, pcm, o)
	}
	return text, err
}

// Partial recognises sound that is still growing. It gives up with ErrStale as
// soon as a finished recording wants the model.
func (s *Server) Partial(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	if err := s.take(ctx); err != nil {
		return speech.Text{}, err
	}
	defer s.give()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	s.mu.Lock()
	if s.finals > 0 {
		s.mu.Unlock()
		return speech.Text{}, ErrStale
	}
	s.stopPartial = stop
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.stopPartial = nil
		s.mu.Unlock()
	}()
	text, err := s.recognise(ctx, pcm, o)
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	return text, err
}

func (s *Server) take(ctx context.Context) error {
	select {
	case s.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) give() { <-s.turn }

func (s *Server) recognise(ctx context.Context, pcm []int16, o speech.Options) (speech.Text, error) {
	url, err := s.ready(ctx)
	if err != nil {
		return speech.Text{}, err
	}
	limited, cancel := context.WithTimeout(ctx, patience+time.Duration(len(pcm))*time.Second/(4*rate))
	defer cancel()
	text, err := s.inLanguage(limited, url, pcm, o)
	if err != nil && ctx.Err() == nil {
		s.discard(url)
	}
	return text, err
}

func (s *Server) inLanguage(ctx context.Context, url string, pcm []int16, o speech.Options) (speech.Text, error) {
	if o.Lang == russian || o.Lang == english {
		answer, err := s.infer(ctx, url, pcm, o, false)
		return speech.Text{Text: clean(answer.text(), o.Prompt, pcm), Lang: o.Lang}, err
	}
	// The language of the last recording is the best guess, and a right guess
	// saves a pass.
	s.mu.Lock()
	o.Lang = s.heard
	s.mu.Unlock()
	answer, err := s.infer(ctx, url, pcm, o, true)
	if err != nil {
		return speech.Text{}, err
	}
	lang := russian
	if answer.Languages[english] >= sureEnglish {
		lang = english
	}
	if lang != o.Lang {
		o.Lang = lang
		if answer, err = s.infer(ctx, url, pcm, o, false); err != nil {
			return speech.Text{}, err
		}
	}
	text := speech.Text{Text: clean(answer.text(), o.Prompt, pcm), Lang: lang}
	if text.Text != "" {
		s.mu.Lock()
		s.heard = lang
		s.mu.Unlock()
	}
	return text, nil
}

type answer struct {
	Segments []struct {
		Text string `json:"text"`
	} `json:"segments"`
	Languages map[string]float64 `json:"language_probabilities"`
}

func (a answer) text() string {
	var all strings.Builder
	for _, segment := range a.Segments {
		all.WriteString(segment.Text)
	}
	return all.String()
}

// infer asks the server once. Finding the language costs as much as the text.
func (s *Server) infer(ctx context.Context, server string, pcm []int16, o speech.Options, languages bool) (answer, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, field := range [][2]string{
		{"response_format", "verbose_json"},
		{"language", o.Lang},
		{"prompt", o.Prompt},
		{"no_timestamps", strconv.FormatBool(len(pcm) < window)},
		{"token_timestamps", "false"},
		{"no_language_probabilities", strconv.FormatBool(!languages)},
	} {
		if err := form.WriteField(field[0], field[1]); err != nil {
			return answer{}, err
		}
	}
	file, err := form.CreateFormFile("file", "speech.wav")
	if err != nil {
		return answer{}, err
	}
	if err := writeWAV(file, pcm); err != nil {
		return answer{}, err
	}
	if err := form.Close(); err != nil {
		return answer{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/inference", &body)
	if err != nil {
		return answer{}, err
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	response, err := s.client.Do(request)
	if err != nil {
		if failed, ok := errors.AsType[*url.Error](err); ok {
			err = failed.Err // without the secret address
		}
		return answer{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return answer{}, fmt.Errorf("the speech server answered %s", response.Status)
	}
	var a answer
	if err := json.NewDecoder(response.Body).Decode(&a); err != nil {
		return answer{}, fmt.Errorf("read the speech server's answer: %w", err)
	}
	return a, nil
}

func writeWAV(w io.Writer, pcm []int16) error {
	size := uint32(2 * len(pcm))
	header := struct {
		Riff            [4]byte
		Rest            uint32
		Wave, Fmt       [4]byte
		FmtSize         uint32
		Format, Channel uint16
		Rate, ByteRate  uint32
		Block, Bits     uint16
		Data            [4]byte
		Size            uint32
	}{
		[4]byte{'R', 'I', 'F', 'F'}, 36 + size,
		[4]byte{'W', 'A', 'V', 'E'}, [4]byte{'f', 'm', 't', ' '},
		16, 1, 1, rate, 2 * rate, 2, 16,
		[4]byte{'d', 'a', 't', 'a'}, size,
	}
	if err := binary.Write(w, binary.LittleEndian, header); err != nil {
		return err
	}
	return binary.Write(w, binary.LittleEndian, pcm)
}
