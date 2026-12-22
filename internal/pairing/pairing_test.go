package pairing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

func open(t *testing.T) (*Registry, *store.Store) {
	t.Helper()
	s, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return New(s), s
}

func newCode(t *testing.T, r *Registry) string {
	t.Helper()
	code, _, err := r.NewCode(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 8 {
		t.Fatalf("code %q", code)
	}
	return code
}

const phone = "192.0.2.7" // where the devices of these tests are

func request(code string) proto.Pair {
	return proto.Pair{Code: code, Name: "Очки", Role: proto.RoleGlasses}
}

// wrong returns a code that differs from code.
func wrong(code string) string {
	if strings.HasPrefix(code, "0") {
		return "1" + code[1:]
	}
	return "0" + code[1:]
}

func TestPairedDeviceCanSignInUntilRevoked(t *testing.T) {
	ctx := t.Context()
	r, s := open(t)
	code := newCode(t, r)
	paired, err := r.Pair(ctx, phone, request(code[:4]+" "+code[4:]))
	if err != nil {
		t.Fatal(err)
	}
	device, err := r.Authenticate(ctx, paired.Token)
	if err != nil || device.ID != paired.DeviceID || device.Name != "Очки" || device.Role != proto.RoleGlasses {
		t.Fatalf("device %+v, err %v", device, err)
	}
	for _, token := range []string{"", paired.Token[1:], paired.DeviceID} {
		if _, err := r.Authenticate(ctx, token); !errors.Is(err, ErrUnknown) {
			t.Errorf("token %q: %v", token, err)
		}
	}

	var plain int
	if err := s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM devices, pair_codes WHERE token_hash = ? OR code_hash = ?",
		paired.Token, code).Scan(&plain); err != nil || plain != 0 {
		t.Fatalf("a secret is stored as it is: %d, %v", plain, err)
	}

	if err := r.Revoke(ctx, device.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Authenticate(ctx, paired.Token); !errors.Is(err, ErrRevoked) {
		t.Errorf("revoked token: %v", err)
	}
	if err := r.Revoke(ctx, device.ID); !errors.Is(err, ErrDevice) {
		t.Errorf("second revoke: %v", err)
	}
	if devices, err := r.Devices(ctx); err != nil || len(devices) != 0 {
		t.Errorf("devices %v, err %v", devices, err)
	}
}

func TestCodeWorksOnceAndForTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		r, _ := open(t)
		if _, err := r.Pair(ctx, phone, request("12345678")); !errors.Is(err, ErrCode) {
			t.Errorf("no code was made: %v", err)
		}

		used := newCode(t, r)
		if _, err := r.Pair(ctx, phone, request(used)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Pair(ctx, phone, request(used)); !errors.Is(err, ErrCode) {
			t.Errorf("used code: %v", err)
		}

		replaced, code := newCode(t, r), newCode(t, r)
		if _, err := r.Pair(ctx, phone, request(replaced)); replaced != code && !errors.Is(err, ErrCode) {
			t.Errorf("replaced code: %v", err)
		}
		time.Sleep(10*time.Minute - time.Second)
		if _, err := r.Pair(ctx, phone, request(code)); err != nil {
			t.Errorf("code just before its end: %v", err)
		}

		late := newCode(t, r)
		time.Sleep(10 * time.Minute)
		if _, err := r.Pair(ctx, phone, request(late)); !errors.Is(err, ErrCode) {
			t.Errorf("expired code: %v", err)
		}
	})
}

func TestFiveWrongCodesLockTheirAddressForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		r, _ := open(t)
		code := newCode(t, r)

		// Four a minute never lock.
		for range 3 {
			for range 4 {
				if _, err := r.Pair(ctx, phone, request(wrong(code))); !errors.Is(err, ErrCode) {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Minute)
		}

		results := make(chan error, 20)
		var all sync.WaitGroup
		for range cap(results) {
			all.Go(func() {
				_, err := r.Pair(ctx, phone, request(wrong(code)))
				results <- err
			})
		}
		all.Wait()
		close(results)
		checked := 0
		for err := range results {
			if errors.Is(err, ErrCode) {
				checked++
			} else if !errors.Is(err, ErrLocked) {
				t.Error(err)
			}
		}
		if checked != 5 {
			t.Errorf("%d parallel guesses were checked, want 5", checked)
		}

		time.Sleep(time.Minute - time.Second)
		if _, err := r.Pair(ctx, phone, request(code)); !errors.Is(err, ErrLocked) {
			t.Errorf("right code while locked: %v", err)
		}
		time.Sleep(time.Second)
		if _, err := r.Pair(ctx, phone, request(code)); err != nil {
			t.Errorf("right code after the lock: %v", err)
		}

		// Nobody else has to wait.
		code = newCode(t, r)
		for range 6 {
			_, _ = r.Pair(ctx, "127.0.0.1", request(wrong(code)))
		}
		if _, err := r.Pair(ctx, phone, request(code)); err != nil {
			t.Errorf("right code while a web page guesses: %v", err)
		}
	})
}

