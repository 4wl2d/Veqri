// Package tailnet puts the core on the owner's private Tailscale network. The
// node lives inside this process: the Mac needs no VPN of its own, and nothing
// is reachable from the public internet.
package tailnet

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/securefs"
	"tailscale.com/client/local"
	"tailscale.com/envknob"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
	"tailscale.com/types/logger"
)

type State string

const (
	Off            State = "off"
	Starting       State = "starting"
	Login          State = "login"           // the owner has to open Status.Link
	Approval       State = "approval"        // the network wants new computers approved
	NoNames        State = "no_names"        // MagicDNS is off in the account
	NoCertificates State = "no_certificates" // HTTPS certificates are off in the account
	Certificate    State = "certificate"     // waiting for the first certificate
	Ready          State = "ready"
	Failed         State = "failed"
)

type Status struct {
	State  State
	Origin string // https://<host>.<tailnet>.ts.net, once it is known
	Link   string // where the owner has to go, if anywhere
	Error  string // for Failed
}

// Text says what is going on and what to do about it.
func (s Status) Text(lang proto.Lang) string {
	switch s.State {
	case Off:
		return core.Text(lang, "Выключена. Включить: veqri tailnet up", "Off. Turn it on: veqri tailnet up")
	case Login:
		return core.Text(lang, "Войдите в Tailscale", "Sign in to Tailscale")
	case Approval:
		return core.Text(lang, "Подтвердите этот компьютер", "Approve this computer")
	case NoNames:
		return core.Text(lang, "Включите MagicDNS", "Turn on MagicDNS")
	case NoCertificates:
		return core.Text(lang, "Включите HTTPS Certificates", "Turn on HTTPS Certificates")
	case Certificate:
		return core.Text(lang, "Получаю сертификат, обычно меньше минуты", "Getting a certificate, usually under a minute")
	case Ready:
		if s.Link != "" {
			return core.Text(lang, "Вход скоро закончится. Отключите Key expiry для этого компьютера",
				"The sign-in expires soon. Disable key expiry for this computer")
		}
		return s.Origin
	case Failed:
		return core.Text(lang, "Не удалось подключиться, пробую снова: ", "Could not connect, trying again: ") + s.Error
	}
	return core.Text(lang, "Подключаюсь", "Connecting")
}

const (
	machinesPage = "https://login.tailscale.com/admin/machines"
	dnsPage      = "https://login.tailscale.com/admin/dns"
)

type Options struct {
	Dir      string // private state of the node
	Hostname string
	Log      *slog.Logger
}

type Node struct {
	o    Options
	wake chan struct{}

	mu      sync.Mutex
	status  Status
	session context.CancelFunc // ends the running node
}

func New(o Options) *Node {
	return &Node{o: o, wake: make(chan struct{}, 1), status: Status{State: Off}}
}

// The owner's choice survives restarts as an empty file. The sign-in is kept
// when the network is turned off, because a new one could change the address
// that the glasses app is built for.
func (n *Node) marker() string { return filepath.Join(n.o.Dir, "on") }

func (n *Node) on() bool {
	_, err := os.Stat(n.marker())
	return err == nil
}

// Up connects the core to the private network, now and after every start.
func (n *Node) Up() error {
	if err := securefs.EnsurePrivateDir(n.o.Dir); err != nil {
		return err
	}
	if err := securefs.WritePrivateFile(n.marker(), nil); err != nil {
		return err
	}
	n.mu.Lock()
	if n.status.State == Off {
		n.status = Status{State: Starting}
	}
	n.mu.Unlock()
	n.signal()
	return nil
}

// Down takes the core off the private network until the next Up.
func (n *Node) Down() error {
	if err := os.Remove(n.marker()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	n.mu.Lock()
	if n.session != nil {
		n.session()
	}
	n.mu.Unlock()
	n.signal()
	return nil
}

func (n *Node) signal() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

func (n *Node) Status(context.Context) Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status
}

// Origin is the address for paired devices, or "" while it is unknown.
func (n *Node) Origin() string {
	return n.Status(context.Background()).Origin
}

func (n *Node) set(status Status) {
	n.mu.Lock()
	changed := n.status.State != status.State
	n.status = status
	n.mu.Unlock()
	if changed {
		n.o.Log.Info("private network", "state", status.State, "error", status.Error)
	}
}

