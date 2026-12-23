package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// TestTailnet_ReachesServer runs a private tailnet on this machine, with a
// book server that is only reachable inside it, and goes through the same
// steps as the device: join, probe, and come back later from the state file.
func TestTailnet_ReachesServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t.Setenv("TMPDIR", t.TempDir())
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })

	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: "tail-scale.ts.net",
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)

	server := &tsnet.Server{
		Dir:        t.TempDir(),
		ControlURL: control.HTTPTestServer.URL,
		Hostname:   "books",
		Store:      new(mem.Store),
		Ephemeral:  true,
	}
	t.Cleanup(func() { server.Close() })
	st, err := server.Up(ctx)
	if err != nil {
		t.Fatalf("book server: %v", err)
	}
	ln, err := server.Listen("tcp", ":80")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, pass, _ := r.BasicAuth(); pass != "secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `<feed xmlns="http://www.w3.org/2005/Atom"></feed>`)
		}))
	}()
	host := "http://" + st.TailscaleIPs[0].String()

	cfgPath := filepath.Join(t.TempDir(), "pocketbeam.cfg")
	cfg := TailscaleConfig{Enabled: true, Hostname: "reader", ControlURL: control.HTTPTestServer.URL}
	join := func() (address string) {
		t.Helper()
		tn := newTailnet(cfg, cfgPath)
		defer tn.Close()
		serverRoute.Store(tn)
		defer serverRoute.Store(nil)
		if err := tn.Connect(ctx); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if err := ProbeCWA(ctx, host, "reader", "secret"); err != nil {
			t.Errorf("ProbeCWA through the tailnet: %v", err)
		}
		if err := ProbeCWA(ctx, host, "reader", "wrong"); err == nil || !strings.Contains(err.Error(), "rejected") {
			t.Errorf("ProbeCWA with a wrong password = %v, want a rejection", err)
		}
		ip4, _ := tn.current().(*tsNode).srv.TailscaleIPs()
		return ip4.String()
	}

	first := join()
	if second := join(); second != first {
		t.Errorf("the device came back as %s instead of %s: its identity was not kept", second, first)
	}
}
