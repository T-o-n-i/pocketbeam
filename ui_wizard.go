// Drawing for the first-run wizard. It paints from a snapshot of the
// wizard state, so every step renders the same on the device and into an
// image on a build machine; the keyboard, the connection probe and the
// step transitions live in ui_wizard_arm.go.

package main

import (
	"errors"
	"image"
	"strings"
)

// drawWizard paints the step wiz is on. wizardState is the view: it is
// already a plain snapshot of what the user has entered, so a second
// struct would only copy it field by field.
//
// It reports where the panel's busy icon belongs while the connection is
// being probed, because raising it is the panel's job and has to be
// tracked by the caller that takes it down again.
func drawWizard(c Canvas, l layout, wiz wizardState) (busyAt image.Point, busy bool) {
	title := l.font(c, 54, true)
	body := l.font(c, 32, false)

	switch wiz.step {
	case stepWelcome:
		strong := l.font(c, 32, true)
		btnFont := l.font(c, 44, true)
		c.SetFont(title, black)
		c.Text(image.Point{X: l.margin, Y: l.sy(200)}, "Set up your server")
		c.SetFont(body, darkGray)
		c.Text(image.Point{X: l.margin, Y: l.sy(270)}, "The easy way is on a computer:")
		l.drawHairline(c, l.margin, l.screen.X-l.margin, l.sy(330))

		c.SetFont(body, black)
		c.Text(image.Point{X: l.margin, Y: l.sy(380)}, "1.  Connect the reader to the computer by USB.")
		c.Text(image.Point{X: l.margin, Y: l.sy(440)}, "2.  Open this file at the top of the reader's drive:")
		c.SetFont(strong, black)
		c.Text(image.Point{X: l.margin + l.sy(50), Y: l.sy(500)}, setupFileName)
		c.SetFont(body, black)
		c.Text(image.Point{X: l.margin, Y: l.sy(560)}, "3.  Fill in your server and save the file.")
		c.Text(image.Point{X: l.margin, Y: l.sy(620)}, "4.  Eject the reader and open pocketbeam again.")

		if wiz.err != nil {
			c.SetFont(strong, black)
			c.Text(image.Point{X: l.margin, Y: l.sy(740)}, "That did not work yet:")
			c.SetFont(body, black)
			l.drawWrapped(c, l.sy(800), wiz.err.Error())
		}

		c.Rect(l.profileUpperAction, black)
		c.Rect(l.profileUpperAction.Inset(2), black)
		drawCenteredText(c, btnFont, l.profileUpperAction, "The file is filled in")
		c.Rect(l.profileAction, black)
		drawCenteredText(c, btnFont, l.profileAction, "Type it in here instead")
		leave := "Back"
		if wiz.returnTo == screenFirstRun {
			leave = "Quit"
		}
		c.Rect(l.backButton, black)
		drawCenteredText(c, btnFont, l.backButton, leave)

	case stepForm:
		strong := l.font(c, 32, true)
		c.SetFont(title, black)
		c.Text(image.Point{X: l.margin, Y: l.sy(150)}, "Your server")
		c.SetFont(body, darkGray)
		c.Text(image.Point{X: l.margin, Y: l.sy(220)}, "Tap a line to fill it in.")

		rowTitleFont := l.font(c, 36, true)
		rowSubFont := l.font(c, 28, false)
		fields := wiz.formFields()
		for i, f := range fields {
			label, value := wiz.formRow(f)
			l.drawListRow(c, rowTitleFont, rowSubFont, l.formRow(i), label, value, true)
		}
		end := l.formRow(len(fields)).Min.Y
		l.drawHairline(c, l.margin, l.screen.X-l.margin, end)

		if wiz.err != nil {
			c.SetFont(strong, black)
			c.Text(image.Point{X: l.margin, Y: end + l.sy(30)}, "That did not work yet:")
			c.SetFont(body, black)
			l.drawWrapped(c, end+l.sy(90), wiz.err.Error())
		}

		btnFont := l.font(c, 44, true)
		c.Rect(l.profileAction, black)
		c.Rect(l.profileAction.Inset(2), black)
		drawCenteredText(c, btnFont, l.profileAction, "Connect")
		c.Rect(l.backButton, black)
		drawCenteredText(c, btnFont, l.backButton, "Back")

	case stepTesting:
		c.SetFont(title, black)
		c.Text(image.Point{X: l.margin, Y: l.sy(300)}, "Testing connection")
		c.SetFont(body, darkGray)
		c.Text(image.Point{X: l.margin, Y: l.sy(370)}, truncate(wiz.url, 55))
		return image.Point{X: l.margin, Y: l.sy(480)}, true

	}
	return image.Point{}, false
}

