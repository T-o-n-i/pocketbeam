// Optional Tailscale connectivity. With `tailscale = on` in the config the
// app joins the user's tailnet itself, in-process and in userspace, and
// reaches the book server through it. Nothing else on the device is
// affected: there is no TUN interface, no root and no separate daemon,
// which is what makes this possible on a stock PocketBook.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/ipn"
	"tailscale.com/tsnet"
)

const (
	// tailnetUpTimeout bounds joining the tailnet. The very first join
	// generates keys and registers the node, which takes a while on an
	// e-reader's CPU.
	tailnetUpTimeout = 90 * time.Second
	// tailnetDialTimeout bounds one connection through the tailnet. It is
	// longer than the direct dialer's budget because the first connection
	// also carries the WireGuard handshake, possibly via a relay.
	tailnetDialTimeout = 30 * time.Second
	// tailnetCloseTimeout bounds how long quitting the app waits for the
	// node to say goodbye. The state is already on disk by then.
	tailnetCloseTimeout = 3 * time.Second

	defaultTailnetHostname = "pocketbook"

	// tailnetLogLimit caps the diagnostic log of one app run.
	tailnetLogLimit = 1 << 20
)

var (
	errTailnetDown    = errors.New("Tailscale is not connected.")
	errTailnetLogin   = errors.New("Tailscale login failed. Check the auth key.")
	errTailnetTimeout = errors.New("Tailscale did not connect in time. Try again.")
	errTailnetStart   = errors.New("Tailscale could not be started.")
)

// TailscaleConfig holds the global tailscale* keys of the config file.
type TailscaleConfig struct {
	Enabled bool
	// AuthKey registers the device on its first connection. Afterwards the
	// node key in the state file is what identifies it.
	AuthKey  string
	Hostname string
	// ControlURL points at a self-hosted control server; empty means
	// Tailscale's own.
	ControlURL string
	// Log writes a diagnostic log next to the config file.
	Log bool
}

