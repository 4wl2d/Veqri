package whisper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/veqri/veqri/internal/securefs"
)

// source is one exact file. The size and the checksum come from the
// repository's LFS metadata at that revision.
type source struct {
	url, name, sha256 string
	size              int64
}

var turbo = source{
	url:    "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-turbo-q5_0.bin",
	name:   "ggml-large-v3-turbo-q5_0.bin",
	sha256: "394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2",
	size:   574041195,
}

const (
	stallLimit = 30 * time.Second
	attempts   = 5
)

// Install puts the speech model into dir and returns its path. It continues an
// interrupted download, and does nothing when the model is already there.
// progress may be nil.
func Install(ctx context.Context, dir string, progress func(done, total int64)) (model string, err error) {
	return install(ctx, turbo, dir, progress)
}

func install(ctx context.Context, from source, dir string, progress func(done, total int64)) (string, error) {
	if progress == nil {
		progress = func(int64, int64) {}
	}
	if err := securefs.EnsurePrivateDirDurable(dir); err != nil {
		return "", err
	}
	model := filepath.Join(dir, from.name)
	if from.check(model) == nil {
		return model, securefs.EnsurePrivateFile(model)
	}
	part := model + ".part"
	if err := securefs.CreateOrSecurePrivateFile(part); err != nil {
		return "", err
	}
	file, err := os.OpenFile(part, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", errors.New("the speech model is already being downloaded")
	}
	if err := from.download(ctx, file, progress); err != nil {
		return "", fmt.Errorf("download the speech model: %w", err)
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := from.check(part); err != nil {
		_ = os.Remove(part)
		return "", err
	}
	if err := os.Rename(part, model); err != nil {
		return "", err
	}
	return model, securefs.SyncDir(dir)
}

func (from source) check(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || info.Size() != from.size {
		return errors.New("the speech model has a wrong size")
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != from.sha256 {
		return errors.New("the speech model is damaged: its checksum is wrong")
	}
	return nil
}

// download fills file up to the full size. It gives up after several failures
// in a row that brought nothing new.
func (from source) download(ctx context.Context, file *os.File, progress func(done, total int64)) error {
	for failures := 0; ; {
		before, err := file.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		if before > from.size {
			if err := file.Truncate(0); err != nil {
				return err
			}
			continue
		}
		if before == from.size {
			progress(from.size, from.size)
			return nil
		}
		err = from.fetch(ctx, file, before, progress)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if now, _ := file.Seek(0, io.SeekEnd); now > before {
			failures = 0
		}
		if failures++; failures == attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(failures) * retryPause):
		}
	}
}

var retryPause = time.Second

// fetch appends what the server sends from offset on.
func (from source) fetch(ctx context.Context, file *os.File, offset int64, progress func(done, total int64)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(stallLimit, func() { cancel(errors.New("the server stopped sending")) })
	defer stall.Stop()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, from.url, nil)
	if err != nil {
		return err
	}
	if offset > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return reason(ctx, err)
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusPartialContent &&
		strings.HasPrefix(response.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)):
	case response.StatusCode == http.StatusOK:
		// The server does not continue: everything comes again.
		if err := file.Truncate(0); err != nil {
			return err
		}
		if offset, err = file.Seek(0, io.SeekStart); err != nil {
			return err
		}
	default:
		return fmt.Errorf("the server answered %s", response.Status)
	}

	body := io.LimitReader(response.Body, from.size-offset) // check finds a wrong file
	buffer := make([]byte, 1<<20)
	shown := offset
	progress(offset, from.size)
	for {
		n, err := body.Read(buffer)
		stall.Reset(stallLimit)
		if _, err := file.Write(buffer[:n]); err != nil {
			return err
		}
		offset += int64(n)
		if offset-shown >= from.size/200 {
			shown = offset
			progress(offset, from.size)
		}
		if err == io.EOF {
			if offset < from.size {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if err != nil {
			return reason(ctx, err)
		}
	}
}

// reason prefers why the request was cancelled to the fact that it was.
func reason(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}
