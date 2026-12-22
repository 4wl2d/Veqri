// Package pairing lets the owner's devices in: a short code is exchanged for a
// token, and the token opens the link. The database holds only hashes of both.
package pairing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

var (
	ErrUnknown = errors.New("unknown token")
	ErrRevoked = errors.New("the device was revoked")
	ErrRequest = errors.New("a code, a name and a role are needed")
	ErrCode    = errors.New("wrong or expired code")
	ErrLocked  = errors.New("too many wrong codes")
	ErrDevice  = errors.New("no such device")
)

const (
	codeDigits = 8
	codeLife   = 10 * time.Minute
	wrongCodes = 5 // in a minute from one address
	longName   = 64
	consoleID  = "console"
)

type Device struct {
	ID        string
	Name      string
	Role      proto.Role
	CreatedAt time.Time
	SeenAt    *time.Time
}

type Registry struct {
	store *store.Store

	// mu makes guesses take turns, so that parallel ones cannot outrun the lock.
	mu    sync.Mutex
	wrong []guess // of the last minute

	console string // the token of this run
}

type guess struct {
	address string
	at      time.Time
}

func New(s *store.Store) *Registry {
	return &Registry{store: s, console: newToken()}
}

// NewCode returns a code for one device. Earlier codes stop working.
func (r *Registry) NewCode(ctx context.Context) (code string, expires time.Time, err error) {
	n, err := rand.Int(rand.Reader, big.NewInt(100_000_000))
	if err != nil {
		return "", time.Time{}, err
	}
	code = fmt.Sprintf("%0*d", codeDigits, n)
	expires = time.Now().Add(codeLife)
	err = r.store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM pair_codes"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO pair_codes(code_hash, expires_at) VALUES (?, ?)", hash(code), store.Millis(expires))
		return err
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("store the pairing code: %w", err)
	}
	return code, expires, nil
}

// Pair exchanges a code for the token of a new device at the address. Its errors
// are ErrRequest, ErrCode, ErrLocked or a failure of the database.
func (r *Registry) Pair(ctx context.Context, address string, p proto.Pair) (proto.Paired, error) {
	// The code is typed in groups.
	code := strings.NewReplacer(" ", "", "-", "").Replace(p.Code)
	name := strings.TrimSpace(p.Name)
	if !isCode(code) || !isName(name) || (p.Role != proto.RoleGlasses && p.Role != proto.RolePhone) {
		return proto.Paired{}, ErrRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locked(address) {
		return proto.Paired{}, ErrLocked
	}
	paired := proto.Paired{DeviceID: ids.New(), Token: newToken()}
	err := r.store.Tx(ctx, func(tx *sql.Tx) error {
		now := store.Millis(time.Now())
		var stored string
		err := tx.QueryRowContext(ctx, "SELECT code_hash FROM pair_codes WHERE used_at IS NULL AND expires_at > ?", now).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCode
		}
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(stored), []byte(hash(code))) != 1 {
			return ErrCode
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pair_codes SET used_at = ?", now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO devices(id, name, role, token_hash, created_at) VALUES (?, ?, ?, ?, ?)",
			paired.DeviceID, name, p.Role, hash(paired.Token), now)
		return err
	})
	if errors.Is(err, ErrCode) {
		r.wrong = append(r.wrong, guess{address, time.Now()})
		return proto.Paired{}, ErrCode
	}
	if err != nil {
		return proto.Paired{}, fmt.Errorf("pair a device: %w", err)
	}
	return paired, nil
}

// locked reports whether the address has used up its guesses. The others go on:
// any web page can guess, and it must not keep the owner's devices out.
func (r *Registry) locked(address string) bool {
	r.wrong = slices.DeleteFunc(r.wrong, func(g guess) bool { return time.Since(g.at) >= time.Minute })
	guesses := 0
	for _, g := range r.wrong {
		if g.address == address {
			guesses++
		}
	}
	return guesses >= wrongCodes
}

// Authenticate finds the device of a token. Its errors are ErrUnknown,
// ErrRevoked or a failure of the database.
func (r *Registry) Authenticate(ctx context.Context, token string) (Device, error) {
	// Looking a hash up is not constant in time, but the time tells nothing
	// about a random token of 256 bits.
	var revoked sql.NullInt64
	device, err := scan(r.store.DB().QueryRowContext(ctx,
		"SELECT id, name, role, created_at, seen_at, revoked_at FROM devices WHERE token_hash = ?", hash(token)), &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Device{}, ErrUnknown
	case err != nil:
		return Device{}, fmt.Errorf("look up a device: %w", err)
	case revoked.Valid:
		return Device{}, ErrRevoked
	}
	return device, r.Seen(ctx, device.ID)
}

// ConsoleToken lets the local console open the link without pairing. Whoever
// gets it must have proved to be the owner on this computer. It lasts until the
// core restarts.
func (r *Registry) ConsoleToken(ctx context.Context) (string, error) {
	_, err := r.store.DB().ExecContext(ctx, `INSERT INTO devices(id, name, role, token_hash, created_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET token_hash = excluded.token_hash`,
		consoleID, "Console", proto.RoleConsole, hash(r.console), store.Millis(time.Now()))
	if err != nil {
		return "", fmt.Errorf("store the console token: %w", err)
	}
	return r.console, nil
}

// Seen notes that the device is in use. It writes at most once a minute.
func (r *Registry) Seen(ctx context.Context, id string) error {
	now := time.Now()
	_, err := r.store.DB().ExecContext(ctx, "UPDATE devices SET seen_at = ? WHERE id = ? AND (seen_at IS NULL OR seen_at <= ?)",
		store.Millis(now), id, store.Millis(now.Add(-time.Minute)))
	return err
}

// Devices lists the paired devices, newest first. The console is not one.
func (r *Registry) Devices(ctx context.Context) ([]Device, error) {
	rows, err := r.store.DB().QueryContext(ctx,
		"SELECT id, name, role, created_at, seen_at, revoked_at FROM devices WHERE revoked_at IS NULL AND role <> 'console' ORDER BY created_at DESC, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []Device{}
	for rows.Next() {
		var revoked sql.NullInt64
		device, err := scan(rows, &revoked)
		if err != nil {
			return nil, err
		}
		devices = append(devices, device)
	}
	return devices, rows.Err()
}

// Revoke makes the device's token useless. An open link of the device has to be
// closed with hub.Disconnect.
func (r *Registry) Revoke(ctx context.Context, id string) error {
	result, err := r.store.DB().ExecContext(ctx, "UPDATE devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL AND role <> 'console'",
		store.Millis(time.Now()), id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return ErrDevice
}

func scan(row interface{ Scan(...any) error }, revoked *sql.NullInt64) (Device, error) {
	var d Device
	var created int64
	var seen sql.NullInt64
	err := row.Scan(&d.ID, &d.Name, &d.Role, &created, &seen, revoked)
	d.CreatedAt, d.SeenAt = store.Time(created), store.NullTime(seen)
	return d, err
}

func newToken() string {
	var value [32]byte
	_, _ = rand.Read(value[:]) // never fails
	return base64.RawURLEncoding.EncodeToString(value[:])
}

func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func isCode(code string) bool {
	return len(code) == codeDigits && strings.Trim(code, "0123456789") == ""
}

func isName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= longName && !strings.ContainsFunc(name, unicode.IsControl)
}
