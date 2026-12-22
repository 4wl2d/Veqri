package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/veqri/veqri/internal/ids"
	"github.com/veqri/veqri/internal/pairing"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/store"
)

// rig is a hub behind an in-memory network. Every test runs in a synctest
// bubble, so time passes only while everybody waits.
type rig struct {
	*testing.T
	hub      *Hub
	store    *store.Store
	registry *pairing.Registry
	server   *httptest.Server
}

func bubble(t *testing.T, test func(t *testing.T, r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open(t.Context(), ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		r := &rig{T: t, store: s, registry: pairing.New(s)}
		r.start()
		test(t, r)
	})
}

// start runs a new hub on the same store, as after a restart of the core.
func (r *rig) start() {
	r.hub = New(r.store, r.registry, slog.New(slog.NewTextHandler(io.Discard, nil)))
	link := r.hub
	r.server = httptest.NewTestServer(r.T, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if address := req.Header.Get(addressHeader); address != "" {
			req.RemoteAddr = address
		}
		link.ServeHTTP(w, req)
	}))
	r.Cleanup(r.hub.Close)
}

// addressHeader lets a test connect from any address.
const addressHeader = "Test-Address"

type device struct {
	proto.Paired
	role proto.Role
}

func (r *rig) pair(role proto.Role) device {
	r.Helper()
	code, _, err := r.registry.NewCode(r.Context())
	if err != nil {
		r.Fatal(err)
	}
	paired, err := r.registry.Pair(r.Context(), "192.0.2.7", proto.Pair{Code: code, Name: string(role), Role: role})
	if err != nil {
		r.Fatal(err)
	}
	return device{paired, role}
}

type dialing struct {
	token   string // as a subprotocol, the way browsers send it
	bearer  string
	version string           // "" is the right one
	address string           // "" is one on the network
	conn    func(c net.Conn) // changes the connection before it is used
}

func (r *rig) dial(d dialing) (*websocket.Conn, *http.Response, error) {
	client := *r.server.Client()
	transport := client.Transport.(*http.Transport).Clone()
	if dial := transport.DialContext; d.conn != nil {
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := dial(ctx, network, address)
			if err == nil {
				d.conn(c)
			}
			return c, err
		}
	}
	client.Transport = transport
	header := http.Header{"Origin": {"https://app.example.com"}, addressHeader: {d.address}}
	if d.version == "" {
		d.version = proto.Subprotocol
	}
	protocols := []string{d.version}
	if d.token != "" {
		protocols = append(protocols, proto.AuthPrefix+d.token)
	}
	if d.bearer != "" {
		header.Set("Authorization", "Bearer "+d.bearer)
	}
	conn, response, err := websocket.Dial(r.Context(), "http://core.example/v1/link",
		&websocket.DialOptions{HTTPClient: &client, HTTPHeader: header, Subprotocols: protocols})
	if err == nil {
		conn.SetReadLimit(-1)
		r.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, response, err
}

// frame is anything the core sends.
type frame struct {
	proto.Request
	Re    string
	OK    bool
	Error *proto.Error
	Topic string
	Rev   int64
	Event string

	at time.Time
}

// peer is a client that reads everything.
type peer struct {
	*testing.T
	conn   *websocket.Conn
	frames chan frame
	closed error // set before frames is closed
}

func (r *rig) open(d dialing) *peer {
	r.Helper()
	conn, _, err := r.dial(d)
	if err != nil {
		r.Fatal(err)
	}
	p := &peer{T: r.T, conn: conn, frames: make(chan frame, 10_000)}
	go func() {
		defer close(p.frames)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				p.closed = err
				return
			}
			f := frame{at: time.Now()}
			if err := json.Unmarshal(data, &f); err != nil {
				p.closed = err
				return
			}
			p.frames <- f
		}
	}()
	return p
}

func (r *rig) join(d device, topics ...string) *peer {
	r.Helper()
	p := r.open(dialing{token: d.Token})
	if f := p.ask("hello", hello(d.role, topics...)); !f.OK {
		r.Fatalf("hello: %+v", f.Error)
	}
	return p
}

func hello(role proto.Role, topics ...string) proto.Hello {
	return proto.Hello{Protocol: 2, Role: role, App: "test", Lang: proto.English, TZ: "Europe/Paris", Topics: topics}
}

func (p *peer) write(frame any) {
	p.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		p.Fatal(err)
	}
	if err := p.conn.Write(context.Background(), websocket.MessageText, data); err != nil {
		p.Fatal(err)
	}
}

func (p *peer) send(id, op string, body any) {
	p.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		p.Fatal(err)
	}
	p.write(proto.Request{ID: id, Op: op, Body: raw})
}

// next returns the next frame of the core.
func (p *peer) next() frame {
	p.Helper()
	select {
	case f, open := <-p.frames:
		if !open {
			p.Fatalf("the link is closed: %v", p.closed)
		}
		return f
	case <-time.After(5 * time.Minute):
		p.Fatal("the core is silent")
	}
	return frame{}
}

// answer returns the answer to a request and skips topics and events.
func (p *peer) answer(id string) frame {
	p.Helper()
	for {
		if f := p.next(); f.Re == id {
			return f
		}
	}
}

func (p *peer) ask(op string, body any) frame {
	p.Helper()
	id := ids.New()
	p.send(id, op, body)
	return p.answer(id)
}

// quiet reports whether nothing arrives for a while.
func (p *peer) quiet() {
	p.Helper()
	select {
	case f, open := <-p.frames:
		p.Errorf("unexpected frame %+v (open %v, %v)", f, open, p.closed)
	case <-time.After(3 * time.Second):
	}
}

// goodbye returns the close code of the core.
func (p *peer) goodbye() int {
	p.Helper()
	deadline := time.After(5 * time.Minute)
	for {
		select {
		case _, open := <-p.frames:
			if !open {
				return int(websocket.CloseStatus(p.closed))
			}
		case <-deadline:
			p.Fatal("the link stays open")
		}
	}
}

func (f frame) code() proto.Code {
	if f.Error == nil {
		return ""
	}
	return f.Error.Code
}

func code(err error) proto.Code {
	var known *proto.Error
	if errors.As(err, &known) {
		return known.Code
	}
	return ""
}
