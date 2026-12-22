package linktest

import (
	"encoding/binary"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
)

const (
	// Rate is the number of samples a second in a recording.
	Rate = 16000
	// frameSize is a tenth of a second.
	frameSize = Rate / 10
)

// Recording is what the glasses keep until the core has answered.
type Recording struct {
	Stream  uint16
	Purpose string // "command" when empty
	Where   proto.VoiceContext
	PCM     []int16
	Speaker func(second int) byte // the wearer when nil
	// Live sends the sound as fast as it was spoken and not at once.
	Live bool

	id string // of speech.close, the same in every attempt
}

// Size is the number of frames.
func (r *Recording) Size() int { return (len(r.PCM) + frameSize - 1) / frameSize }

// Say records and returns what became of it.
func (c *Client) Say(r *Recording) (proto.VoiceResult, error) {
	c.t.Helper()
	if err := c.Open(r); err != nil {
		return proto.VoiceResult{}, err
	}
	c.Frames(r, 0, r.Size())
	return c.Close(r)
}

func (c *Client) Open(r *Recording) error {
	purpose := r.Purpose
	if purpose == "" {
		purpose = "command"
	}
	return c.Do("speech.open", proto.SpeechOpen{Stream: r.Stream, Purpose: purpose, Context: r.Where}, nil)
}

// Frames sends the frames from first up to last. A lost link is no failure: the
// glasses do not know either what has arrived.
func (c *Client) Frames(r *Recording, first, last int) {
	begun := time.Now()
	for i := first; i < last; i++ {
		pcm := r.PCM[i*frameSize : min((i+1)*frameSize, len(r.PCM))]
		speaker := byte(1)
		if r.Speaker != nil {
			speaker = r.Speaker(i * frameSize / Rate)
		}
		frame := []byte{1, speaker}
		frame = binary.LittleEndian.AppendUint16(frame, r.Stream)
		frame = binary.LittleEndian.AppendUint32(frame, uint32(i))
		for _, sample := range pcm {
			frame = binary.LittleEndian.AppendUint16(frame, uint16(sample))
		}
		if c.write(websocket.MessageBinary, frame) != nil {
			return
		}
		if r.Live {
			time.Sleep(time.Until(begun.Add(time.Duration(i+1-first) * 100 * time.Millisecond)))
		}
	}
}

// Close ends the recording and waits for the result.
func (c *Client) Close(r *Recording) (proto.VoiceResult, error) {
	if r.id == "" {
		r.id = ids.New()
	}
	var result proto.VoiceResult
	err := c.Repeat(r.id, "speech.close", proto.SpeechClose{Stream: r.Stream, Frames: uint32(r.Size())}, &result)
	return result, err
}
