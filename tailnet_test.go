package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn"
)

type fakeNode struct {
	up         func(ctx context.Context) error
	needsLogin bool
	dials      int
	closed     bool
}

func (n *fakeNode) Up(ctx context.Context) error    { return n.up(ctx) }
func (n *fakeNode) NeedsLogin(context.Context) bool { return n.needsLogin }
func (n *fakeNode) Close() error                    { n.closed = true; return nil }
func (n *fakeNode) Dial(context.Context, string, string) (net.Conn, error) {
	n.dials++
	c, _ := net.Pipe()
	return c, nil
}

// fakeTailnet returns a tailnet that hands out nodes in order.
func fakeTailnet(t *testing.T, nodes ...*fakeNode) *tailnet {
	t.Helper()
	tn := newTailnetWith(func() (tailnetNode, error) {
		if len(nodes) == 0 {
			return nil, errors.New("no more nodes")
		}
		n := nodes[0]
		nodes = nodes[1:]
		return n, nil
	})
	t.Cleanup(tn.Close)
	return tn
}

func routeThrough(t *testing.T, tn *tailnet) {
	t.Helper()
	serverRoute.Store(tn)
	t.Cleanup(func() { serverRoute.Store(nil) })
}

func waitForDone(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestTailnet_ConnectReusesRunningNode(t *testing.T) {
	ups := 0
	node := &fakeNode{up: func(context.Context) error { ups++; return nil }}
	tn := fakeTailnet(t, node)
	for range 2 {
		if err := tn.Connect(context.Background()); err != nil {
			t.Fatalf("Connect: %v", err)
		}
	}
	if ups != 2 || node.closed {
		t.Errorf("ups = %d, closed = %v; want the same node asked twice and kept", ups, node.closed)
	}
}

func TestTailnet_TimeoutKeepsNodeForNextAttempt(t *testing.T) {
	node := &fakeNode{up: waitForDone}
	tn := fakeTailnet(t, node)
	tn.upTimeout = 10 * time.Millisecond
	if err := tn.Connect(context.Background()); !errors.Is(err, errTailnetTimeout) {
		t.Fatalf("Connect = %v, want %v", err, errTailnetTimeout)
	}
	if node.closed {
		t.Error("node was closed; it should go on connecting in the background")
	}
	node.up = func(context.Context) error { return nil }
	if err := tn.Connect(context.Background()); err != nil {
		t.Errorf("second Connect: %v", err)
	}
}

func TestTailnet_LoginNeededDropsNode(t *testing.T) {
	first := &fakeNode{up: waitForDone, needsLogin: true}
	second := &fakeNode{up: func(context.Context) error { return nil }}
	tn := fakeTailnet(t, first, second)
	tn.upTimeout = 10 * time.Millisecond
	if err := tn.Connect(context.Background()); !errors.Is(err, errTailnetLogin) {
		t.Fatalf("Connect = %v, want %v", err, errTailnetLogin)
	}
	if !first.closed {
		t.Error("the node without a login was not closed")
	}
	if err := tn.Connect(context.Background()); err != nil {
		t.Errorf("Connect with a fresh node: %v", err)
	}
}

func TestTailnet_StopCancelsConnect(t *testing.T) {
	tn := fakeTailnet(t, &fakeNode{up: waitForDone})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	if err := tn.Connect(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Connect = %v, want context.Canceled", err)
	}
}

func TestTailnet_CloseAbortsConnect(t *testing.T) {
	entered := make(chan struct{})
	node := &fakeNode{up: func(ctx context.Context) error {
		close(entered)
		return waitForDone(ctx)
	}}
	tn := fakeTailnet(t, node)
	result := make(chan error, 1)
	go func() { result <- tn.Connect(context.Background()) }()
	<-entered
	tn.Close()
	if err := <-result; err == nil {
		t.Error("Connect succeeded although the app was closing")
	}
	if !node.closed {
		t.Error("node was left running")
	}
	if err := tn.Connect(context.Background()); !errors.Is(err, errTailnetDown) {
		t.Errorf("Connect after Close = %v, want %v", err, errTailnetDown)
	}
}

// While Tailscale is configured but down, the password must not travel to
// whoever answers at the server's address on the local network.
func TestDialServer_NeverFallsBackToDirect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- struct{}{}
			c.Close()
		}
	}()

	routeThrough(t, fakeTailnet(t))
	err = ProbeCWA(context.Background(), "http://"+ln.Addr().String(), "user", "secret")
	if !errors.Is(err, errTailnetDown) {
		t.Errorf("ProbeCWA = %v, want %v", err, errTailnetDown)
	}
	select {
	case <-accepted:
		t.Error("the probe connected directly")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestDialServer_UsesTailnet(t *testing.T) {
	node := &fakeNode{up: func(context.Context) error { return nil }}
	tn := fakeTailnet(t, node)
	routeThrough(t, tn)
	if err := tn.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, err := dialServer(context.Background(), "tcp", "books.example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if node.dials != 1 {
		t.Errorf("dials through the tailnet = %d, want 1", node.dials)
	}
}

func TestStateStore_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.state")
	s, err := openStateStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadState("a"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Errorf("ReadState on an empty store = %v, want ErrStateNotExist", err)
	}
	for id, v := range map[ipn.StateKey]string{"a": "one", "b": "two"} {
		if err := s.WriteState(id, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WriteState("a", nil); err != nil {
		t.Fatal(err)
	}

	again, err := openStateStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.ReadState("b"); err != nil || string(got) != "two" {
		t.Errorf("ReadState(b) = %q, %v; want \"two\"", got, err)
	}
	if _, err := again.ReadState("a"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Errorf("ReadState on a deleted key = %v, want ErrStateNotExist", err)
	}
}

func TestStateStore_CorruptFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.state")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStateStore(path); err == nil {
		t.Error("a truncated state file was accepted")
	}
}

func TestTailnetLog_KeepsCredentialsOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ts.log")
	l := newTailnetLog(path, "tskey-auth-secret")
	l.Logf("using %s", "tskey-auth-secret")
	l.Logf("go to: https://login.tailscale.com/a/123abc")
	l.Logf("%s", strings.Repeat("x", tailnetLogLimit))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "secret") || strings.Contains(got, "123abc") {
		t.Errorf("log leaks a credential:\n%s", got)
	}
	if !strings.Contains(got, "using [auth key]") || !strings.Contains(got, "go to: [login link]") {
		t.Errorf("log misses its lines:\n%s", got)
	}
	if len(raw) > tailnetLogLimit {
		t.Errorf("log grew to %d bytes, over its limit", len(raw))
	}
}

func TestConfig_TailscaleSurvivesSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pocketbeam.cfg")
	const file = `active = home
state_db = /tmp/state.db
tailscale = on
tailscale_auth_key = tskey-auth-abc
tailscale_hostname = reader
tailscale_log = on

[home]
host = https://books.example.com
library = /tmp/books
`
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	want := TailscaleConfig{Enabled: true, AuthKey: "tskey-auth-abc", Hostname: "reader", Log: true}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tailscale != want {
		t.Errorf("Tailscale = %+v, want %+v", cfg.Tailscale, want)
	}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	if cfg, err = LoadConfig(path); err != nil {
		t.Fatal(err)
	}
	if cfg.Tailscale != want {
		t.Errorf("after saving: Tailscale = %+v, want %+v", cfg.Tailscale, want)
	}
}

func TestUseTailnet_OffByDefault(t *testing.T) {
	if tn := useTailnet(&Config{}, "pocketbeam.cfg"); tn != nil || serverRoute.Load() != nil {
		t.Error("Tailscale is on without the config asking for it")
	}
}
