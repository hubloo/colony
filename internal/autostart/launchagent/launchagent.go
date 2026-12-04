// Package launchagent starts the service with the session of the user through a LaunchAgent: a
// property list in ~/Library/LaunchAgents, which launchd loads at each login. Nothing is loaded
// into launchd now: the service a client started keeps running, and the next session starts it.
package launchagent

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hubloo/colony/internal/autostart"
)

// Label names the service to launchd.
const Label = "io.github.hubloo.colony"

type agent struct {
	dir string
}

// New returns the Autostart of the user whose home folder is home.
func New(home string) autostart.Autostart {
	return &agent{dir: filepath.Join(home, "Library", "LaunchAgents")}
}

// ForUser returns the Autostart of the user that runs the process.
func ForUser() (autostart.Autostart, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home folder: %w", err)
	}
	return New(home), nil
}

func (a *agent) Where() string {
	return filepath.Join(a.dir, Label+".plist")
}

// Install writes the property list beside it first and then moves it in place, so that launchd
// never reads half of it.
func (a *agent) Install(_ context.Context, service autostart.Service) error {
	if err := service.Check(); err != nil {
		return err //nolint:wrapcheck // already says what is wrong
	}
	if err := os.MkdirAll(a.dir, 0o755); err != nil { //nolint:gosec // launchd reads the folder
		return fmt.Errorf("create %s: %w", a.dir, err)
	}
	tmp, err := os.CreateTemp(a.dir, "."+Label+"-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", a.Where(), err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(propertyList(service))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// launchd refuses a property list others may write; it holds no secret.
		err = os.Chmod(tmp.Name(), 0o644) //nolint:gosec // launchd reads it
	}
	if err == nil {
		err = os.Rename(tmp.Name(), a.Where())
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", a.Where(), err)
	}
	return nil
}

func (a *agent) Uninstall(context.Context) error {
	if err := os.Remove(a.Where()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", a.Where(), err)
	}
	return nil
}

func (a *agent) Installed(context.Context) (bool, error) {
	_, err := os.Stat(a.Where())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("look for %s: %w", a.Where(), err)
	}
	return true, nil
}

const header = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
`

// propertyList is the job of the service: `colony serve` on its root, at load, its output appended
// to its log. launchd does not keep it alive: a service refused because a client started one
// first would otherwise be started again and again, and a client starts the service when it does
// not run.
func propertyList(service autostart.Service) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	key(&b, 1, "Label")
	str(&b, 1, Label)
	key(&b, 1, "ProgramArguments")
	b.WriteString("\t<array>\n")
	str(&b, 2, service.Program)
	str(&b, 2, "serve")
	b.WriteString("\t</array>\n")
	key(&b, 1, "EnvironmentVariables")
	b.WriteString("\t<dict>\n")
	key(&b, 2, "COLONY_ROOT")
	str(&b, 2, service.Root)
	b.WriteString("\t</dict>\n")
	key(&b, 1, "WorkingDirectory")
	str(&b, 1, service.Root)
	key(&b, 1, "StandardOutPath")
	str(&b, 1, service.Log)
	key(&b, 1, "StandardErrorPath")
	str(&b, 1, service.Log)
	key(&b, 1, "RunAtLoad")
	b.WriteString("\t<true/>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func key(b *bytes.Buffer, depth int, name string) {
	element(b, depth, "key", name)
}

func str(b *bytes.Buffer, depth int, value string) {
	element(b, depth, "string", value)
}

func element(b *bytes.Buffer, depth int, name, text string) {
	for range depth {
		b.WriteByte('\t')
	}
	b.WriteString("<" + name + ">")
	// Writing to a bytes.Buffer never fails.
	_ = xml.EscapeText(b, []byte(text))
	b.WriteString("</" + name + ">\n")
}
