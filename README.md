# Colony

Run many coding agents on one Mac without slowing it down.

Colony gives each agent its own workspace, shares clones and caches between them, and runs their
installs, builds and tests through one queue sized to your Mac.

## Why

When several agents work on one Mac, each clones the repository again, installs its dependencies
again, and starts its builds and tests whenever it likes. The disk fills with copies, and ten builds
at once make every one of them slower. Colony sits between the agents and the Mac:

- **Each agent has its place.** An environment is a worktree of one shared clone, on a branch of its
  own, with its dependencies cloned from a copy kept ready (copy on write: nothing is copied until it
  changes), its own ports and its own share of the services.
- **Nothing is done twice.** One clone per repository and one cache per tool (Go, pnpm, npm, Xcode,
  Gradle, cargo…), shared by every environment. A success is remembered for the exact files it ran
  on: ten agents asking for the same lint get the answer at once. Builds are made once from the
  default branch and cloned into the environments that need them.
- **Every run takes its turn.** Installs, builds and tests wait in one queue sized to the cores and
  the memory of the Mac, so the machine never drowns, and a long build is never left behind a stream
  of small ones.

Colony works with any coding agent: an agent runs `colony test` rather than its test command, and a
guard sends it back to Colony when it forgets.

## Requirements

- macOS: Colony is built for the Mac alone.
- Go 1.27.1 or later, to install it.
- git. OrbStack or Docker for the services a repository declares (Postgres, Redis…). Xcode, or the
  Android tools, only for simulators and emulators.

## Install

```sh
go install github.com/hubloo/colony@latest
colony doctor
```

`@latest` is the last release; `@v0.4.0` installs a given version, and `@v0.4.0-rc.1` a release
candidate, which `@latest` skips once a final release exists. The notes of each version are in the
[releases](https://github.com/hubloo/colony/releases).

Go puts the command in the binaries folder of your Go workspace: add that folder to your `PATH` if
your shell does not find `colony`. `colony doctor` measures the Mac, says what it has, the cores and
the memory it leaves to the runs, and what it lacks; `colony doctor --fix` installs the toolchains
and tools you list for the Mac, in a folder of Colony's own, never over yours.

Colony is a service with a command line. The service starts on its own with the first command that
needs it; `colony service install` starts it with your session instead.

## Quick start

1. Describe what your repository needs in a `colony.yaml` at its root, and push it:

   ```yaml
   version: 1
   toolchain: { go: 1.27.1 }
   caches: [go]
   commands:
     test: { run: go test ./..., cpu: 4, memory: 4g }
     lint: { run: go vet ./..., cpu: 2, memory: 2g }
     check:
       - { do: lint, when: ['**/*.go'] }
       - { do: test, when: ['**/*.go', go.mod] }
   ```

   `colony validate` checks it, and `colony can` says whether this Mac can run it.

2. Give Colony the repository, then make an environment for a piece of work:

   ```sh
   colony repo add <owner>/<name>
   colony env new --repo <owner>/<name> --name fix-login
   ```

   Colony clones the repository from its origin once, then makes each environment in a second: a
   worktree on the branch `colony/fix-login`, its dependencies ready. `env new` prints where.

3. Work in it, from its folder:

   ```sh
   colony test     # waits for its turn, then streams its output
   colony test     # the same files: the success is given again at once
   colony check    # only the steps the changes reach
   colony queue    # what runs and what waits on this Mac
   ```

   A command still going after a minute and a half hands back the terminal and keeps its place:
   `colony wait` follows it again.

4. When the work is pushed, give the environment back:

   ```sh
   colony env rm fix-login
   ```

   Colony refuses while the environment holds commits not pushed or changes not committed, unless
   you ask it to discard them.

## With your agents

- `colony agents` prints the paragraph to put where your agents read their instructions: which
  commands to run, and why.
- `colony hooks install --agent claude-code` adds the guard to Claude Code: a build, a test or an
  install an agent types itself is refused, with the Colony command to run instead. Anything else
  goes through as before.
- [Hubloo](https://github.com/hubloo/hubloo) uses Colony on its own: each session in a repository
  with a `colony.yaml` gets an environment, and its inspector shows what runs and what waits.
- A tool that opens a worktree of its own for each conversation takes an environment instead with
  `colony env new --link <path>` ([how](docs/environments.md#in-a-tool-that-opens-worktrees-of-its-own)).

## What else it runs

- **Processes**: an API, a worker or Metro, started when a command needs them, ready before it
  runs, stopped when the environment goes idle.
- **Services**: Postgres, Redis, S3, NATS, mail… one of each per group of repositories, each
  environment with its own database, bucket or account, its database copied from a template seeded
  on the default branch.
- **Mocks**: the outside APIs a repository calls (SMS, payments…), answered from routes it keeps,
  with the calls they received.
- **Devices**: iOS simulators and Android emulators shared by every repository, leased to an
  environment, its app built and installed, its screen read and driven from the command line.

## Trust

Colony trusts the agents of your Mac: their commands run as you, as they would without it, and an
agent can read the environment of another. Colony organizes the work of the Mac; it does not isolate
agents from each other.

## Documentation

- [colony.yaml](docs/colony-yaml.md): every key a repository can declare.
- [Commands](docs/commands.md): running a command, the queue, the cache of results.
- [Environments](docs/environments.md): repositories, environments, cleanup.
- [A shared root](docs/shared-root.md): several people on one Mac, each with their own credentials.
- [The guard](docs/guard.md): what it refuses, and the hooks of the agents.
- [The Mac](docs/machine.md): `colony doctor`, the budget, the toolchains.
- [The service](docs/service.md): the service, its API and the public Go client.
- [Processes](docs/processes.md), [builds](docs/builds.md), [services](docs/services.md),
  [mocks](docs/mocks.md) and [devices](docs/devices.md).

## Contributing

Start with [the guide for contributors](AGENTS.md): it explains how the repository is organized,
the everyday commands, and the conventions to read before you change a topic.

## License

Colony is licensed under the [Apache License, Version 2.0](LICENSE).
