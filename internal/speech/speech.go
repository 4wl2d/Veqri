// Package speech turns sound into text on this computer.
package speech

import "context"

type Options struct {
	Lang   string // "ru", "en" or "auto"
	Prompt string // names and terms that are likely to be spoken
}

type Text struct {
	Text string
	Lang string // "ru" or "en"
}

// Recognizer transcribes 16 kHz mono sound.
type Recognizer interface {
	// Transcribe recognises a finished recording.
	Transcribe(ctx context.Context, pcm []int16, o Options) (Text, error)
	// Partial recognises sound that is still growing. It gives way to finished
	// recordings and then fails.
	Partial(ctx context.Context, pcm []int16, o Options) (Text, error)
	// Check returns why speech cannot be recognised now, or nil. The error may
	// have a method Text(proto.Lang) string with a sentence for the owner.
	Check() error
}
