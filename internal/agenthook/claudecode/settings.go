package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/agenthook"
)

// file returns the settings.json of a scope: ~/.claude/settings.json for the user, and
// .claude/settings.json at the root of the project.
func (c *claudeCode) file(scope agenthook.Scope) (string, error) {
	switch scope {
	case agenthook.ScopeUser:
		return filepath.Join(c.folders.Home, ".claude", "settings.json"), nil
	case agenthook.ScopeProject:
		return filepath.Join(c.folders.Project, ".claude", "settings.json"), nil
	default:
		return "", agenthook.ErrUnknownScope
	}
}

// settings are the settings of Claude Code in a file, and the hooks of its PreToolUse.
type settings struct {
	// file is the settings.json of the scope, and path where it lives: the same, or the file it
	// links to.
	file  string
	path  string
	mode  fs.FileMode
	all   object
	hooks object
	// groups are the matchers of PreToolUse, each with its handlers.
	groups []json.RawMessage
}

func (c *claudeCode) Install(_ context.Context, scope agenthook.Scope) (agenthook.Change, error) {
	s, err := c.read(scope)
	if err != nil {
		return agenthook.Change{}, err
	}
	change := agenthook.Change{File: s.file}
	for _, raw := range s.groups {
		if group, ok := asObject(raw); ok && slices.ContainsFunc(handlers(group), ours) {
			return change, nil
		}
	}
	group := object{}
	if err := group.setValue("matcher", tool); err != nil {
		return change, err
	}
	handler := object{}
	for _, field := range []struct {
		key   string
		value any
	}{{"type", "command"}, {"command", agenthook.HookCommand(name)}, {"timeout", timeout}} {
		if err := handler.setValue(field.key, field.value); err != nil {
			return change, err
		}
	}
	if err := group.setValue("hooks", []object{handler}); err != nil {
		return change, err
	}
	data, err := marshal(group)
	if err != nil {
		return change, err
	}
	s.groups = append(s.groups, data)
	if err := s.write(); err != nil {
		return change, err
	}
	change.Changed = true
	return change, nil
}

func (c *claudeCode) Uninstall(_ context.Context, scope agenthook.Scope) (agenthook.Change, error) {
	s, err := c.read(scope)
	if err != nil {
		return agenthook.Change{}, err
	}
	change := agenthook.Change{File: s.file}
	kept := make([]json.RawMessage, 0, len(s.groups))
	for _, raw := range s.groups {
		group, ok := asObject(raw)
		if !ok {
			kept = append(kept, raw)
			continue
		}
		all := handlers(group)
		others := make([]object, 0, len(all))
		for _, h := range all {
			if !ours(h) {
				others = append(others, h)
			}
		}
		if len(others) == len(all) {
			kept = append(kept, raw)
			continue
		}
		change.Changed = true
		if len(others) == 0 {
			continue
		}
		if err := group.setValue("hooks", others); err != nil {
			return change, err
		}
		data, err := marshal(group)
		if err != nil {
			return change, err
		}
		kept = append(kept, data)
	}
	if !change.Changed {
		return change, nil
	}
	s.groups = kept
	return change, s.write()
}

// read reads the settings of a scope: none when the file does not exist.
func (c *claudeCode) read(scope agenthook.Scope) (*settings, error) {
	file, err := c.file(scope)
	if err != nil {
		return nil, err
	}
	s := &settings{file: file, path: file, all: object{}, hooks: object{}}
	// A settings.json linked from elsewhere (a repository of dotfiles) is written where it lives.
	if target, err := filepath.EvalSymlinks(file); err == nil {
		s.path = target
	}
	data, err := os.ReadFile(filepath.Clean(s.path))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	if info, err := os.Stat(s.path); err == nil {
		s.mode = info.Mode().Perm()
	}
	if strings.TrimSpace(string(data)) == "" {
		return s, nil
	}
	if err := json.Unmarshal(data, &s.all); err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	if raw, ok := s.all.get("hooks"); ok {
		if err := json.Unmarshal(raw, &s.hooks); err != nil {
			return nil, fmt.Errorf("read the hooks of %s: %w", file, err)
		}
	}
	if raw, ok := s.hooks.get(event); ok {
		if err := json.Unmarshal(raw, &s.groups); err != nil {
			return nil, fmt.Errorf("read the %s hooks of %s: %w", event, file, err)
		}
	}
	return s, nil
}

// write writes the settings back, replacing the file at once, and removes the hooks it emptied.
func (s *settings) write() error {
	if len(s.groups) == 0 {
		s.hooks.remove(event)
	} else if err := s.hooks.setValue(event, s.groups); err != nil {
		return err
	}
	if len(s.hooks) == 0 {
		s.all.remove("hooks")
	} else if err := s.all.setValue("hooks", s.hooks); err != nil {
		return err
	}
	data, err := indent(s.all)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".settings-*.json")
	if err != nil {
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	if s.mode != 0 {
		if err := tmp.Chmod(s.mode); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("write %s: %w", s.file, err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("write %s: %w", s.file, err)
	}
	return nil
}

// setValue sets a key to a value written as JSON.
func (o *object) setValue(key string, value any) error {
	data, err := marshal(value)
	if err != nil {
		return err
	}
	o.set(key, data)
	return nil
}

// asObject reads a JSON object; false when the value is not one, which is then kept as it is.
func asObject(raw json.RawMessage) (object, bool) {
	var o object
	if json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

// handlers returns the handlers of a group of hooks that are objects.
func handlers(group object) []object {
	raw, ok := group.get("hooks")
	if !ok {
		return nil
	}
	var all []json.RawMessage
	if json.Unmarshal(raw, &all) != nil {
		return nil
	}
	out := make([]object, 0, len(all))
	for _, h := range all {
		if o, ok := asObject(h); ok {
			out = append(out, o)
		}
	}
	return out
}
