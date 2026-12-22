package tailnet

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/veqri/veqri/internal/proto"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

const domain = "example-tail.ts.net"

// startNetwork runs a control server on this computer that wants a sign-in. It
// has no relays, so a signed-in node stays at Starting.
func startNetwork(t *testing.T) *testcontrol.Server {
	t.Helper()
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	control := &testcontrol.Server{
		DERPMap:        &tailcfg.DERPMap{},
		MagicDNSDomain: domain,
		RequireAuth:    true,
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewServer(control)
	t.Cleanup(control.HTTPTestServer.Close)
	t.Setenv("TS_CONTROL_URL", control.HTTPTestServer.URL)
	return control
}

func run(t *testing.T, n *Node) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Run(ctx, http.NotFoundHandler())
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func await(t *testing.T, n *Node, what string, done func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if status := n.Status(t.Context()); done(status) {
			return status
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: state is %+v", what, n.Status(t.Context()))
	return Status{}
}

func TestSignInAndChoiceSurviveRestarts(t *testing.T) {
	control := startNetwork(t)
	options := Options{Dir: filepath.Join(t.TempDir(), "tailnet"), Hostname: "veqri", Log: slog.New(slog.DiscardHandler)}
	off := func(s Status) bool { return s.State == Off }
	signedIn := func(s Status) bool { return s.State != Login && s.Origin == "https://veqri."+domain }

	n := New(options)
	stop := run(t, n)
	if status := n.Status(t.Context()); !off(status) || n.Origin() != "" {
		t.Fatalf("before Up: %+v", status)
	}
	if err := n.Up(); err != nil {
		t.Fatal(err)
	}
	link := await(t, n, "sign-in link", func(s Status) bool { return s.State == Login }).Link
	if !control.CompleteAuth(link) {
		t.Fatalf("not a sign-in link: %q", link)
	}
	await(t, n, "signed in", signedIn)
	stop()

	n = New(options)
	stop = run(t, n)
	await(t, n, "signed in after a restart", signedIn)
	if err := n.Down(); err != nil {
		t.Fatal(err)
	}
	await(t, n, "off", off)
	stop()

	n = New(options)
	run(t, n)
	if status := n.Status(t.Context()); !off(status) {
		t.Fatalf("a restart turned it on: %+v", status)
	}
	if err := n.Up(); err != nil {
		t.Fatal(err)
	}
	await(t, n, "signed in after Down and Up", signedIn)
}

func TestDownWithoutUp(t *testing.T) {
	n := New(Options{Dir: filepath.Join(t.TempDir(), "tailnet"), Hostname: "veqri", Log: slog.New(slog.DiscardHandler)})
	if err := n.Down(); err != nil {
		t.Fatal(err)
	}
}

func TestEveryStateSaysWhatToDo(t *testing.T) {
	running := func(change func(*ipnstate.Status)) *ipnstate.Status {
		answer := &ipnstate.Status{
			BackendState:   "Running",
			TailscaleIPs:   []netip.Addr{netip.MustParseAddr("100.64.0.1")},
			Self:           &ipnstate.PeerStatus{DNSName: "veqri." + domain + "."},
			CurrentTailnet: &ipnstate.TailnetStatus{MagicDNSEnabled: true},
			CertDomains:    []string{"veqri." + domain},
		}
		change(answer)
		return answer
	}
	soon := time.Now().Add(48 * time.Hour)
	for name, test := range map[string]struct {
		answer *ipnstate.Status
		state  State
		link   string
		text   string
	}{
		"starting":        {&ipnstate.Status{BackendState: "NoState"}, Starting, "", "Connecting"},
		"link not here":   {&ipnstate.Status{BackendState: "NeedsLogin"}, Starting, "", "Connecting"},
		"sign in":         {&ipnstate.Status{BackendState: "NeedsLogin", AuthURL: "https://login.example/a/1"}, Login, "https://login.example/a/1", "Sign in"},
		"approval":        {&ipnstate.Status{BackendState: "NeedsMachineAuth"}, Approval, machinesPage, "Approve"},
		"no names":        {running(func(s *ipnstate.Status) { s.CurrentTailnet.MagicDNSEnabled = false }), NoNames, dnsPage, "MagicDNS"},
		"no certificates": {running(func(s *ipnstate.Status) { s.CertDomains = nil }), NoCertificates, dnsPage, "HTTPS Certificates"},
		"ready":           {running(func(*ipnstate.Status) {}), Ready, "", "https://veqri." + domain},
		"expires":         {running(func(s *ipnstate.Status) { s.Self.KeyExpiry = &soon }), Ready, machinesPage, "key expiry"},
	} {
		status := read(test.answer)
		if status.State != test.state || status.Link != test.link || !strings.Contains(status.Text(proto.English), test.text) {
			t.Errorf("%s: %s, %q, %q", name, status.State, status.Text(proto.English), status.Link)
		}
		if status.Text(proto.Russian) == "" {
			t.Errorf("%s: no Russian text", name)
		}
	}
}
