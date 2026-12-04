package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/hubloo/colony/internal/colonyfile"
)

// The ports the services of the workspaces are published on, on the loopback of the Mac alone:
// macOS lets any program reach the loopback, while the addresses an engine of containers gives
// are of the local network, which a program macOS has not allowed (a test just built, run by the
// service) cannot reach.
const (
	FirstPublished = 30000
	LastPublished  = 39999
)

// ErrNoPort is returned when every port of the range is taken.
var ErrNoPort = errors.New("NO_PORT_LEFT")

// Loopback is the address the services are reached at.
const Loopback = "127.0.0.1"

// portsFile keeps the port each service of a workspace is published on, so that it never changes.
const portsFile = "ports.json"

// mailpitAPI is the port of the API of Mailpit, which Release reaches to delete mails.
const mailpitAPI = 8025

func publishedKey(service string, port int) string { return service + ":" + strconv.Itoa(port) }

// containerPorts are the ports of a service the Mac reaches: its own, and the API of Mailpit.
func containerPorts(s colonyfile.Service) []int {
	port := Port(s)
	if port == 0 {
		return nil
	}
	ports := []int{port}
	if s.Type == SMTP {
		ports = append(ports, mailpitAPI)
	}
	return ports
}

func readPorts(path string) (map[string]int, error) {
	ports := map[string]int{}
	data, err := os.ReadFile(path) //nolint:gosec // a file of the root
	if errors.Is(err, os.ErrNotExist) {
		return ports, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ports: %w", err)
	}
	if err := json.Unmarshal(data, &ports); err != nil {
		return nil, fmt.Errorf("ports %s: %w", path, err)
	}
	return ports, nil
}

// publish gives each port of the services of a workspace its port on the loopback: the one it
// has, or the first of the range no workspace of the Mac holds and nothing listens on.
func (s *workspaces) publish(workspace string, declared map[string]Declared) (map[string]int, error) {
	folder, err := s.Folder(workspace)
	if err != nil {
		return nil, err
	}
	s.portsMu.Lock()
	defer s.portsMu.Unlock()
	path := filepath.Join(folder, portsFile)
	ports, err := readPorts(path)
	if err != nil {
		return nil, err
	}
	used := map[int]bool{}
	others, _ := filepath.Glob(filepath.Join(s.paths.Workspaces(), "*", portsFile))
	for _, other := range others {
		held, err := readPorts(other)
		if err != nil {
			return nil, err
		}
		for _, p := range held {
			used[p] = true
		}
	}
	changed := false
	next := FirstPublished
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		for _, port := range containerPorts(declared[name].Service) {
			key := publishedKey(name, port)
			if _, ok := ports[key]; ok {
				continue
			}
			for next <= LastPublished && (used[next] || !free(next)) {
				next++
			}
			if next > LastPublished {
				return nil, fmt.Errorf("%w: %d to %d", ErrNoPort, FirstPublished, LastPublished)
			}
			ports[key], used[next], changed = next, true, true
		}
	}
	if changed {
		data, err := json.MarshalIndent(ports, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("ports: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("ports: %w", err)
		}
		if err := writeFile(path, data, 0o600); err != nil {
			return nil, fmt.Errorf("ports: %w", err)
		}
	}
	return ports, nil
}

// free says whether nothing listens on a port of the loopback.
func free(port int) bool {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort(Loopback, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// Address is where the Mac reaches a port of a service of a workspace: on the loopback, at the
// port it is published on.
func (s *workspaces) Address(workspace, service string, port int) (string, error) {
	folder, err := s.Folder(workspace)
	if err != nil {
		return "", err
	}
	s.portsMu.Lock()
	defer s.portsMu.Unlock()
	ports, err := readPorts(filepath.Join(folder, portsFile))
	if err != nil {
		return "", err
	}
	published, ok := ports[publishedKey(service, port)]
	if !ok {
		return "", fmt.Errorf("%w: %s of %s is not published", ErrNotOnMain, service, workspace)
	}
	return net.JoinHostPort(Loopback, strconv.Itoa(published)), nil
}