// Run serves handler on the private network while it is turned on. A failure
// never ends it: the core has to work without the network.
func (n *Node) Run(ctx context.Context, handler http.Handler) error {
	// The node would send its diagnostic log to Tailscale.
	envknob.SetNoLogsNoSupport()
	const first, longest = 5 * time.Second, 10 * time.Minute
	wait := first
	for ctx.Err() == nil {
		var retry <-chan time.Time
		session, cancel := context.WithCancel(ctx)
		n.mu.Lock()
		n.session = cancel // before the marker is read, so that Down is never missed
		n.mu.Unlock()
		if n.on() {
			n.set(Status{State: Starting, Origin: n.Origin()})
			served, err := n.serve(session, handler)
			if served {
				wait = first
			}
			if session.Err() == nil {
				n.set(Status{State: Failed, Origin: n.Origin(), Error: err.Error()})
				retry = time.After(wait)
				wait = min(2*wait, longest)
			}
		}
		cancel()
		if ctx.Err() == nil && !n.on() {
			n.set(Status{State: Off})
		}
		select {
		case <-ctx.Done():
		case <-n.wake:
			wait = first
		case <-retry:
		}
	}
	return ctx.Err()
}

var errExpired = errors.New("the sign-in has expired")

// serve runs one node until ctx ends or something breaks. served reports
// whether devices could reach it.
func (n *Node) serve(ctx context.Context, handler http.Handler) (served bool, err error) {
	server := &tsnet.Server{Dir: n.o.Dir, Hostname: n.o.Hostname, UserLogf: logger.Discard}
	if err := server.Start(); err != nil {
		return false, errors.Join(err, server.Close())
	}
	web := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0), // handshakes of devices that went away
	}
	var listener sync.WaitGroup
	defer func() {
		// Sockets are closed by the hub; this waits for short requests only.
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = web.Shutdown(end)
		_ = server.Close()
		listener.Wait()
	}()
	client, err := server.LocalClient()
	if err != nil {
		return false, err
	}

	var listening bool
	ready := make(chan struct{})
	ended := make(chan error, 1)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		answer, err := client.StatusWithoutPeers(ctx)
		if err != nil {
			return served, err
		}
		status := read(answer)
		switch {
		case status.State == Ready && !listening:
			listening = true
			listener.Go(func() { ended <- listen(ctx, server, client, web, answer.CertDomains[0], ready) })
			status.State = Certificate
		case status.State == Ready && !served:
			status.State = Certificate
		case answer.BackendState == "NeedsLogin" && listening:
			return served, errExpired // the next node asks for a new link
		}
		n.set(status)
		select {
		case <-ctx.Done():
			return served, ctx.Err()
		case err := <-ended:
			return served, err
		case <-ready:
			ready = nil
			served = true
			tick.Reset(15 * time.Second)
		case <-tick.C:
		}
	}
}

// listen serves HTTPS inside the private network. It asks for the certificate
// first: otherwise the first connection of the glasses waits for it.
func listen(ctx context.Context, server *tsnet.Server, client *local.Client, web *http.Server, domain string, ready chan<- struct{}) error {
	if _, _, err := client.CertPair(ctx, domain); err != nil {
		return err
	}
	listener, err := server.ListenTLS("tcp", ":443")
	if err != nil {
		return err
	}
	close(ready)
	return web.Serve(listener)
}

func read(answer *ipnstate.Status) Status {
	status := Status{State: Starting}
	if answer.Self != nil {
		if name := strings.TrimSuffix(answer.Self.DNSName, "."); name != "" {
			status.Origin = "https://" + name
		}
	}
	switch answer.BackendState {
	case "NeedsLogin":
		if answer.AuthURL != "" {
			status.State, status.Link = Login, answer.AuthURL
		}
	case "NeedsMachineAuth":
		status.State, status.Link = Approval, machinesPage
	case "Running":
		switch {
		case answer.Self == nil || answer.CurrentTailnet == nil || len(answer.TailscaleIPs) == 0:
		case !answer.CurrentTailnet.MagicDNSEnabled:
			status.State, status.Link = NoNames, dnsPage
		case len(answer.CertDomains) == 0:
			status.State, status.Link = NoCertificates, dnsPage
		default:
			status.State = Ready
			if expires := answer.Self.KeyExpiry; expires != nil && time.Until(*expires) < 30*24*time.Hour {
				status.Link = machinesPage
			}
		}
	}
	return status
}
