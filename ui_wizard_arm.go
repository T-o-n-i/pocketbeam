// Server setup: from the form in setupfile.go or typed in on the device
// (profile name, backend choice, URL / user / password), followed by the
// connection probe that writes the config. The wizard's state lives in
// appState (the probe runs on its own goroutine); the drawing is in
// ui_wizard.go.

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	ink "github.com/dennwc/inkview"
)

// keyboardDelay lets the event that asked for a keyboard play out before it
// opens: the previous keyboard closing, the finger leaving the panel, the
// repaint.
const keyboardDelay = 400 * time.Millisecond

func (a *app) wizardKey(e ink.KeyEvent) bool {
	switch a.Wizard().step {
	case stepWelcome:
		if e.Key == ink.KeyOk || e.Key == ink.KeyNext {
			a.startFileSetup()
			return true
		}
	case stepBackend:
		// Two options; OK defaults to OPDS (the more common setup), Next
		// jumps to WebDAV. Users can also tap the button they want.
		if e.Key == ink.KeyOk {
			a.pickBackend(BackendOPDS)
			return true
		}
		if e.Key == ink.KeyNext {
			a.pickBackend(BackendWebDAV)
			return true
		}
	case stepProfileName:
		if e.Key == ink.KeyOk {
			a.askText("new-profile-name", 40)
			return true
		}
	case stepError:
		if e.Key == ink.KeyOk || e.Key == ink.KeyNext {
			a.startURLEntry()
			return true
		}
	case stepURL, stepUser, stepPass:
		if e.Key == ink.KeyOk {
			a.reopenKeyboardForStep()
			return true
		}
	}
	return false
}

func (a *app) wizardPointer(e ink.PointerEvent) bool {
	wiz := a.Wizard()
	switch wiz.step {
	case stepWelcome:
		switch {
		case e.Point.In(a.layout.profileUpperAction):
			a.startFileSetup()
			return true
		case e.Point.In(a.layout.profileAction):
			a.startTyping()
			return true
		case e.Point.In(a.layout.backButton):
			a.leaveWizard()
			return true
		}
	case stepBackend:
		if e.Point.In(a.layout.wizardOPDSRow) {
			a.pickBackend(BackendOPDS)
			return true
		}
		if e.Point.In(a.layout.wizardWebDAVRow) {
			a.pickBackend(BackendWebDAV)
			return true
		}
	case stepProfileName:
		a.askText("new-profile-name", 40)
		return true
	case stepError:
		a.startURLEntry()
		return true
	case stepURL, stepUser, stepPass:
		a.reopenKeyboardForStep()
		return true
	}
	return false
}

// pickBackend records the chosen backend on the wizard state and advances
// to the URL entry step. OPDS suggests a Calibre-Web URL; WebDAV suggests
// a Nextcloud-style URL to nudge the user into the right format.
func (a *app) pickBackend(b string) {
	a.UpdateWizard(func(w *wizardState) { w.backend = b })
	a.startURLEntry()
}

// setupPath is where the setup form lies: the top of the drive the reader
// shows on a computer.
func setupPath() string { return filepath.Join(ink.FlashDir, setupFileName) }

// openSetup shows the first setup screen for w and puts the form it talks
// about on the drive.
func (a *app) openSetup(w wizardState) {
	w.step = stepWelcome
	form := setupInput{Profile: firstProfileName}
	if w.addProfile {
		form.Profile = freeProfileName(a.cfgPath)
	} else if cur := resolveProfileForProbe(a.cfgPath, a.Config(), false); cur != nil {
		form.Profile, form.Backend = cur.Profile, cur.Backend
	}
	if err := writeSetupTemplate(setupPath(), form); err != nil {
		log.Printf("setup file: %v", err)
		w.err = errors.New("Could not create the setup file on the reader.")
	}
	a.UpdateWizard(func(cur *wizardState) { *cur = w })
	a.SetScreen(screenFirstRun)
	ink.Repaint()
}

// startTyping moves on to entering the server on the device. A profile
// being edited keeps its name and backend, so only a new one is asked.
func (a *app) startTyping() {
	w := a.Wizard()
	switch {
	case w.addProfile:
		a.setWizardStep(stepProfileName)
		ink.Repaint()
		a.askText("new-profile-name", 40)
	case w.returnTo == screenSettings:
		a.startURLEntry()
	default:
		a.setWizardStep(stepBackend)
		ink.Repaint()
	}
}

