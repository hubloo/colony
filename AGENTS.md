# colony

Colony is the execution platform for coding agents on one Mac. Each agent gets an environment of
its own (a worktree from one shared clone of its repository, its installs ready), the clones and
the caches of the tools are shared, and the installs, builds and tests of every agent go through
one queue sized to the Mac. It works with any coding agent, and only on macOS.

Colony is one Go program, `colony`: `colony serve` is the service, which runs all the time and owns
the state, and the command line is its client over a Unix socket, through the public Go client any
other program uses too. It is open source (Apache-2.0) and installed with
`go install github.com/hubloo/colony@latest`.

## Hard rule

**Before you touch a topic, read the doc that covers it.** Do not infer rules from the existing
code. If a doc and the code disagree, the doc wins: fix the code, or update the doc in the same
change.

| Topic                                           | Doc                                                                    |
| ----------------------------------------------- | ---------------------------------------------------------------------- |
| Architecture, the rule of abstraction           | [docs/conventions/architecture.md](docs/conventions/architecture.md)   |
| Go code: layout, Fx, interfaces, naming, errors | [docs/conventions/go-style.md](docs/conventions/go-style.md)           |
| Tests, coverage                                 | [docs/conventions/testing.md](docs/conventions/testing.md)             |
| Comments                                        | [docs/conventions/comments.md](docs/conventions/comments.md)           |
| Branches, commits, pull requests, releases      | [docs/conventions/git.md](docs/conventions/git.md)                     |
| Configuration, environment variables            | [docs/conventions/config.md](docs/conventions/config.md)               |
| Generated code                                  | [docs/conventions/generated.md](docs/conventions/generated.md)         |
| API: evolving proto/, versions, the Go client   | [docs/conventions/api-evolution.md](docs/conventions/api-evolution.md) |
| Repositories, environments, base/, cleanup      | [docs/environments.md](docs/environments.md)                           |
| A root several accounts share, who fetches      | [docs/shared-root.md](docs/shared-root.md)                             |
| colony.yaml: its keys, colony validate          | [docs/colony-yaml.md](docs/colony-yaml.md)                             |
| The service: socket, routes, events, Go client  | [docs/service.md](docs/service.md)                                     |
| Builds: their key, base/, reuse, cleanup        | [docs/builds.md](docs/builds.md)                                       |
| The guard, the hooks of the agents              | [docs/guard.md](docs/guard.md)                                         |
| Mocks: their routes, their calls                | [docs/mocks.md](docs/mocks.md)                                         |
| Devices, metro: pools, leases, driving a screen | [docs/devices.md](docs/devices.md)                                     |
| The Mac: machine.yaml, colony doctor, the queue | [docs/machine.md](docs/machine.md)                                     |
| Commands: colony test, wait, queue, caches      | [docs/commands.md](docs/commands.md)                                   |
| Services, databases, templates, colony db       | [docs/services.md](docs/services.md)                                   |
| Processes: readiness, restarts, `depends`       | [docs/processes.md](docs/processes.md)                                 |

## Layout

```
main.go             the program colony and its commands, the one Go file at the root
internal/<domain>/  the packages of the service, one Fx module each that gives Fx something
pkg/client/         the public Go client of the service
pkg/gen/            the Go code generated from proto/
pkg/kit/            the shared kit: cli, config, logger
pkg/version/        the build metadata
proto/              the contracts of the API (buf)
docs/               the docs of the users: colony.yaml, the service
docs/conventions/   the conventions
scripts/            repository scripts
```

## Everyday commands

`make help` lists them. The ones you need most: `make install` (once, for the git hooks),
`make build`, `make lint`, `make test`, `make generate`, `make drift`.

## Language

Everything in the repository is written in English: code, comments, docs, error messages and logs.

## Never

- Mention Claude or any AI in commits, PR titles, PR descriptions or code comments.
- Commit anything under `docs/superpowers/` or `.superpowers/`.
- Read the environment outside `pkg/kit/config`.
- Log, store in clear or return a key, a token, or the value of a variable a caller passes to a
  command (docs/conventions/config.md). The one exception: the values Colony generates, kept in
  clear in their `0600` store under the root, never logged nor returned (config.md).
- Edit generated code by hand.
- Write a private name anywhere: code, docs, tests, examples, commits, pull requests. Nothing of a
  person, a company or a client. An example that needs a repository uses an existing public
  open-source repository; otherwise, a made-up name.
