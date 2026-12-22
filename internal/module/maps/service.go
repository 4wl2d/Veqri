package maps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

var (
	errNoPosition = errors.New("the position is not known")
	errNoRoute    = errors.New("there is no route")
	errBusy       = errors.New("the service asks to wait")
)

// service is a public server that people share: it gets one request at a time, a
// second apart, and no question twice within a few minutes.
type service struct {
	client *http.Client
	turn   chan struct{} // held by the caller whose request runs
	last   time.Time
	known  map[string]reply
}

type reply struct {
	body  []byte
	until time.Time
}

const (
	pause    = time.Second
	keep     = 10 * time.Minute
	maxKnown = 20
	maxReply = 8 << 20
)

func newService(client *http.Client) *service {
	return &service{client: client, turn: make(chan struct{}, 1), known: map[string]reply{}}
}

func (s *service) get(ctx context.Context, address string) ([]byte, error) {
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if known, ok := s.known[address]; ok && time.Now().Before(known.until) {
		return known.body, nil
	}
	select {
	case <-time.After(pause - time.Since(s.last)):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { s.last = time.Now() }()
	body, err := s.fetch(ctx, address)
	if err == nil {
		s.remember(address, body)
	}
	return body, err
}

func (s *service) fetch(ctx context.Context, address string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "VEQRI/0.2")
	response, err := s.client.Do(request)
	if err != nil {
		// The error of the client quotes the address, and with it the place.
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err
		}
		return nil, fmt.Errorf("%s: %w", request.URL.Host, err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK, http.StatusBadRequest: // the router explains a missing route with 400
	case http.StatusTooManyRequests:
		return nil, errBusy
	default:
		return nil, fmt.Errorf("%s answered %s", request.URL.Host, response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReply+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", request.URL.Host, err)
	}
	if len(body) > maxReply {
		return nil, fmt.Errorf("%s: the answer is too large", request.URL.Host)
	}
	return body, nil
}

func (s *service) remember(address string, body []byte) {
	now := time.Now()
	oldest := address
	for known, r := range s.known {
		if now.After(r.until) {
			delete(s.known, known)
		} else if oldest == address || r.until.Before(s.known[oldest].until) {
			oldest = known
		}
	}
	if len(s.known) >= maxKnown {
		delete(s.known, oldest)
	}
	s.known[address] = reply{body: body, until: now.Add(keep)}
}