// leaveWizard answers Back: to the screen the wizard was opened from, or
// out of the app when no server is set up yet.
func (a *app) leaveWizard() {
	a.keyboard.cancel()
	to, ok := backTarget(screenFirstRun, a.Wizard())
	if !ok {
		ink.Exit()
		return
	}
	removeUntouchedSetupFile(setupPath())
	// Discard the half-entered server details, so the next visit starts
	// clean and the password typed for an abandoned attempt does not
	// linger.
	a.UpdateWizard(func(w *wizardState) { *w = wizardState{} })
	a.SetScreen(to)
	ink.Repaint()
}

// askText opens the on-screen keyboard shortly; see keyboardQueue.
func (a *app) askText(title string, maxLen int) {
	if !a.keyboard.ask(keyboardRequest{title: title, maxLen: maxLen}) {
		return
	}
	time.AfterFunc(keyboardDelay, func() {
		a.keyboard.release()
		ink.Repaint()
	})
}

// setWizardStep advances the wizard without changing anything else.
func (a *app) setWizardStep(step wizardStep) {
	a.UpdateWizard(func(w *wizardState) { w.step = step })
}

// reopenKeyboardForStep pops the right keyboard for the current wizard step.
// For a user who closed it, or on whose device it did not appear.
func (a *app) reopenKeyboardForStep() {
	switch a.Wizard().step {
	case stepURL:
		a.askText(a.urlHint(), 512)
	case stepUser:
		a.askText("Username", 128)
	case stepPass:
		a.askText("Password", 128)
	}
}

func (a *app) startURLEntry() {
	a.UpdateWizard(func(w *wizardState) {
		w.step = stepURL
		w.err = nil
	})
	ink.Repaint()
	a.askText(a.urlHint(), 512)
}

func (a *app) urlHint() string {
	if a.Wizard().backend == BackendWebDAV {
		return "https://nc.example.com/remote.php/dav/files/alice"
	}
	return "https://library.example.com:8083"
}

// onKeyboardInput routes based on current wizard step.
func (a *app) onKeyboardInput(text string) {
	switch a.Wizard().step {
	case stepProfileName:
		name := sanitizeProfileName(text)
		if name == "" {
			a.askText("new-profile-name", 40)
			return
		}
		if profileNameTaken(a.cfgPath, name) {
			// Reusing a name would make SaveConfig overwrite that
			// profile's section with a library derived without it,
			// orphaning the books it already downloaded.
			a.UpdateWizard(func(w *wizardState) { w.err = fmt.Errorf("profile %q already exists", name) })
			ink.Repaint()
			a.askText("new-profile-name", 40)
			return
		}
		a.UpdateWizard(func(w *wizardState) {
			w.name = name
			w.err = nil
			w.step = stepBackend
		})
		ink.Repaint()
	case stepURL:
		text = strings.TrimSpace(text)
		if text == "" {
			// The keyboard was closed without an entry; the screen offers
			// to open it again.
			ink.Repaint()
			return
		}
		a.UpdateWizard(func(w *wizardState) {
			w.url = text
			w.step = stepUser
		})
		ink.Repaint()
		a.askText("Username", 128)
	case stepUser:
		a.UpdateWizard(func(w *wizardState) {
			w.user = strings.TrimSpace(text)
			w.step = stepPass
		})
		ink.Repaint()
		a.askText("Password", 128)
	case stepPass:
		a.UpdateWizard(func(w *wizardState) {
			w.pass = text
			w.step = stepTesting
		})
		ink.Repaint()
		go a.runProbe()
	}
}

// runProbe tries out the details typed in on the device. It runs on its own
// goroutine, so it reads them as one snapshot. The config to be written is
// assembled before the probe so the probe tests exactly the backend and
// credentials that get saved; resolving the profile being edited (and
// merging it) lives in config.go, where amd64 tests can reach it.
func (a *app) runProbe() {
	in := a.Wizard()
	cur := resolveProfileForProbe(a.cfgPath, a.Config(), in.addProfile)
	name := in.name
	if cur == nil && name == "" {
		name = firstProfileName
	}
	err := a.applySetup(cur, setupInput{
		Profile: name,
		Backend: in.backend,
		Host:    in.url,
		User:    in.user,
		Pass:    in.pass,
	})
	if err != nil {
		a.failWizard(stepError, err)
	}
}

