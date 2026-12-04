package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hubloo/colony/internal/colonyfile"
)

// natsFolder holds the configuration of a NATS service of a workspace: nats.conf, the accounts of
// its environments (accounts.conf) and their passwords (accounts.json).
func (s *workspaces) natsFolder(workspace, service string) (string, error) {
	if err := checkService(service); err != nil {
		return "", err
	}
	folder, err := s.Folder(workspace)
	if err != nil {
		return "", err
	}
	return inside(folder, "nats", service)
}

// natsConfig writes the configuration of a NATS service: JetStream on, within its memory, and the
// accounts of the environments included.
func (s *workspaces) natsConfig(workspace, service string, svc colonyfile.Service) error {
	s.natsMu.Lock()
	defer s.natsMu.Unlock()
	folder, err := s.natsFolder(workspace, service)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(folder, 0o755); err != nil { //nolint:gosec // the container reads it
		return fmt.Errorf("nats config: %w", err)
	}
	conf := fmt.Sprintf(`port: 4222
http_port: 8222
jetstream { store_dir: /data, max_memory_store: %dM, max_file_store: 20G }
include ./accounts.conf
`, int64(svc.Memory)/2>>20)
	if err := writeFile(filepath.Join(folder, "nats.conf"), []byte(conf), 0o644); err != nil {
		return fmt.Errorf("nats config: %w", err)
	}
	if _, err := os.Stat(filepath.Join(folder, "accounts.conf")); err == nil {
		return nil
	}
	return s.writeAccounts(workspace, service, map[string]string{})
}

func (s *workspaces) readAccounts(workspace, service string) (map[string]string, error) {
	folder, err := s.natsFolder(workspace, service)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(folder, "accounts.json")) //nolint:gosec // a file of the root
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("nats accounts: %w", err)
	}
	accounts := map[string]string{}
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, fmt.Errorf("nats accounts: %w", err)
	}
	return accounts, nil
}

// writeAccounts writes the account of each environment, with its user and its JetStream limits,
// and the system account.
func (s *workspaces) writeAccounts(workspace, service string, accounts map[string]string) error {
	folder, err := s.natsFolder(workspace, service)
	if err != nil {
		return err
	}
	data, _ := json.Marshal(accounts)
	if err := writeFile(filepath.Join(folder, "accounts.json"), data, 0o600); err != nil {
		return fmt.Errorf("nats accounts: %w", err)
	}
	var b strings.Builder
	b.WriteString("system_account: SYS\naccounts {\n  SYS: { users: [ { user: sys, password: \"" + randomHex() + "\" } ] }\n")
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		_, _ = fmt.Fprintf(&b, "  %s: { jetstream: { max_mem: 64M, max_file: 2G }, users: [ { user: %s, password: %q } ] }\n",
			name, name, accounts[name])
	}
	b.WriteString("}\n")
	if err := writeFile(filepath.Join(folder, "accounts.conf"), []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("nats accounts: %w", err)
	}
	return nil
}

func randomHex() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Account is the name of the NATS account and user of an environment.
func Account(env string) string {
	return derived("", env, unsafeName, "_")
}

// account gives an environment its NATS account, and returns its password. The files change under
// natsMu; NATS reads them again once it is released.
func (s *workspaces) account(ctx context.Context, workspace string, e Environment, p Part) (string, error) {
	return s.once(ctx, workspace, p, func() (string, error) {
		if err := s.hold(ctx, workspace, e, p); err != nil {
			return "", err
		}
		password, added, err := s.addAccount(workspace, p.Service, p.Name)
		if err != nil || !added {
			return password, err
		}
		if _, err := s.exec(ctx, workspace, p.Service, "kill", "-s", "HUP", "1"); err != nil {
			return "", err
		}
		return password, nil
	})
}

// addAccount adds the account of an environment to the files of a NATS service, and says whether
// it was not there already.
func (s *workspaces) addAccount(workspace, service, account string) (string, bool, error) {
	s.natsMu.Lock()
	defer s.natsMu.Unlock()
	accounts, err := s.readAccounts(workspace, service)
	if err != nil {
		return "", false, err
	}
	if password, ok := accounts[account]; ok {
		return password, false, nil
	}
	accounts[account] = randomHex()
	if err := s.writeAccounts(workspace, service, accounts); err != nil {
		return "", false, err
	}
	return accounts[account], true, nil
}

// dropAccount removes the account of an environment and its JetStream data.
func (s *workspaces) dropAccount(ctx context.Context, workspace string, p Part) error {
	dropped, err := s.removeAccount(workspace, p.Service, p.Name)
	if err != nil || !dropped {
		return err
	}
	if _, err := s.exec(ctx, workspace, p.Service, "kill", "-s", "HUP", "1"); err != nil {
		return err
	}
	_, err = s.exec(ctx, workspace, p.Service, "rm", "-rf", "/data/jetstream/"+p.Name)
	return err
}

// removeAccount removes the account of an environment from the files of a NATS service, and says
// whether it was there.
func (s *workspaces) removeAccount(workspace, service, account string) (bool, error) {
	s.natsMu.Lock()
	defer s.natsMu.Unlock()
	accounts, err := s.readAccounts(workspace, service)
	if err != nil {
		return false, err
	}
	if _, ok := accounts[account]; !ok {
		return false, nil
	}
	delete(accounts, account)
	return true, s.writeAccounts(workspace, service, accounts)
}
