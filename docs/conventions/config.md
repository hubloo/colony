# Configuration

- Colony needs no environment: every setting has a default. Beyond `go install` and a `colony.yaml`
  in a repository, nothing is set up before the first command.
- The environment is read only by `pkg/kit/config`, into structs tagged `env:"…"`, and whole by its
  `Environ`. The commands Colony runs start from the environment of the user, which their login
  shell exports, started as a terminal starts it: the same whoever started the service. Of the
  environment of the service, only the variables of Colony (`COLONY_…`) reach them (commands.md).
- Every variable Colony reads starts with `COLONY_`: Colony runs in the shells of agents and of
  projects, whose own variables (a `LOG_LEVEL` of an app) must never change how it behaves.

| Variable            | Default                                                                                   |
| ------------------- | ----------------------------------------------------------------------------------------- |
| `COLONY_ROOT`       | `~/.colony`: the state of the service and its socket, the clones, environments and caches |
| `COLONY_GROUP`      | none: the root is its owner's; a group of the Mac shares it (docs/shared-root.md)         |
| `COLONY_LOG_LEVEL`  | `info`                                                                                    |
| `COLONY_LOG_PRETTY` | `false`                                                                                   |
| `COLONY_MOCKS_ADDR` | `127.0.0.1:19990`: where the service answers the mocks (docs/mocks.md), `0` for any port  |

`COLONY_MOCKS_ADDR` is an IP of the loopback and a port: the mocks are on the Mac alone, and an
address off the loopback is refused (`INVALID_MOCKS_ADDR`). Another root of the same Mac gives its
service another port, or port `0`: a service whose address another program holds runs without its
mocks (docs/mocks.md). Port `0` takes another port at each start of the service, and so gives the
mocks other URLs.

## The root

Everything Colony keeps lives under its root, which holds no space in its path: build tools handle
them badly. Its path is absolute, and short enough for the socket of the service under it
(`colony/colony.sock`) to fit the 103 bytes of a Unix socket path: a root that breaks one of these
is refused (`INVALID_ROOT`). The worktrees, the shared installs and the builds are cloned from one another, which
APFS does only within a volume: they are all under the root. A Mac that runs many agents may give
the root an APFS volume of its own; on a volume that is not APFS, a copy replaces the clone, slower,
and Colony says so.

| Folder                         | What it holds                                                                    |
| ------------------------------ | -------------------------------------------------------------------------------- |
| `colony/`                      | the state of the service: its socket, the registry, `machine.yaml`, the results  |
| `colony/generated/`            | the values generated for colony.yaml, one file per workspace (`0600`)            |
| `tools/`                       | the toolchains and tools Colony installs, and the shims of the environments      |
| `cache/`, `cache-trusted/`     | the caches of the tools, shared by every environment, or written by `base/` only |
| `workspaces/<workspace>/`      | the services a workspace shares                                                  |
| `repos/<owner>/<name>/git/`    | the bare clone of a repository                                                   |
| `repos/<owner>/<name>/base/`   | the warm worktree of its default branch                                          |
| `repos/<owner>/<name>/envs/`   | the worktrees of its environments                                                |
| `repos/<owner>/<name>/<kind>/` | `cache`, `cache-trusted`, `builds`, `artifacts`, `homes` and `logs` of the above |

## The values generated

The values Colony generates for a `colony.yaml` (`generated:`, docs/colony-yaml.md) are the one
secret it writes, in clear: a command and the seeds of a database need the value itself, made once
and kept. They live in their folder of the root, `colony/generated/`, a file per workspace only its
owner reads (`0600`), out of every worktree. They are never logged nor returned: a command gets
one through its `env` alone, and `colony generated ls` names them, never a value.

## The variables of a caller

A `colony.yaml` may name variables to take from the environment of whoever runs a command, for a
test that needs a key. Their values travel with the request and stay in memory: they are never
written, logged nor returned. The cache of the results keeps only a keyed fingerprint of them (an
HMAC with a secret of the root), never a value.