// startFileSetup tries out the setup form.
func (a *app) startFileSetup() {
	a.UpdateWizard(func(w *wizardState) {
		w.step = stepTesting
		w.err = nil
		w.url = ""
	})
	ink.Repaint()
	go a.runFileSetup()
}

func (a *app) runFileSetup() {
	in, err := readSetupFile(setupPath())
	if err == nil {
		if in.Profile == "" {
			in.Profile = firstProfileName
		}
		a.UpdateWizard(func(w *wizardState) { w.url = in.Host })
		ink.Repaint()
		var cur *Config
		if cur, err = profileForSetup(a.cfgPath, a.Config(), in.Profile); err == nil {
			err = a.applySetup(cur, in)
		}
	}
	if err != nil {
		a.failWizard(stepWelcome, err)
	}
}

// applySetup tests the connection to a server and, if that works, saves it
// and makes it the active one. cur is the stored profile being changed, or
// nil for a new one.
func (a *app) applySetup(cur *Config, in setupInput) error {
	if cur != nil {
		in.Profile = cur.Profile
	}
	cfg := profileAfterProbe(a.cfgPath, cur, probeInput{
		Profile:  in.Profile,
		Backend:  in.Backend,
		Host:     in.Host,
		User:     in.User,
		Pass:     in.Pass,
		BooksDir: filepath.Join(ink.FlashDir, "Books"),
		StateDB:  filepath.Join(ink.ConfigPath, "pocketbeam.db"),
	})
	undoTailnet := func() {}
	if in.AuthKey != "" {
		undoTailnet = joinWithKey(in.AuthKey, a.cfgPath)
	}
	if err := a.probe(cfg); err != nil {
		undoTailnet()
		return err
	}
	if err := SaveConfig(a.cfgPath, cfg); err != nil {
		return err
	}
	// SaveConfig writes the section but only sets `active` when the file
	// has none, so the marker can still point at another profile: the one
	// the user is adding from Settings, or the broken section that dropped
	// the app into the wizard in the first place. Whatever was just set up
	// is what the user wants, so make it the working profile.
	if err := SetActiveProfile(a.cfgPath, cfg.Profile); err != nil {
		return err
	}
	if in.AuthKey != "" {
		if err := EnableTailscale(a.cfgPath); err != nil {
			return err
		}
	}
	client, err := NewClient(cfg.Host, cfg.User, cfg.Pass)
	if err != nil {
		return err
	}
	store, err := OpenStore(cfg.StateDB)
	if err != nil {
		return err
	}
	// The settings are safe now, so the form with the password in it goes.
	if err := os.Remove(setupPath()); err != nil && !os.IsNotExist(err) {
		log.Printf("remove setup file: %v", err)
	}
	// SetSession closes the store handle it replaces (settings -> edit).
	a.SetSession(cfg, client, store)
	a.refreshMainStats()
	a.SetScreen(screenMain)
	// Clear the entered credentials only once the main screen is the
	// target, so a repaint landing in between never draws a blank wizard.
	a.UpdateWizard(func(w *wizardState) { *w = wizardState{} })
	ink.Repaint()
	return nil
}

// probe checks that cfg's server answers and takes the credentials.
func (a *app) probe(cfg *Config) error {
	if err := a.wakeNetwork(context.Background()); err != nil {
		return err
	}
	if cfg.Backend == BackendWebDAV {
		// The root is probed rather than cfg.Path: the credentials are
		// what is under test, and a profile scoped to a sub-directory
		// should still be reachable from the top.
		return ProbeWebDAV(context.Background(), cfg.Host, cfg.User, cfg.Pass, "/")
	}
	return ProbeCWA(context.Background(), cfg.Host, cfg.User, cfg.Pass)
}

// failWizard shows step with err on it. Both fields move together so the
// screen can never draw the previous attempt's message.
func (a *app) failWizard(step wizardStep, err error) {
	a.UpdateWizard(func(w *wizardState) {
		w.err = err
		w.step = step
	})
	ink.Repaint()
}