func TestBadPairRequestsAreNotGuesses(t *testing.T) {
	r, _ := open(t)
	code := newCode(t, r)
	for _, p := range []proto.Pair{
		{Code: code[1:], Name: "Очки", Role: proto.RoleGlasses},
		{Code: code + "1", Name: "Очки", Role: proto.RoleGlasses},
		{Code: "1234567x", Name: "Очки", Role: proto.RoleGlasses},
		{Code: code, Name: "  ", Role: proto.RoleGlasses},
		{Code: code, Name: strings.Repeat("я", 65), Role: proto.RoleGlasses},
		{Code: code, Name: "a\nb", Role: proto.RoleGlasses},
		{Code: code, Name: "Очки", Role: proto.RoleConsole},
		{Code: code, Name: "Очки"},
	} {
		if _, err := r.Pair(t.Context(), phone, p); !errors.Is(err, ErrRequest) {
			t.Errorf("%+v: %v", p, err)
		}
	}
	if _, err := r.Pair(t.Context(), phone, request(code)); err != nil {
		t.Error(err)
	}
}

func TestConsoleNeedsNoPairing(t *testing.T) {
	r, s := open(t)
	token, err := r.ConsoleToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if again, err := r.ConsoleToken(t.Context()); err != nil || again != token {
		t.Errorf("a second window would lose its token: %v", err)
	}
	device, err := r.Authenticate(t.Context(), token)
	if err != nil || device.Role != proto.RoleConsole {
		t.Fatalf("device %+v, err %v", device, err)
	}
	if devices, err := r.Devices(t.Context()); err != nil || len(devices) != 0 {
		t.Errorf("devices %v, err %v", devices, err)
	}
	if err := r.Revoke(t.Context(), device.ID); !errors.Is(err, ErrDevice) {
		t.Errorf("revoke: %v", err)
	}

	restarted := New(s)
	fresh, err := restarted.ConsoleToken(t.Context())
	if err != nil || fresh == token {
		t.Fatalf("the token outlived the run: %v", err)
	}
	if _, err := restarted.Authenticate(t.Context(), token); !errors.Is(err, ErrUnknown) {
		t.Errorf("token of the previous run: %v", err)
	}
	if again, err := restarted.Authenticate(t.Context(), fresh); err != nil || again.ID != device.ID {
		t.Errorf("device %+v, err %v", again, err)
	}
}

func TestSeenIsWrittenOnceAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		r, _ := open(t)
		paired, err := r.Pair(ctx, phone, request(newCode(t, r)))
		if err != nil {
			t.Fatal(err)
		}
		seen := func() string {
			devices, err := r.Devices(ctx)
			if err != nil || len(devices) != 1 {
				t.Fatalf("devices %v, err %v", devices, err)
			}
			return fmt.Sprint(devices[0].SeenAt)
		}
		if seen() != "<nil>" {
			t.Errorf("seen before the first sign-in: %s", seen())
		}
		signIn := func() string {
			if _, err := r.Authenticate(ctx, paired.Token); err != nil {
				t.Fatal(err)
			}
			return seen()
		}
		first := signIn()
		time.Sleep(59 * time.Second)
		if again := signIn(); again != first {
			t.Errorf("written again after 59 s: %s, %s", first, again)
		}
		time.Sleep(time.Second)
		if later := signIn(); later == first {
			t.Error("not written after a minute")
		}
	})
}

func TestFailedDatabaseIsNotAWrongCode(t *testing.T) {
	r, _ := open(t)
	code := newCode(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 6 {
		if _, err := r.Pair(ctx, phone, request(code)); err == nil || errors.Is(err, ErrCode) || errors.Is(err, ErrLocked) {
			t.Fatal(err)
		}
	}
	if _, err := r.Pair(t.Context(), phone, request(code)); err != nil {
		t.Error(err)
	}
	if _, err := r.Authenticate(ctx, "token"); err == nil || errors.Is(err, ErrUnknown) {
		t.Errorf("a failed lookup looks like an unknown token: %v", err)
	}
}
