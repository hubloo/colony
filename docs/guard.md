# The guard

The guard tells an agent which shell commands to run through Colony instead of running them
itself. It sends the installs, builds and tests to the queue of Colony, the fetches to
`colony sync`, and refuses what would break what the environments of a repository share, saying
each time what to run in its place.

On a Mac you trust, it is a switch, not a lock: the agents run with your rights, and the guard only
keeps them on the paths of Colony. It still reads the shell carefully, so that a command written in
an odd way is judged as the shell would run it.

The guard needs no service and knows no agent. Each agent plugs it in through a hook of its own
(below).

## Where it judges

Only in an environment of Colony: a folder under `<root>/repos/<owner>/<repo>/envs/<env>/`, the root
being `COLONY_ROOT` (`~/.colony` by default). Outside, everything is allowed: the guard never stands
in the way of a person in their own clone.

A command that changes to an environment (`cd ~/.colony/repos/cli/cli/envs/fix-1 && make`) is judged
there. The root is recognized written as it is or through its links.

## What it refuses

| Command                                                                                       | Run instead                                                                      |
| --------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| `make`                                                                                        | the command of `colony.yaml` that runs it: `colony test`, `colony run <name>`, … |
| `go build`, `go test`, `go run`, `go generate`, `go vet`                                      | the same                                                                         |
| `golangci-lint`                                                                               | the same                                                                         |
| `pnpm`, `npm`, `yarn`, `npx`, `bun` (and `pnpx`, `bunx`)                                      | the same; an install is `colony install`                                         |
| `xcodebuild`, `swift build`, `swift test`, `swift run`                                        | the same                                                                         |
| `cargo`, `gradle`, `./gradlew`                                                                | the same                                                                         |
| `docker`, `docker-compose`                                                                    | the same                                                                         |
| `git fetch`, `git pull`, `git remote update`                                                  | `colony sync`, then a rebase onto the default branch of origin                   |
| `git stash`                                                                                   | a commit of the work in progress: the stash is shared by every environment       |
| `git worktree` (but `git worktree list`)                                                      | `colony env new`: the environment is the worktree                                |
| `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `--git-dir`, `--work-tree`, … | git run in the worktree as it is                                                 |
| `GIT_CONFIG_*`, `GIT_EXEC_PATH`, `git -c alias.…`, `git -c include.path=…`, `--exec-path=…`   | the git command itself: an alias given for one command hides what it runs        |
| a file written through the shell under the root, outside the environment (the clone, `base/`) | a file of the worktree                                                           |
| `simctl`, `adb`, `emulator`, `maestro` (`xcrun simctl` too)                                   | `colony device`: Colony lends the simulators and emulators (devices.md)          |
| a dev server: `pnpm dev`, `npm start`, `npx vite`, `next dev`, `expo start`, …                | `colony start <process>`: a process of `colony.yaml` (processes.md)              |

A dev server is a script named `dev`, `start`, `serve` or `preview` (`dev:web` too) that a package
manager runs, or the server of a framework: `vite`, `vite dev` and `vite serve`; `next`, `nuxt`,
`astro` and `remix` with `dev` or `start`; `expo start`, `react-native start`, `webpack serve` and
`ng serve`. A run on a device (an e2e of Maestro) is a command of `colony.yaml` naming `devices`:
`colony test:e2e --on <profile> -- <flow>` (devices.md). Their versions and their help run
(`adb --version`, `maestro --version`, `npx expo start --help`), and so do `simctl help` and
`simctl list devicetypes` or `runtimes`, which name what a profile may ask, never the devices of the
Mac (`simctl list devices` and `adb devices` are refused: `colony device ls`).

A heavy tool asked only for its version or its help runs (`make --version`, `go test -h`), and so
do the calls that only read: `npm view`, `npm ls`, `npm config get`, `npm whoami`, `npm audit` (but
`npm audit fix`), `pnpm why`, `pnpm store path`, `bun pm ls`, `yarn config get`, `cargo tree`,
`xcodebuild -list`, `swift test --list-tests`, `gradle --stop`, `./gradlew tasks`, `docker ps`,
`docker logs`, `docker inspect`, `docker images`, `docker stats`, `docker image ls`,
`docker container ls`, `docker system df`, `docker volume ls`, and the subcommands of `go` the table
does not name (`go version`, `go env`, `go mod tidy`, `go list`).

A heavy tool is judged as well behind what runs it: `corepack pnpm`, `mise exec -- …`,
`direnv exec <dir> …`, `sh ./gradlew`, the command line of `tmux new` and the keys of
`tmux send-keys`, and a program of a package run directly (`./node_modules/.bin/vitest`,
`node node_modules/.bin/tsc`), which counts as the package manager running it. So are the commands
git runs: `git rebase --exec`, `git bisect run`, `git submodule foreach`.

The variables that only turn the configuration of git off pass (`GIT_CONFIG_NOSYSTEM`,
`GIT_CONFIG_GLOBAL=/dev/null`), and so does `export -n GIT_DIR`, which takes it out of the
environment.

Everything else runs as usual: `gh`, `git commit`, `git push` and `git rebase`, files written
through the shell in the worktree (an agent without an editing tool needs it), scripts, reading.
`gh` passes by design, though `gh pr checkout` and `gh repo sync` fetch into the clone every
environment shares, as `git fetch` would.

### What it names instead

For a heavy tool, the guard names the command of `colony.yaml` that does the same work: the one
whose run line calls the same tool the same way (`go test`, `make lint`, `pnpm test`), else the
word of the vocabulary that usually does when `colony.yaml` declares it (`go vet` → `colony lint`).
When `colony.yaml` runs it nowhere, it says to declare it under `extra:`, then to run it with
`colony run <name>`. When the guard does not know the commands of the repository, it names the
vocabulary: `colony test`, `colony lint`, `colony typecheck`, `colony build`, `colony format`,
`colony check`, `colony install`, or `colony run <name>`. The command line does not read
`colony.yaml` yet: it names the vocabulary.

## How it reads a command

- It parses the command as bash, then as zsh, and judges every statement: lists (`&&`, `||`,
  `;`), pipelines, subshells, blocks, loops, conditions, function bodies, command and process
  substitutions, here-documents, and what runs in the background (`&`, `coproc`).
- It expands each word as the shell does, without globbing: quotes, backslashes (`m\ake`), ANSI-C
  quoting (`$'\x6dake'`), braces (`{ma,ma}ke`), `~`, and the variables the command assigns itself
  (`x=make; $x`). A variable assigned once, to a value it reads, is known; one assigned twice, in a
  loop, by `read` or `printf -v`, through a reference, or from outside the command is not.
- It follows what runs another command: `command`, `builtin`, `exec`, `env` (`-S` too), `sudo`,
  `nice`, `nohup`, `timeout`, `caffeinate`, `arch`, `xcrun`, `go tool`, `corepack`, `mise exec`,
  `direnv exec`, `xargs`, `find -exec`, `watch`, `script`, `tmux`, and the shells: `bash -c`,
  `sh -c`, `zsh -c`, `eval`, `trap`, `alias`, a here-document or a here-string given to a shell.
- In a command line a shell runs again (`sh -c "…"`, `eval`, a here-document), a value from outside
  the command is only an argument: `sh -c "echo $PATH"` runs, `sh -c "$CMD"` is refused, as the
  program is what it cannot read. The output of a program that sets up a shell is not judged:
  `eval "$(brew shellenv)"`, `eval "$(ssh-agent -s)"`, `eval "$(direnv export zsh)"` run.
- A function does not hide a tool: `make() { …; }; make` is judged as `make`, and the body of a
  function is judged where it is declared.
- It fails closed: what it cannot read is refused, saying why. A command the parser cannot read, a
  program or a subcommand of git hidden in a variable from outside or a substitution
  (`$TOOL test`, `git $SUB`), a shell running what a pipe gives it (`curl … | sh`), `eval` of
  another substitution, commands nested more than eight deep.

What a script, another language (`python3 -c`), an alias of your shell or of your git
configuration runs is out of its reach: the guard reads the shell, not what the programs do.

## `colony guard`

```sh
colony guard [--json] -- <command>
```

It judges the command in the current folder. It prints `allowed`, or `refused:` and the message,
and exits 0 when the command is allowed, 2 when it is refused, 4 when it cannot read the folder or
the root of Colony (a root the configuration refuses, `INVALID_ROOT`, as docs/conventions/config.md
says). Its arguments after `--` are joined with spaces: give the command as one argument
to keep its quotes.

With `--json`, it prints the verdict as one JSON object:

```json
{
  "allowed": false,
  "rule": "git-sync",
  "message": "git pull is done by Colony, which fetches the clone every environment of this repository shares, one fetch at a time → colony sync, then git rebase onto the default branch of origin",
  "instead": ["colony sync"]
}
```

`instead` lists the colony commands to run, when the guard can name them. `rule` is one of:

| Rule              | Refuses                                                                   |
| ----------------- | ------------------------------------------------------------------------- |
| `heavy-tool`      | a heavy tool                                                              |
| `git-sync`        | `git fetch`, `git pull`                                                   |
| `git-stash`       | `git stash`                                                               |
| `git-worktree`    | `git worktree`                                                            |
| `git-environment` | pointing git at another repository or index                               |
| `git-config`      | a configuration given to git for one command, which may hide what it runs |
| `shared-folder`   | a file written under the root, outside the environment                    |
| `device`          | `simctl`, `adb`, `emulator`, `maestro`                                    |
| `dev-server`      | a dev server                                                              |
| `unreadable`      | a command whose program or subcommand the guard cannot tell               |
| `syntax`          | a command the parser cannot read                                          |

A program that drives an agent asks `colony guard --json` about each shell command before it runs
it, and refuses the command when the guard does not answer.

## The hooks of the agents

An agent plugs the guard in through its hooks. Colony has one adapter per agent, each answering in
the format of its agent; Claude Code is the first (`claude-code`).

### `colony hook claude-code`

The PreToolUse hook of Claude Code. It reads what Claude Code gives the hook on its input, judges
the command of the Bash tool in the folder of the session, and denies a refused command with the
message of the guard, which the model reads. To an allowed command, or another tool, it gives no
decision: the permissions of Claude Code apply as if there were no hook, since the guard redirects
and never approves. An input it cannot read, or a command it cannot judge, is denied.

### `colony hooks install` and `colony hooks uninstall`

```sh
colony hooks install --agent claude-code [--scope user|project]
colony hooks uninstall --agent claude-code [--scope user|project]
```

`install` adds the hook to the settings of Claude Code: those of the user (`~/.claude/settings.json`,
the default), or those of the project (`.claude/settings.json` at the root of the git repository of
the current folder). It adds this group to the `PreToolUse` hooks, after the others:

```json
{
  "matcher": "Bash",
  "hooks": [{ "type": "command", "command": "colony hook claude-code", "timeout": 10 }]
}
```

Installing it again changes nothing. Everything else in the file stays as it was, in its order; a
`settings.json` that links elsewhere (a repository of dotfiles) is written where it lives, and a file
that is not valid JSON is left alone. `uninstall` removes the hook, and the groups and keys it leaves
empty.

`colony` must be on the `PATH` of the agent: Claude Code does not block a tool when its hook cannot
start, so the agent would then run without the guard.

## `colony agents`

It prints the paragraph to put in `AGENTS.md`, or in what an agent reads instead, so that the agents
go through Colony: the commands to run, why, and what the guard refuses. It names what the guard
refuses from the tables the guard judges with.
