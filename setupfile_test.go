package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fillIn answers the form the way a user does: by typing behind the "=".
func fillIn(form string, answers map[string]string) string {
	lines := strings.Split(form, "\n")
	for i, line := range lines {
		key, _, ok := strings.Cut(line, "=")
		if v, asked := answers[strings.TrimSpace(key)]; ok && asked && !strings.HasPrefix(line, "#") {
			lines[i] = strings.TrimSpace(key) + " = " + v
		}
	}
	return strings.Join(lines, "\n")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSetupFile_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), setupFileName)
	if err := writeSetupTemplate(path, setupInput{Profile: firstProfileName}); err != nil {
		t.Fatal(err)
	}
	if setupFileTouched(path) {
		t.Error("a form nobody has filled in counts as touched")
	}
	if _, err := readSetupFile(path); err == nil || !strings.Contains(err.Error(), "no server address") {
		t.Errorf("empty form: err = %v, want the missing address named", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	filled := fillIn(string(raw), map[string]string{
		"host": "https://books.example.com", "user": "alice",
		"password": "a=b # c", "tailscale_auth_key": "tskey-auth-x",
	})
	// What a Windows editor makes of it: a byte order mark and CRLF.
	writeFile(t, path, "\ufeff"+strings.ReplaceAll(filled, "\n", "\r\n"))
	if !setupFileTouched(path) {
		t.Error("a filled-in form does not count as touched")
	}
	got, err := readSetupFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := setupInput{
		Profile: firstProfileName, Backend: BackendOPDS, Host: "https://books.example.com",
		User: "alice", Pass: "a=b # c", AuthKey: "tskey-auth-x",
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// Opening the setup screen again must not wipe what was entered.
	if err := writeSetupTemplate(path, setupInput{Profile: "other"}); err != nil {
		t.Fatal(err)
	}
	removeUntouchedSetupFile(path)
	if again, err := readSetupFile(path); err != nil || again != want {
		t.Errorf("the filled-in form was replaced: %+v, %v", again, err)
	}
}

func TestSetupFile_UntouchedFormIsTidiedAway(t *testing.T) {
	path := filepath.Join(t.TempDir(), setupFileName)
	if err := writeSetupTemplate(path, setupInput{Profile: "a"}); err != nil {
		t.Fatal(err)
	}
	removeUntouchedSetupFile(path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the empty form is still there: %v", err)
	}
	if _, err := readSetupFile(path); err == nil || !strings.Contains(err.Error(), setupFileName) {
		t.Errorf("missing form: err = %v, want the file named", err)
	}
}

func TestSetupFile_ExplainsMistakes(t *testing.T) {
	for name, tc := range map[string]struct{ content, want string }{
		"no scheme":     {"host = 192.168.1.10:8083", "http:// or https://"},
		"typo in a key": {"# x\nhsot = http://a", `line 2: unknown entry "hsot"`},
		"no equals":     {"host http://a", "line 1"},
		"bad backend":   {"host = http://a\nbackend = calibre", "opds or webdav"},
		"utf-16":        {"\xff\xfeh\x00", "plain text"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), setupFileName)
			writeFile(t, path, tc.content)
			if !setupFileTouched(path) {
				t.Error("the form would not be picked up, so the mistake stays unexplained")
			}
			if _, err := readSetupFile(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestProfileForSetup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pocketbeam.cfg")
	if cur, err := profileForSetup(path, nil, firstProfileName); cur != nil || err != nil {
		t.Errorf("fresh install: got %+v, %v; want a new profile", cur, err)
	}

	writeFile(t, path, `active = home
state_db = /db.sqlite
check_updates = off
[home]
host = http://one.lan
library = /books/home
[nas]
host = http://two.lan
library = /books/nas
[broken]
backend = opds
typo = 1
library = /books/broken
`)
	for name, library := range map[string]string{"home": "/books/home", "NAS": "/books/nas"} {
		cur, err := profileForSetup(path, nil, name)
		if err != nil || cur == nil {
			t.Fatalf("%s: got %+v, %v; want the stored profile", name, cur, err)
		}
		if cur.Library != library || cur.CheckUpdates {
			t.Errorf("%s: library %q, updates %v; want %q and the file's off", name, cur.Library, cur.CheckUpdates, library)
		}
	}
	if cur, err := profileForSetup(path, nil, "new"); cur != nil || err != nil {
		t.Errorf("new name: got %+v, %v; want a new profile", cur, err)
	}
	if cur, err := profileForSetup(path, nil, "broken"); err == nil {
		t.Errorf("damaged profile: got %+v; want an error instead of a fresh folder", cur)
	}
	if got := freeProfileName(path); got != "server2" {
		t.Errorf("freeProfileName = %q, want server2", got)
	}
}

func TestEnableTailscale_DropsTheKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pocketbeam.cfg")
	writeFile(t, path, `active = home
state_db = /db.sqlite
tailscale = off
tailscale_auth_key = tskey-auth-used
tailscale_hostname = reader
[home]
host = http://one.lan
library = /books/home
`)
	if err := EnableTailscale(path); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := (TailscaleConfig{Enabled: true, Hostname: "reader"}); cfg.Tailscale != want {
		t.Errorf("Tailscale = %+v, want %+v", cfg.Tailscale, want)
	}
	if cfg.Host != "http://one.lan" {
		t.Errorf("the profile was damaged: %+v", cfg)
	}
}

// A failed first setup must not leave the app insisting on a tailnet it
// never got into.
func TestJoinWithKey_Undo(t *testing.T) {
	t.Cleanup(func() { serverRoute.Store(nil) })
	undo := joinWithKey("tskey-auth-x", filepath.Join(t.TempDir(), "pocketbeam.cfg"))
	if serverRoute.Load() == nil {
		t.Fatal("no route through Tailscale")
	}
	undo()
	if serverRoute.Load() != nil {
		t.Error("the route is still there after a failed setup")
	}
}

func TestKeyboardQueue(t *testing.T) {
	var q keyboardQueue
	if !q.ask(keyboardRequest{title: "User", maxLen: 10}) {
		t.Fatal("first request refused")
	}
	if q.ask(keyboardRequest{title: "User", maxLen: 10}) {
		t.Error("an impatient second tap queued another keyboard")
	}
	if _, ok := q.take(); ok {
		t.Error("the keyboard opened before the previous one was gone")
	}
	q.release()
	if r, ok := q.take(); !ok || r.title != "User" || r.maxLen != 10 {
		t.Errorf("take = %+v, %v; want the request", r, ok)
	}
	if _, ok := q.take(); ok {
		t.Error("the same request opened a second keyboard")
	}
	q.ask(keyboardRequest{title: "Password"})
	q.cancel()
	q.release()
	if _, ok := q.take(); ok {
		t.Error("a keyboard opened after the user left")
	}
}

func TestWrapText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{"one two", "one two"},
		{"one two three four", "one two|three four"},
		{"one two three four five six", "one two|three f..."},
		{"unbreakable-word x", "unbreak...|x"},
	} {
		if got := strings.Join(wrapText(tc.in, 10, 2), "|"); got != tc.want {
			t.Errorf("wrapText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
