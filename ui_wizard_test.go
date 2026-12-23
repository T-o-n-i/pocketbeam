//go:build !arm

package main

import (
	"errors"
	"image"
	"strings"
	"testing"
)

func drawWizardOn(w wizardState) (*recordCanvas, bool) {
	c := newRecordCanvas()
	_, busy := drawWizard(c, computeLayout(c.Size()), w)
	return c, busy
}

func TestDrawWizardSteps(t *testing.T) {
	cases := []struct {
		name string
		wiz  wizardState
		want []string
		miss string
	}{
		{
			name: "welcome",
			wiz:  wizardState{step: stepWelcome},
			want: []string{"Set up your server", setupFileName, "The file is filled in", "Type it in here instead", "Quit"},
			miss: "That did not work yet:",
		},
		{
			name: "welcome after a failed attempt, opened from settings",
			wiz:  wizardState{step: stepWelcome, err: errors.New("Username or password rejected by the server."), returnTo: screenSettings},
			want: []string{"That did not work yet:", "Username or password rejected by the server.", "Back"},
			miss: "Quit",
		},
		{
			name: "form, empty",
			wiz:  wizardState{step: stepForm},
			want: []string{"Calibre-Web / OPDS (tap to change)", "Server address", "User name", "Password", "Not filled in", "Connect", "Back"},
			miss: "Name on this reader",
		},
		{
			name: "form, filled in",
			wiz:  wizardState{step: stepForm, backend: BackendWebDAV, url: "https://nc.example", user: "alice", pass: "hunter2"},
			want: []string{"WebDAV / Nextcloud (tap to change)", "https://nc.example", "alice", "Entered"},
			// The entered password is never echoed back to the screen.
			miss: "hunter2",
		},
		{
			name: "form for another server, after a failed attempt",
			wiz:  wizardState{step: stepForm, addProfile: true, name: "server2", err: errors.New("server did not respond")},
			want: []string{"Name on this reader", "server2", "That did not work yet:", "server did not respond"},
		},
		{
			name: "testing",
			wiz:  wizardState{step: stepTesting, url: "https://nc.example"},
			want: []string{"Testing connection", "https://nc.example"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := drawWizardOn(tc.wiz)
			for _, want := range tc.want {
				if !c.drew(want) {
					t.Errorf("step did not draw %q; drew %q", want, c.texts)
				}
			}
			if tc.miss != "" && c.drew(tc.miss) {
				t.Errorf("step drew %q, which it should not; drew %q", tc.miss, c.texts)
			}
		})
	}
}

// The busy icon belongs to the one step that is waiting on the network:
// any other step raising it would leave the panel showing an hourglass
// over a screen the user is expected to act on.
func TestDrawWizardBusyOnlyWhileTesting(t *testing.T) {
	l := computeLayout(screenshotScreen)
	for _, step := range []wizardStep{stepWelcome, stepForm} {
		if _, busy := drawWizardOn(wizardState{step: step}); busy {
			t.Errorf("step %d asked for the busy icon", step)
		}
	}
	at, busy := drawWizard(newRecordCanvas(), l, wizardState{step: stepTesting, url: "https://nc.example"})
	if !busy {
		t.Fatal("the testing step did not ask for the busy icon")
	}
	if panel := (image.Rectangle{Max: l.screen}); !at.In(panel) {
		t.Errorf("busy icon at %v, outside the panel %v", at, panel)
	}
}

// The pointer handler finds a line by the same rectangles the drawing uses, so
// they must not reach into each other or into the buttons below.
func TestFormRowsAreSeparateTapTargets(t *testing.T) {
	for _, size := range []image.Point{screenshotScreen, {X: 758, Y: 1024}, {X: 1072, Y: 1448}, {X: 1404, Y: 1872}} {
		l := computeLayout(size)
		targets := []image.Rectangle{l.profileAction, l.backButton}
		for i := range (wizardState{addProfile: true}).formFields() {
			targets = append(targets, l.formRow(i))
		}
		for i, a := range targets {
			for _, b := range targets[i+1:] {
				if a.Overlaps(b) {
					t.Errorf("%v: %v overlaps %v", size, a, b)
				}
			}
		}
	}
}

func TestFormEntry(t *testing.T) {
	taken := func(name string) bool { return name == "home" }
	w := wizardState{step: stepForm, addProfile: true, name: "server2"}
	typed := func(f formField, text string) {
		w.field = f
		w.enter(text, taken)
	}

	if _, err := w.entered(); err == nil || !strings.Contains(err.Error(), "address is missing") {
		t.Errorf("empty form: err = %v", err)
	}
	typed(fieldURL, "library.lan:8083")
	if _, err := w.entered(); err == nil || !strings.Contains(err.Error(), "http://") {
		t.Errorf("address without a scheme: err = %v", err)
	}
	typed(fieldURL, " http://library.lan:8083 ")
	typed(fieldUser, "alice ")
	typed(fieldPass, " secret ")
	want := setupInput{Profile: "server2", Host: "http://library.lan:8083", User: "alice", Pass: " secret "}
	if in, err := w.entered(); err != nil || in != want {
		t.Errorf("got %+v, %v; want %+v", in, err, want)
	}

	// Closing the keyboard without an entry keeps what was there, and so
	// does a text no keyboard was opened for.
	typed(fieldUser, "")
	typed(fieldNone, "stray")
	typed(fieldName, "home")
	if w.err == nil || w.name != "server2" {
		t.Errorf("a name in use: name %q, err %v", w.name, w.err)
	}
	if in, _ := w.entered(); in != want {
		t.Errorf("the form changed: %+v, want %+v", in, want)
	}
	typed(fieldName, "nas")
	if w.err != nil || w.name != "nas" || w.field != fieldNone {
		t.Errorf("after a free name: %+v", w)
	}
}

func TestKeyboardForShowsTheExpectedAddress(t *testing.T) {
	if got := (wizardState{backend: BackendWebDAV}).keyboardFor(fieldURL).title; !strings.Contains(got, "remote.php") {
		t.Errorf("WebDAV address hint = %q", got)
	}
	if got := (wizardState{}).keyboardFor(fieldURL).title; !strings.Contains(got, "8083") {
		t.Errorf("OPDS address hint = %q", got)
	}
}

// Every line is placed by a hard-coded offset against the face it is
// drawn in, so a step that fills in one line too many silently stacks
// two of them. There is no device in CI, so the geometry is asserted
// directly, as on the main screen.
func TestDrawWizardLinesDoNotOverlap(t *testing.T) {
	long := "https://library.example.com:8083/opds/a-rather-long-path-that-gets-cut"
	for name, wiz := range map[string]wizardState{
		"welcome":             {step: stepWelcome},
		"welcome, long error": {step: stepWelcome, err: errors.New(strings.Repeat("a rather long reason ", 20))},
		"form":                {step: stepForm, url: long, user: "alice", pass: "x"},
		"form, long error":    {step: stepForm, addProfile: true, name: "server2", url: long, user: "alice", pass: "x", err: errors.New(strings.Repeat("a rather long reason ", 20))},
		"testing":             {step: stepTesting, url: long},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := drawWizardOn(wiz)
			if a, b, ok := c.overlappingText(); ok {
				t.Errorf("%q at %v overlaps %q at %v", a.s, a.r, b.s, b.r)
			}
		})
	}
}
