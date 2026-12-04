// Package files keeps the devices of the Mac in a file of the root of Colony (colony/devices.json),
// written whole and at once.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hubloo/colony/internal/device"
)

type state struct {
	Devices []device.Device `json:"devices"`
}

type files struct {
	path string
}

// New is the registry of the devices kept at path, which only its owner reads.
func New(path string) device.Registry {
	return &files{path: path}
}

// Load reads the devices; none when the file is not there yet.
func (f *files) Load(context.Context) ([]device.Device, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("devices: %w", err)
	}
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("devices: %s: %w", f.path, err)
	}
	return s.Devices, nil
}

// Save writes the devices into a file beside, then puts it in place of the one before.
func (f *files) Save(_ context.Context, devices []device.Device) error {
	data, err := json.MarshalIndent(state{Devices: devices}, "", "  ")
	if err != nil {
		return fmt.Errorf("devices: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return fmt.Errorf("devices: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("devices: %w", err)
	}
	_, err = tmp.Write(append(data, '\n'))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), f.path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("devices: %w", err)
	}
	return nil
}
