# Architecture

## The pieces

Colony is one binary, `colony`, built from `main.go`.

- **The service** (`colony serve`): runs all the time, one per root (`COLONY_ROOT`, config.md), and
  owns everything that lasts: the registry of the repositories and their environments, the queue,
  the runs and their logs, and the work in the background (keeping the shared clones and installs
  warm, fetching, cleaning). It listens on a Unix socket under the root that only its owner opens
  (`0600`), and the group of a shared root (docs/shared-root.md); a file lock keeps a second service
  off the same root. `colony service install` may start it with the session of the user, through a
  LaunchAgent: an option, never a prerequisite.
- **The command line** (`colony`): a client of the service over that socket, as any other. When the
  socket does not answer, it starts `colony serve` detached, waits for the socket, then sends its
  request. It keeps one vocabulary (`colony run`, `colony check`, `colony env show`, …), one set
  of exit codes (go-style.md) and a `--json` wherever an agent or a script reads the output. The
  guard (`colony guard`), which tells an agent what to run through Colony instead, needs no
  service.
- **The public Go client** (`pkg/client`): how a Go program talks to the service, the command line
  first. Other programs import it; it never imports `internal/`. It reads the version of the API
  (`/v1/version`) and refuses one it does not know, saying so.

The API is `net/http` on the socket, its routes versioned in their path (`/v1/…`), its contracts in
protobuf in `proto/` (api-evolution.md). A run streams its output, then its result; `/v1/events`
streams what happens: an environment created or released, a run waiting, started or done, the state
of the queue.

The Mac is trusted: the commands run with the rights of the user, with their git configuration and
credentials, and an agent may read the worktree of another. Isolation between agents, for a Mac
that agents who do not trust one another share, comes later as a layer around the execution of a
command (Confinement, below) and a check at the entry of the service, without touching the core.

## The rule of abstraction

Everything that touches the outside goes through an interface named in our own vocabulary, with
implementations behind it.

- The domain packages (`internal/<domain>`) define their interfaces and know no technology.
- The implementations live in sub-packages named after their technology (`…/gitcli`, `…/apfs`,
  `…/unixsocket`); Fx picks the one to wire at start.
- Each interface has a contract test suite that every implementation passes (testing.md).
- No coding agent is known to the core: each plugs in through its own implementation of the agent
  hook.

| Concept      | Role                                       | Today                                    | Later                  |
| ------------ | ------------------------------------------ | ---------------------------------------- | ---------------------- |
| Git          | clone, fetch, worktrees, state             | `gitcli`                                 | —                      |
| Git identity | who commits and signs                      | the user's own                           | per person (isolation) |
| Credentials  | what fetches and pushes                    | the user's own, the caller's when shared | tokens of a host       |
| Cloner       | clone a folder without copying it          | `apfs` (clonefile), `copy`               | —                      |
| Confinement  | what wraps a command                       | `none`                                   | `seatbelt` (isolation) |
| Containers   | the services of a workspace                | `compose` (OrbStack, Docker)             | —                      |
| Simulator    | the Apple devices                          | `simctl` (with simslim, AXe)             | —                      |
| Emulator     | the Android devices                        | `androidsdk` (avdmanager, emulator, adb) | —                      |
| Toolchains   | the pinned versions of the tools           | `userpath` (the user's own), `mise`      | —                      |
| User env     | the environment the commands start from    | `loginshell`                             | —                      |
| Files        | what a worktree holds, tracked files back  | `gitcli`                                 | —                      |
| Tools        | the programs of the catalog, each pinned   | `archive` (release, checksum, rename)    | —                      |
| Android SDK  | its packages and system images             | `sdkmanager`                             | —                      |
| Machine      | cores, memory, disk, OrbStack              | `darwin`                                 | —                      |
| Registry     | environments, devices and generated values | `files` (lock, atomic write)             | —                      |
| Transport    | the service and its clients                | `unixsocket`                             | —                      |
| Events       | what happens, to its subscribers, live     | `memory`                                 | —                      |
| Autostart    | start the service with the session         | `launchagent`                            | —                      |
| Agent hook   | plug the guard into an agent               | `claudecode`                             | `codex`, …             |
