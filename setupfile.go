// Setup through a text file: the app leaves a short form at the top of the
// reader's drive, the user fills it in on a computer, and the app takes it
// from there. Typing a server address and a password on an e-ink keyboard
// is slow and error-prone, and a Tailscale key is out of the question. The
// real config file is no place to send people either: it sits in a folder
// that Windows and macOS hide.

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// setupFileName is the form's name at the root of the reader's drive. It
// ends in .txt so a double click opens it in a text editor.
const setupFileName = "pocketbeam-setup.txt"

// firstProfileName names the profile of a fresh install, and with it the
// folder its books go to.
const firstProfileName = "pocketbeam"

// setupInput is what the form asks for.
type setupInput struct {
	Profile string
	Backend string
	Host    string
	User    string
	Pass    string
	AuthKey string // Tailscale; empty leaves the network settings alone
}

// setupTemplate renders the empty form. Only Profile and Backend are filled
// in from in: an empty host is what marks a form nobody has touched yet.
func setupTemplate(in setupInput) string {
	return `# pocketbeam setup
#
# Fill in the lines below, save this file, eject the reader and open
# pocketbeam. The app tests the connection, keeps the settings and deletes
# this file.

# Address of your book server, starting with http:// or https://
# Calibre-Web:  http://192.168.1.10:8083
# Nextcloud:    https://nc.example.com/remote.php/dav/files/alice
host =

user =
password =

# Kind of server: opds (Calibre-Web and other catalogs)
# or webdav (Nextcloud, Synology, ownCloud)
backend = ` + in.Backend + `

# Name of this server in the app. The books go to Books/<name>.
profile = ` + in.Profile + `

# Only if the server is reached through Tailscale: an auth key from the
# Tailscale admin console. Leave it empty otherwise.
tailscale_auth_key =
`
}

// parseSetup reads a filled-in form. Its errors are shown on the device.
func parseSetup(raw string) (setupInput, error) {
	var in setupInput
	if strings.HasPrefix(raw, "\xff\xfe") || strings.HasPrefix(raw, "\xfe\xff") {
		return in, errors.New("Save the setup file as plain text (UTF-8).")
	}
	raw = strings.TrimPrefix(raw, "\ufeff")
	for i, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return in, fmt.Errorf("Setup file, line %d: there is no \"=\" in it.", i+1)
		}
		key, val = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(val)
		switch key {
		case "host":
			in.Host = val
		case "user":
			in.User = val
		case "password":
			in.Pass = val
		case "backend":
			in.Backend = strings.ToLower(val)
		case "profile":
			in.Profile = sanitizeProfileName(val)
		case "tailscale_auth_key":
			in.AuthKey = val
		default:
			return in, fmt.Errorf("Setup file, line %d: unknown entry \"%s\".", i+1, truncate(key, 20))
		}
	}
	return in, nil
}

// check reports what still keeps the form from being used.
func (in setupInput) check() error {
	if in.Host == "" {
		return errors.New("The setup file has no server address yet (host).")
	}
	u, err := url.Parse(in.Host)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("The server address must start with http:// or https://")
	}
	if in.Backend != "" && in.Backend != BackendOPDS && in.Backend != BackendWebDAV {
		return errors.New("The backend must be opds or webdav.")
	}
	return nil
}

// readSetupFile returns the form's content once it can be used.
func readSetupFile(path string) (setupInput, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return setupInput{}, fmt.Errorf("There is no %s on the reader.", setupFileName)
	}
	if err != nil {
		return setupInput{}, fmt.Errorf("Could not read %s.", setupFileName)
	}
	in, err := parseSetup(string(raw))
	if err != nil {
		return in, err
	}
	return in, in.check()
}

// setupFileTouched reports whether a form is waiting that somebody has
// worked on, correctly or not. An app start picks such a form up by itself.
func setupFileTouched(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	in, err := parseSetup(string(raw))
	return err != nil || in.Host != "" || in.User != "" || in.Pass != "" || in.AuthKey != ""
}

// writeSetupTemplate puts an empty form at path. A form somebody has
// already worked on is left alone.
func writeSetupTemplate(path string, in setupInput) error {
	if setupFileTouched(path) {
		return nil
	}
	if in.Backend == "" {
		in.Backend = BackendOPDS
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(setupTemplate(in)); err != nil {
		f.Close()
		return err
	}
	return syncClose(f)
}

// removeUntouchedSetupFile tidies the form away when the user turns back
// without having used it.
func removeUntouchedSetupFile(path string) {
	if !setupFileTouched(path) {
		_ = os.Remove(path)
	}
}

// freeProfileName suggests a name for one more server.
func freeProfileName(cfgPath string) string {
	for n := 2; ; n++ {
		if name := fmt.Sprintf("server%d", n); !profileNameTaken(cfgPath, name) {
			return name
		}
	}
}

// profileForSetup returns the stored profile called name, or nil when the
// form describes a new one. session is the active profile, if the app has
// one open.
func profileForSetup(cfgPath string, session *Config, name string) (*Config, error) {
	active := resolveProfileForProbe(cfgPath, session, false)
	if active != nil && strings.EqualFold(active.Profile, name) {
		return active, nil
	}
	names, _, err := ListProfiles(cfgPath)
	if err != nil {
		return nil, nil // no readable config file, so nothing to update
	}
	for _, n := range names {
		if !strings.EqualFold(n, name) {
			continue
		}
		p, err := LoadProfileByName(cfgPath, n)
		if err != nil {
			// Treating it as new would give it a fresh folder and lose
			// track of the books it already has.
			return nil, fmt.Errorf("The profile \"%s\" in %s is damaged.", truncate(n, 20), filepath.Base(cfgPath))
		}
		// These two are shared by all profiles and get saved with each.
		p.CheckUpdates = true
		if active != nil {
			p.CheckUpdates, p.UpdateURL = active.CheckUpdates, active.UpdateURL
		}
		return p, nil
	}
	return nil, nil
}
