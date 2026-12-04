# Commands

How Colony runs the commands a `colony.yaml` declares (colony-yaml.md) in an environment: the
worktree of a repository an agent works in, or `base/`, the warm worktree of its default branch.

## How a command runs

- It runs with bash in the worktree of the environment, with no terminal and nothing to read.
- It starts from the environment of the user, as a terminal has it, the same whoever started the
  service: an agent, another program, or launchd. The service runs the login shell of the user (its
  record, never `SHELL`) as an interactive login shell, as a terminal does, once at its start and
  again for a command started more than five minutes after the last time. The shell starts from
  what a terminal gives it, never from the environment of the service: `HOME` and `SHELL` of the
  record, the system `PATH`, and `USER`, `LOGNAME`, `TMPDIR`, `LANG` and `SSH_AUTH_SOCK`. What an
  agent that started the service exported (a key it was passed) reaches no command. The files of
  the shell see `COLONY_RESOLVING_ENVIRONMENT=1` and may skip what a command does not need. The
  variables of Colony (`COLONY_…`) are the service's: the shell has no say over them. A shell that
  fails, prints nothing or takes more than five seconds leaves the commands what it would have
  started from, Homebrew and `~/.local/bin` first on its `PATH`.
- Over that environment come the caches of the tools (below), the variables of `env` (those of the
  command over them), the variables the caller passes (`pass`), then `COLONY_ENV` (the name of the
  environment), `COLONY_CPU` (its cores) and `COLONY_CACHE` (the cache of its repository).
- Its arguments are quoted and added to its line, unless the line names them (`$1`, `$@`).
- It runs once its cores and memory fit in what the Mac has left, all repositories together, and
  within its `concurrency`: `check` first, `base/` last.
- It stops at its end, at its timeout (10 minutes by default, `COMMAND_TIMED_OUT`), when its
  environment asks the same command again (`RUN_REPLACED`, whether it waited for its place or ran),
  or when its caller stops it. Stopping it sends SIGTERM to its whole process group, waits for every
  process of the group to exit, five seconds at most, then kills what is left. Once it ended, every
  process carrying the mark of the run in its environment (`COLONY_RUN`) is killed too: a daemon a
  tool starts for itself inherits it when it leaves the group. Nothing it started outlives it, a
  per-user daemon it started (watchman, the daemon of Gradle) included, which the next run starts
  again; and a program still holding its output once bash exited never keeps it running.
- Its output streams back to its caller and goes to `logs/<environment>/<command>.log` of its
  repository, readable by its owner alone.

### The toolchains

Each toolchain of `toolchain:` tells its version as the command runs it, in its worktree and with
its environment: `go version`, `node --version`, `java -version` (the java of `JAVA_HOME` when it is
set, which Gradle runs), `xcodebuild -version`… A version manager reading the files of the worktree
(mise, rustup, the toolchain line of `go.mod`) is followed. Another version, or none, refuses the
command before it waits for its place (`MISSING_TOOLCHAIN`, naming each one and what was found): it
never runs on another one. What was found for a worktree serves its next commands for ten seconds
(the steps of `check`, a command asked again). Colony installs no toolchain yet: the user installs
the versions their repositories pin.

### The variables of the caller

A variable `pass` names reaches the commands that pass it, with the value the caller gives with its
request; one the caller has not stays unset, even when the environment of the user has it: a
variable passed is the caller's alone, and the cache of results keys it as the caller gave it. The
value stays in memory: Colony never writes, logs nor returns it, and the cache of results keeps a
keyed fingerprint of it, never the value. What the command prints itself is its output.

## The runs of Colony's own

What Colony runs to set an environment up or wind it down leaves the files git tracks as their
commit has them: the install (`colony install` too), the migrations and seeds Colony runs on its
own, the commands of `cleanup`. A tracked file such a run may have written, unchanged before it, is
put back once it ends, the run ending well or not. An install writes the files of `install.when`
and the lockfiles and manifests of the package managers (`package.json`, `pnpm-lock.yaml`,
`Gemfile.lock`, `go.sum`…): any other file changed while it ran is an edit of the agent, left as it
is. A migration, a seed or a command of `cleanup` may write any file.

Before a file is put back, what it held is kept as a blob of the repository, and the line naming it
says how to get it back:
`install: put back as the commit has them, the tracked files it changed: Gemfile.lock (…); what they held before: git cat-file -p 3b18e51… > Gemfile.lock`.
A tool writing in its lockfile on every install (a checksum Bundler adds) never reaches the work of
the agent, and an edit made meanwhile is never lost. `colony install --update` keeps what it
changes (a dependency added), and so does a migration asked for by name. These runs take their
turns in a worktree, one at a time: an install replacing another starts once the other stopped and
put its files back.

An environment is set up before its commands run: its install, then its migrations, one setup at a
time in a worktree. A command asking while another sets the environment up waits for that setup,
then finds the install done, instead of replacing it.

An environment is busy while one of its runs runs or waits for its place, however long ago it was
asked: the cleaning never takes it for idle meanwhile.

## The caches of the tools

