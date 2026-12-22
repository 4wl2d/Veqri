package whisper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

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

// Install puts the speech model into dir and returns its path. It continues an
// interrupted download, and does nothing when the model is already there.
func Install(ctx context.Context, dir string) (model string, err error) {
	return install(ctx, turbo, dir)
}

func install(ctx context.Context, from source, dir string) (string, error) {
	if err := securefs.Dir(dir); err != nil {
		return "", err
	}
	model := filepath.Join(dir, from.name)
	if from.check(model) == nil {
		return model, nil
	}
	part := model + ".part"
	if err := from.download(ctx, part); err != nil {
		return "", fmt.Errorf("download the speech model: %w", err)
	}
	if err := from.check(part); err != nil {
		_ = os.Remove(part)
		return "", err
	}
	return model, os.Rename(part, model)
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

// download fetches what is still missing in part. The options of curl that try
// again would begin from the same place each time.
func (from source) download(ctx context.Context, part string) (err error) {
	for range 5 {
		curl := exec.CommandContext(ctx, "curl", "--fail", "--location", "--continue-at", "-", "--progress-bar",
			"--speed-limit", "1000", "--speed-time", "30", "--output", part, from.url)
		curl.Stderr = os.Stderr
		curl.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err = curl.Run(); err == nil || ctx.Err() != nil {
			break
		}
	}
	return err
}