// parseTailscale turns the config file's tailscale* rows into settings.
func parseTailscale(rows []kvLine) (TailscaleConfig, error) {
	var c TailscaleConfig
	for _, kv := range rows {
		switch kv.key {
		case "tailscale":
			c.Enabled = parseBool(kv.value)
		case "tailscale_auth_key":
			c.AuthKey = kv.value
		case "tailscale_hostname":
			c.Hostname = kv.value
		case "tailscale_control_url":
			c.ControlURL = kv.value
		case "tailscale_log":
			c.Log = parseBool(kv.value)
		default:
			return c, fmt.Errorf("unknown key %q", kv.key)
		}
	}
	return c, nil
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// serverRoute is the tailnet that connections to the book server go
// through, or nil for a direct connection.
var serverRoute atomic.Pointer[tailnet]

// dialServer opens a connection to the book server. While a tailnet is
// configured there is deliberately no fallback to a direct connection: the
// server's address only means something inside the tailnet, and on a
// stranger's Wi-Fi it could belong to somebody else.
func dialServer(ctx context.Context, network, addr string) (net.Conn, error) {
	if t := serverRoute.Load(); t != nil {
		return t.dial(ctx, network, addr)
	}
	return directDial(ctx, network, addr)
}

// tailnetNode is the part of tsnet.Server the app needs, so tests can stand
// in for the network.
type tailnetNode interface {
	Up(ctx context.Context) error
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
	NeedsLogin(ctx context.Context) bool
	Close() error
}

// tailnet owns the app's Tailscale node.
type tailnet struct {
	newNode   func() (tailnetNode, error)
	upTimeout time.Duration

	life context.Context
	stop context.CancelFunc

	connectMu sync.Mutex // serialises Connect and Close

	mu   sync.Mutex // guards node
	node tailnetNode
}

func newTailnetWith(newNode func() (tailnetNode, error)) *tailnet {
	life, stop := context.WithCancel(context.Background())
	return &tailnet{newNode: newNode, upTimeout: tailnetUpTimeout, life: life, stop: stop}
}

// newTailnet prepares a node for cfg without starting it. State and log
// live next to the config file.
func newTailnet(cfg TailscaleConfig, cfgPath string) *tailnet {
	base := strings.TrimSuffix(cfgPath, filepath.Ext(cfgPath))
	logf := func(string, ...any) {}
	if cfg.Log {
		logf = newTailnetLog(base+".tailscale.log", cfg.AuthKey).Logf
	}
	return newTailnetWith(func() (tailnetNode, error) {
		return newTSNode(cfg, base+".tailscale.state", logf)
	})
}

// useTailnet routes the book server's connections through Tailscale when the
// config asks for it, and returns nil when it does not. The node itself only
// starts with the first Connect.
func useTailnet(cfg *Config, cfgPath string) *tailnet {
	if !cfg.Tailscale.Enabled {
		return nil
	}
	t := newTailnet(cfg.Tailscale, cfgPath)
	serverRoute.Store(t)
	return t
}

// joinWithKey replaces the current route with one that registers the device
// under key. The returned func puts things back for a setup that failed; a
// device that already used Tailscale stays on it, because the old node has
// been closed and both share one identity.
func joinWithKey(key, cfgPath string) (undo func()) {
	cfg := TailscaleConfig{Enabled: true}
	if disk, err := LoadConfig(cfgPath); err == nil {
		cfg = disk.Tailscale
		cfg.Enabled = true
	}
	cfg.AuthKey = key
	old := serverRoute.Load()
	if old != nil {
		old.CloseQuickly()
	}
	t := newTailnet(cfg, cfgPath)
	serverRoute.Store(t)
	return func() {
		if old == nil && serverRoute.CompareAndSwap(t, nil) {
			t.CloseQuickly()
		}
	}
}

// Connect joins the tailnet, or returns at once when the node is already
// connected. Errors are phrased for the device's screen, except for a
// cancelled ctx, which is passed on.
func (t *tailnet) Connect(ctx context.Context) error {
	t.connectMu.Lock()
	defer t.connectMu.Unlock()
	if t.life.Err() != nil {
		return errTailnetDown
	}

	upCtx, cancel := context.WithTimeout(ctx, t.upTimeout)
	defer cancel()
	unhook := context.AfterFunc(t.life, cancel)
	defer unhook()

	node := t.current()
	if node == nil {
		var err error
		if node, err = t.newNode(); err != nil {
			log.Printf("tailscale: %v", err)
			return errTailnetStart
		}
		t.setCurrent(node)
	}

	err := node.Up(upCtx)
	if err == nil {
		return nil
	}
	log.Printf("tailscale: %v", err)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Ask on a context of its own; upCtx has usually expired by now.
	askCtx, cancelAsk := context.WithTimeout(t.life, 5*time.Second)
	defer cancelAsk()
	if node.NeedsLogin(askCtx) {
		t.drop(node)
		return errTailnetLogin
	}
	if upCtx.Err() != nil {
		// Keep the node: it goes on connecting in the background, so the
		// next attempt has a head start.
		return errTailnetTimeout
	}
	t.drop(node)
	return errTailnetStart
}

func (t *tailnet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	node := t.current()
	if node == nil {
		return nil, errTailnetDown
	}
	ctx, cancel := context.WithTimeout(ctx, tailnetDialTimeout)
	defer cancel()
	return node.Dial(ctx, network, addr)
}

// Close aborts a Connect in flight and takes the node off the tailnet.
func (t *tailnet) Close() {
	t.stop()
	t.connectMu.Lock()
	defer t.connectMu.Unlock()
	if node := t.current(); node != nil {
		t.drop(node)
	}
}

// CloseQuickly is Close for a quitting app: it waits a moment, not forever.
func (t *tailnet) CloseQuickly() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t.Close()
	}()
	select {
	case <-done:
	case <-time.After(tailnetCloseTimeout):
	}
}

func (t *tailnet) current() tailnetNode {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.node
}

func (t *tailnet) setCurrent(n tailnetNode) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.node = n
}

