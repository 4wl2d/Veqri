package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/securefs"
)

// control is how commands reach the running core. The core writes the file at
// every start, with a new token; the language stays useful after it has ended.
type control struct {
	URL   string     `json:"url"`
	Token string     `json:"token"`
	Lang  proto.Lang `json:"lang"`
}

func controlFile(c config.Config) string { return filepath.Join(c.Home, "control.json") }

func (c control) write(path string) error {
	text, err := json.Marshal(c)
	if err != nil {
		return err
	}
	// A command may read the file at this moment.
	if err := securefs.WritePrivateFile(path+".new", text); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func readControl(c config.Config) (control, error) {
	var found control
	text, err := securefs.ReadPrivateFile(controlFile(c))
	if err != nil {
		return found, err
	}
	return found, json.Unmarshal(text, &found)
}

// language is the owner's, or the terminal's before the first start.
func language(c config.Config) proto.Lang {
	if found, err := readControl(c); err == nil && found.Lang != "" {
		return found.Lang
	}
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if value := os.Getenv(name); value != "" {
			if strings.HasPrefix(value, "ru") {
				return proto.Russian
			}
			return proto.English
		}
	}
	return proto.English
}

var errStopped = errors.New("the core does not run")

// ask sends a request to the running core.
func ask(ctx context.Context, e env, method, path string, body, answer any) error {
	stopped := proto.Fail(proto.Unavailable, e.text(
		"ядро не запущено. Запустите его: veqri install или veqri serve", "the core does not run. Start it: veqri install or veqri serve"))
	core, err := readControl(e.config)
	if err != nil {
		return errors.Join(stopped, errStopped)
	}
	var text []byte
	if body != nil {
		if text, err = json.Marshal(body); err != nil {
			return err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, core.URL+"/console/api/"+path, bytes.NewReader(text))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+core.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, refused := errors.AsType[*url.Error](err); refused {
			return errors.Join(stopped, errStopped)
		}
		return err
	}
	defer response.Body.Close()
	decoder := json.NewDecoder(response.Body)
	if response.StatusCode != http.StatusOK {
		var failure proto.Error
		if decoder.Decode(&failure) != nil || failure.Message == "" {
			return fmt.Errorf("the core answered %s", response.Status)
		}
		return &failure
	}
	if answer == nil {
		return nil
	}
	return decoder.Decode(answer)
}