// drawWrapped writes s in the active face over at most three lines, from y
// down, so a message that says what to do is not cut off before the end.
func (l layout) drawWrapped(c Canvas, y int, s string) {
	const lines, chars = 3, 56
	for i, line := range wrapText(s, chars, lines) {
		c.Text(image.Point{X: l.margin, Y: y + i*l.sy(50)}, line)
	}
}

// formField is one line of the form for entering a server on the device.
type formField int

const (
	fieldNone formField = iota
	fieldName
	fieldBackend
	fieldURL
	fieldUser
	fieldPass
)

// formFields lists the lines in the order they are shown. Only an additional
// profile has a name to choose.
func (w wizardState) formFields() []formField {
	fields := []formField{fieldBackend, fieldURL, fieldUser, fieldPass}
	if w.addProfile {
		fields = append([]formField{fieldName}, fields...)
	}
	return fields
}

// formRow returns what the line for f says. The password is never echoed.
func (w wizardState) formRow(f formField) (label, value string) {
	switch f {
	case fieldName:
		label, value = "Name on this reader", w.name
	case fieldBackend:
		if w.backend == BackendWebDAV {
			return "Server type", "WebDAV / Nextcloud (tap to change)"
		}
		return "Server type", "Calibre-Web / OPDS (tap to change)"
	case fieldURL:
		label, value = "Server address", w.url
	case fieldUser:
		label, value = "User name", w.user
	case fieldPass:
		label = "Password"
		if w.pass != "" {
			value = "Entered"
		}
	}
	if value == "" {
		value = "Not filled in"
	}
	return label, value
}

// keyboardFor describes the keyboard for f. Its title is where the expected
// format of an address can be shown.
func (w wizardState) keyboardFor(f formField) keyboardRequest {
	switch f {
	case fieldName:
		return keyboardRequest{title: "Name", maxLen: 40}
	case fieldURL:
		if w.backend == BackendWebDAV {
			return keyboardRequest{title: "https://nc.example.com/remote.php/dav/files/alice", maxLen: 512}
		}
		return keyboardRequest{title: "https://library.example.com:8083", maxLen: 512}
	case fieldUser:
		return keyboardRequest{title: "User name", maxLen: 128}
	}
	return keyboardRequest{title: "Password", maxLen: 128}
}

// enter takes over the text of the keyboard opened for w.field. An empty
// text means the keyboard was closed without an entry and changes nothing.
// taken reports whether a profile name is in use.
func (w *wizardState) enter(text string, taken func(string) bool) {
	f := w.field
	w.field = fieldNone
	if f != fieldPass {
		text = strings.TrimSpace(text)
	}
	if text == "" {
		return
	}
	w.err = nil
	switch f {
	case fieldName:
		name := sanitizeProfileName(text)
		switch {
		case name == "":
			w.err = errors.New("This name cannot be used.")
		case taken(name):
			// Reusing a name would make SaveConfig overwrite that
			// profile's section with a library derived without it,
			// orphaning the books it already downloaded.
			w.err = errors.New("There already is a server with this name.")
		default:
			w.name = name
		}
	case fieldURL:
		w.url = text
	case fieldUser:
		w.user = text
	case fieldPass:
		w.pass = text
	}
}

// entered returns the filled-in form, or what is still missing in it.
func (w wizardState) entered() (setupInput, error) {
	in := setupInput{Profile: w.name, Backend: w.backend, Host: w.url, User: w.user, Pass: w.pass}
	if in.Host == "" {
		return in, errors.New("The server address is missing.")
	}
	return in, in.check()
}

// formRow is the i-th line of the form. The pointer handler and the drawing
// both go through it.
func (l layout) formRow(i int) image.Rectangle {
	top := l.sy(290) + i*l.rowH()
	return image.Rect(l.margin, top, l.screen.X-l.margin, top+l.rowH())
}
