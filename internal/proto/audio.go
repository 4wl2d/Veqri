package proto

import (
	"encoding/binary"
	"errors"
)

const (
	audioVersion = 1
	audioHeader  = 8
	// MaxAudio is the largest PCM payload of one frame: one second.
	MaxAudio = 32000
)

// DecodeAudio reads a binary frame. The PCM shares data's memory.
func DecodeAudio(data []byte) (AudioFrame, error) {
	if len(data) <= audioHeader || data[0] != audioVersion || data[1] > 2 {
		return AudioFrame{}, errors.New("not an audio frame")
	}
	pcm := data[audioHeader:]
	if len(pcm)%2 != 0 || len(pcm) > MaxAudio {
		return AudioFrame{}, errors.New("audio frame has a wrong size")
	}
	return AudioFrame{
		Speaker: data[1],
		Stream:  binary.LittleEndian.Uint16(data[2:]),
		Seq:     binary.LittleEndian.Uint32(data[4:]),
		PCM:     pcm,
	}, nil
}

// EncodeAudio writes a binary frame.
func EncodeAudio(f AudioFrame) []byte {
	data := make([]byte, audioHeader, audioHeader+len(f.PCM))
	data[0], data[1] = audioVersion, f.Speaker
	binary.LittleEndian.PutUint16(data[2:], f.Stream)
	binary.LittleEndian.PutUint32(data[4:], f.Seq)
	return append(data, f.PCM...)
}