func (t *tailnet) drop(n tailnetNode) {
	t.setCurrent(nil)
	_ = n.Close()
}

// tsNode is the real tailnetNode.
type tsNode struct{ srv *tsnet.Server }

func newTSNode(cfg TailscaleConfig, statePath string, logf func(string, ...any)) (tailnetNode, error) {
	// Keep the node's logs on the device instead of uploading them to
	// Tailscale, which tsnet does by default.
	envknob.SetNoLogsNoSupport()

	store, err := openStateStore(statePath)
	if err != nil {
		return nil, err
	}
	hostname := cfg.Hostname
	if hostname == "" {
		hostname = defaultTailnetHostname
	}
	return &tsNode{srv: &tsnet.Server{
		// tsnet insists on chmod for the files it keeps here, which the
		// reader's FAT storage can refuse. Only scratch files end up in
		// this directory, so it can live in memory; the part worth keeping
		// goes through Store.
		Dir:        filepath.Join(os.TempDir(), "pocketbeam-tailscale"),
		Store:      store,
		Hostname:   hostname,
		AuthKey:    cfg.AuthKey,
		ControlURL: cfg.ControlURL,
		Logf:       logf,
		UserLogf:   logf,
	}}, nil
}

func (n *tsNode) Up(ctx context.Context) error {
	_, err := n.srv.Up(ctx)
	return err
}

func (n *tsNode) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	return n.srv.Dial(ctx, network, addr)
}

func (n *tsNode) NeedsLogin(ctx context.Context) bool {
	lc, err := n.srv.LocalClient()
	if err != nil {
		return false
	}
	st, err := lc.StatusWithoutPeers(ctx)
	return err == nil && st.BackendState == ipn.NeedsLogin.String()
}

func (n *tsNode) Close() error { return n.srv.Close() }

// stateStore keeps the node's identity in one JSON file. Tailscale's own
// file store sets permissions on every write and fails where the filesystem
// has none, as on the reader's FAT volume.
type stateStore struct {
	path string

	mu   sync.Mutex
	data map[ipn.StateKey][]byte
}

var _ ipn.StateStore = (*stateStore)(nil)

func openStateStore(path string) (*stateStore, error) {
	s := &stateStore{path: path, data: map[ipn.StateKey][]byte{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.data == nil {
		s.data = map[ipn.StateKey][]byte{}
	}
	return s, nil
}

func (s *stateStore) ReadState(id ipn.StateKey) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.data[id]
	if !ok {
		return nil, ipn.ErrStateNotExist
	}
	return append([]byte{}, b...), nil
}

func (s *stateStore) WriteState(id ipn.StateKey, bs []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bs == nil {
		delete(s.data, id)
	} else {
		s.data[id] = append([]byte{}, bs...)
	}
	raw, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := syncClose(f); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	syncDir(filepath.Dir(s.path))
	return nil
}

// loginLink matches the link that would let its reader add the device to a
// tailnet of their own.
var loginLink = regexp.MustCompile(`https://login\.tailscale\.com/\S+`)

// tailnetLog is a size-capped diagnostic log. It is meant to be handed to
// somebody else, so credentials are kept out of it.
type tailnetLog struct {
	authKey string

	mu   sync.Mutex
	w    io.Writer
	left int
}

func newTailnetLog(path, authKey string) *tailnetLog {
	l := &tailnetLog{authKey: authKey, left: tailnetLogLimit}
	f, err := os.Create(path)
	if err != nil {
		log.Printf("tailscale log: %v", err)
		return l
	}
	l.w = f
	return l
}

func (l *tailnetLog) Logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if l.authKey != "" {
		line = strings.ReplaceAll(line, l.authKey, "[auth key]")
	}
	line = loginLink.ReplaceAllString(line, "[login link]")
	line = time.Now().Format("15:04:05.000 ") + strings.TrimRight(line, "\n") + "\n"

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w == nil || len(line) > l.left {
		return
	}
	l.left -= len(line)
	_, _ = io.WriteString(l.w, line)
}
