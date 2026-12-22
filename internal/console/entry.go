package console

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

const (
	cookieName  = "veqri_console"
	sessionLife = 90 * 24 * time.Hour
	codeLife    = 2 * time.Minute
	sessionsKey = "console.sessions"
)

// entry lets a browser in. "veqri console" opens the page with a code that works
// once; the page exchanges it for a cookie. Sign-ins survive a restart of the
// core, so an open tab goes on working.
type entry struct {
	store *store.Store

	mu    sync.Mutex // guards the code and changes of the stored sessions
	code  string
	until time.Time
}

func (e *entry) newCode() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Round drops the monotonic reading: the code gets old while the computer sleeps, too.
	e.code, e.until = rand.Text(), time.Now().Round(0).Add(codeLife)
	return e.code
}

// exchange returns the secret of a new session, or "" for a wrong code.
func (e *entry) exchange(r *http.Request, code string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.code == "" || time.Now().After(e.until) || !same(code, e.code) {
		return "", nil
	}
	sessions := map[string]time.Time{}
	if _, err := e.store.Get(r.Context(), sessionsKey, &sessions); err != nil {
		return "", err
	}
	for key, until := range sessions {
		if time.Now().After(until) {
			delete(sessions, key)
		}
	}
	secret := rand.Text() + rand.Text()
	sessions[digest(secret)] = time.Now().Add(sessionLife)
	if err := e.store.Put(r.Context(), sessionsKey, sessions); err != nil {
		return "", err
	}
	e.code = ""
	return secret, nil
}

// allows accepts the control token and the cookie of a session.
func (e *entry) allows(r *http.Request, token string) (bool, error) {
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return same(bearer, token), nil
	}
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return false, nil
	}
	var sessions map[string]time.Time
	if _, err := e.store.Get(r.Context(), sessionsKey, &sessions); err != nil {
		return false, err
	}
	return time.Now().Before(sessions[digest(cookie.Value)]), nil
}

func (c *console) signIn(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := read(r, &body); err != nil {
		c.fail(w, r, err)
		return
	}
	secret, err := c.entry.exchange(r, body.Code)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	if secret == "" {
		c.fail(w, r, proto.Fail(proto.Expired, c.text(
			"Ссылка уже не действует. Выполните veqri console ещё раз.", "This link no longer works. Run veqri console again.")))
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: secret, Path: "/", MaxAge: int(sessionLife.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	reply(w, http.StatusOK, struct{}{})
}

func same(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(digest(a)), []byte(digest(b))) == 1
}

func digest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
