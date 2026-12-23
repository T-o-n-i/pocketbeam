// Server setup: from the form in setupfile.go or typed in on the device
// (profile name, backend choice, URL / user / password), followed by the
// connection probe that writes the config. The wizard's state lives in
// appState (the probe runs on its own goroutine); the drawing is in
// ui_wizard.go.

package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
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
	case stepForm:
		if e.Key == ink.KeyOk {
			a.startProbe()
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
	case stepForm:
		switch {
		case e.Point.In(a.layout.profileAction):
			a.startProbe()
			return true
		case e.Point.In(a.layout.backButton):
			a.leaveWizard()
			return true
		}
		for i, f := range wiz.formFields() {
			if e.Point.In(a.layout.formRow(i)) {
				a.editField(f)
				return true
			}
		}
	}
	return false
}

// editField answers a tap on a line of the form. One keyboard at a time, and
// only ever after a tap: a keyboard opened as a follow-up to another one does
// not reliably appear.
func (a *app) editField(f formField) {
	if f == fieldBackend {
		a.UpdateWizard(func(w *wizardState) {
			if w.backend == BackendWebDAV {
				w.backend = BackendOPDS
			} else {
				w.backend = BackendWebDAV
			}
		})
		ink.Repaint()
		return
	}
	if a.askText(a.Wizard().keyboardFor(f)) {
		a.UpdateWizard(func(w *wizardState) { w.field = f })
	}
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

// startTyping shows the form for entering the server on the device, filled in
// with what is known about the server being edited.
func (a *app) startTyping() {
	cur := resolveProfileForProbe(a.cfgPath, a.Config(), a.Wizard().addProfile)
	a.UpdateWizard(func(w *wizardState) {
		w.step, w.err, w.field = stepForm, nil, fieldNone
		w.backend, w.url, w.user, w.pass = BackendOPDS, "", "", ""
		if w.addProfile {
			w.name = freeProfileName(a.cfgPath)
		}
		if cur != nil {
			w.url, w.user, w.pass = cur.Host, cur.User, cur.Pass
			if cur.Backend != "" {
				w.backend = cur.Backend
			}
		}
	})
	ink.Repaint()
}

// leaveWizard answers Back: from the form to the first setup screen, from
// there to the screen the wizard was opened from, or out of the app when no
// server is set up yet.
func (a *app) leaveWizard() {
	a.keyboard.cancel()
	if w := a.Wizard(); w.step == stepForm {
		a.UpdateWizard(func(w *wizardState) {
			*w = wizardState{addProfile: w.addProfile, returnTo: w.returnTo}
		})
		ink.Repaint()
		return
	}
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

// askText opens the on-screen keyboard shortly, unless one is already on its
// way; see keyboardQueue.
func (a *app) askText(r keyboardRequest) bool {
	if !a.keyboard.ask(r) {
		return false
	}
	time.AfterFunc(keyboardDelay, func() {
		a.keyboard.release()
		ink.Repaint()
	})
	return true
}

// onKeyboardInput receives the text when the keyboard closes.
func (a *app) onKeyboardInput(text string) {
	a.UpdateWizard(func(w *wizardState) {
		w.enter(text, func(name string) bool { return profileNameTaken(a.cfgPath, name) })
	})
	ink.Repaint()
}

// startProbe tries out the details typed in on the device.
func (a *app) startProbe() {
	a.keyboard.cancel()
	in, err := a.Wizard().entered()
	if err != nil {
		a.failWizard(stepForm, err)
		return
	}
	a.UpdateWizard(func(w *wizardState) {
		w.step, w.err, w.field = stepTesting, nil, fieldNone
	})
	ink.Repaint()
	go a.runProbe(in, a.Wizard().addProfile)
}

// runProbe runs on its own goroutine, on the form as it was when the user
// tapped Connect. Resolving the profile being edited (and merging it) lives
// in config.go, where amd64 tests can reach it.
func (a *app) runProbe(in setupInput, addProfile bool) {
	cur := resolveProfileForProbe(a.cfgPath, a.Config(), addProfile)
	if cur == nil && in.Profile == "" {
		in.Profile = firstProfileName
	}
	if err := a.applySetup(cur, in); err != nil {
		a.failWizard(stepForm, err)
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