The caches of the tools are under the root, one per tool, shared by every repository of the Mac:
each command gets `GOCACHE`, `GOMODCACHE`, `GOLANGCI_LINT_CACHE`, the store and cache of pnpm, the
cache of npm and the headers of node the install scripts of packages read (`npm_config_cache`,
`npm_config_devdir`), `COREPACK_HOME`, `BUN_INSTALL_CACHE_DIR`, `DENO_DIR`,
`PLAYWRIGHT_BROWSERS_PATH`, `UV_CACHE_DIR`, `PIP_CACHE_DIR`, `CP_HOME_DIR`, `CP_CACHE_DIR`,
`XDG_CACHE_HOME`, `DOTSLASH_CACHE`, `CCACHE_DIR`, `BUF_CACHE_DIR`, `CYPRESS_CACHE_FOLDER` and
`PUPPETEER_CACHE_DIR` under `cache/`.

- `base/` has caches of its own (`cache-trusted/` of the root and of its repository), which no
  environment writes: what `base/` installs and builds is given to every environment, and never
  holds what an environment wrote. Its runs reach no cache of the home either: the pods of React
  Native download their binaries for it alone (`RCT_SKIP_CACHES`).
- Go gets `-trimpath`, added to the `GOFLAGS` of the user and of the repository: without it, the
  folder of a package is in the key of its builds and tests, and each worktree compiles and tests
  everything again.
- xcodebuild gets the compilation cache of Xcode (`XCODE_XCCONFIG_FILE`, written by Colony under
  `tools/xcode/`: the cache on, bounded to 5 GB, the paths of the worktree mapped away, its store in
  `cache/xcode-cas`): a worktree builds from it what another built already.
- ccache gets the worktree as `CCACHE_BASEDIR` and `CCACHE_NOHASHDIR`: its keys hold no path of the
  worktree. rust compiles through the sccache of the user when there is one (`RUSTC_WRAPPER`, its
  store in `cache/sccache`, the worktree as `SCCACHE_BASEDIRS`), its server the run's alone, on a
  Unix socket in a folder only its owner reaches (`SCCACHE_SERVER_UDS`), stopped and removed with
  it. An sccache older than 0.9 has no socket: it listens on a port of the loopback, which any
  program of the Mac reaches, and `base/` compiles without it, through no sccache the user set up
  for themselves either (an empty `RUSTC_WRAPPER`).
- What a tool keeps in a home is kept in the home of the environment (`homes/<environment>` of its
  repository), its own: what holds a token (Expo, `__UNSAFE_EXPO_HOME_DIRECTORY`; Maestro,
  `MAESTRO_OPTS=-Duser.home=…`, their telemetry off), and what holds a configuration a run would
  read (Gradle, `GRADLE_USER_HOME`; cargo, `CARGO_HOME`; the Android tools, `ANDROID_USER_HOME`; the
  tools of Apple). Their caches are links to the caches of the root, shared: `caches/build-cache-1`
  and `wrapper/dists` of Gradle, `registry` and `git` of cargo, the cache of SwiftPM. The
  dependencies Gradle downloads are the environment's own, never a link (Gradle compiles its scripts
  in Kotlin without the classes of one under a link): it reads first those `base/` downloaded
  (`GRADLE_RO_DEP_CACHE`).
- `xcodebuild` and `swift` are shims first on the `PATH` (`tools/shims/`, which Colony writes and the
  commands only read) that run them with the home of the environment as the home Foundation gives
  (`CFFIXED_USER_HOME`).
- pnpm runs in its own mode of CI (`npm_config_ci=true`): it purges without asking a `node_modules`
  it must install again, that of its worktree alone; the lockfile stays free to change
  (`npm_config_frozen_lockfile=false`) unless the install freezes it.

## The cache of results

A command that succeeded is not run again on the same files: asked again, in any environment of its
repository, it gives the output of the run it repeats
(`[colony: the same files passed 2m ago in 9.5s: …]`), and its log says so. Only successes are
kept: a failure runs again.

The key of a result holds:

- the content of `colony.yaml`: the command, its variables, the toolchains as declared;
- the command and its arguments;
- the versions of the toolchains as the command found them, never only those declared;
- a keyed fingerprint of each variable the command passes, or that the caller has none: an HMAC
  with the secret of the root (`colony/results.secret`, readable by its owner alone);
- the files it reads: every file of the worktree git tracks, as it is, and the new ones git does
  not ignore; its `inputs` alone when it declares them. A link counts as the path it holds, as git
  records it, never what it leads to. A submodule counts as the commit it has out; a submodule with
  changes of its own keeps nothing;
- the changed files it is given (`${changed.…}`);
- whether it runs in `base/` or in an environment: neither is given the results of the other, so
  that what an environment ran never reaches what `base/` gives the others;
- the system of the Mac.

The ports and the name of an environment are not in it: the environments of a repository share
their results. A success kept for the files of the worktree is given at once, without waiting for
a place in the queue. Otherwise the key is the one of the files the command runs on: computed again
once it has its place, not when it was asked (a success kept meanwhile is given then), and once
more when it ended. A success is kept only when the files did
not change while it ran (`[colony: not kept in the cache of results: files changed while it ran]`):
a command writing a file git tracks or does not ignore, as a report, is not kept. git reads the
worktree without taking the lock of its index, which an agent may hold.

On by default; `cache: false` takes a command off, and `--no-cache` runs it again. The commands of
Colony itself (install, migrations, seeds, cleanup) are never cached. The results are kept under
the folder of the state of Colony, `colony/results/`, which no command writes.
