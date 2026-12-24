# colony.yaml

A `colony.yaml` at the root of a repository declares what its work needs on a Mac: its toolchains,
its install, its variables, the commands agents run, its processes and the repositories it runs
with, and what Colony may clean. What it does not declare does not run through Colony. Repositories
adapt to Colony, never Colony to a repository: a script that starts its own containers, fixed ports
or its own locks is changed in the repository.

This is the reference of the keys this version of Colony runs. The keys of a later version are
listed at the end: Colony refuses them rather than ignore them.

## colony validate

`colony validate [file] [--json]` checks a `colony.yaml`, the one of the current folder unless it
names another, and lists every problem it finds.

- An unknown key fails with its line (`[5:5] unknown field "bogus"`), and so does a key of a later
  version (`[12:1] builds: NOT_YET_SUPPORTED: comes with a later version of Colony`). A file is
  one YAML document, and takes no YAML tag (`!!map`).
- It reads the routes of the mocks of the file, as the service will (docs/mocks.md).
- It exits 0 when the file is valid, 1 when it has problems (the check failed), 2 when there is no
  file (`NO_COLONY_FILE`), 4 when the file or the current folder cannot be read.
- `--json` prints `{"file": …, "valid": …, "problems": […]}`, a verdict even when there is no file
  to read, whose problem says why.

## An example

```yaml
version: 1
toolchain: { go: 1.27.1, node: 24.11.0, pnpm: 10.33.0 }
install:
  run: pnpm install --frozen-lockfile
  when: [pnpm-lock.yaml] # the same as base/: the folders of clone are cloned from base/
  clone: [node_modules]
caches: [go]
ports: [http]
services:
  sms: { type: mock, routes: mocks/sms } # an outside API Colony fakes: docs/mocks.md
generated:
  SESSION_SECRET: { format: base64, bytes: 32 } # made once on the Mac, never written here
env:
  PORT: ${ports.http}
  LOG_LEVEL: debug
  SMS_API_URL: ${services.sms.url}
  SESSION_SECRET: ${generated.SESSION_SECRET}
pass: [PAYMENTS_TEST_KEY] # taken from whoever runs the command, never written here
commands:
  build: { run: go build ./..., cpu: 4, memory: 4g }
  test: { run: 'go test -p ${cpu} ./...', cpu: 6, memory: 8g, concurrency: 2, timeout: 20m }
  lint: { run: pnpm exec eslint ., cpu: 2, memory: 2g, env: { LOG_LEVEL: ~ } } # ~ takes it off
  check:
    - { do: test, when: ['**/*.go', go.mod] } # only when what it checks changed
    - lint
extra:
  generate: { run: go generate ./..., cpu: 2, memory: 2g, cache: false }
```

## The keys

Versions are exact (`24.11.0`; never `latest` nor `24`). Paths are relative to the root of the
repository and stay inside it. A name of `env` or `pass` is a variable name (`A_TOKEN`: capitals,
digits and underscores).

### version

`1`, the one version there is.

### toolchain

The exact version of each tool the repository works with, among `node`, `pnpm`, `npm`, `yarn`,
`bun`, `go`, `java`, `ruby`, `python`, `rust`, `xcode`, `zephyr-sdk`, `maestro` and `ccache`. Xcode
is written as Apple numbers it (`'26.6'`), the others with three numbers. A command runs on those
versions: the user's own when their environment has it, else the one `colony doctor --fix` installed
under the root (machine.md). A version neither has refuses it (`MISSING_TOOLCHAIN`), it never runs
on another one (commands.md). A pnpm of another version that switches to the one `packageManager`
names gives way to the root's when the root holds the pinned one: it only switches in the folders
that name one.

### install

How the dependencies of the repository are installed in an environment.

| Key      | What it is                                                                                 |
| -------- | ------------------------------------------------------------------------------------------ |
| `run`    | the install (`pnpm install --frozen-lockfile`); required                                   |
| `when`   | the files whose change calls for a real install (the lockfile)                             |
| `clone`  | the folders cloned from `base/` (APFS) when the files of `when` are the same; needs `when` |
| `after`  | commands run after the install, in a row                                                   |
| `update` | the install that may change the lockfile (`colony install --update`); `run` without it     |
| `cpu`    | the cores an install takes; 2 by default                                                   |
| `memory` | the memory an install takes at most; `2g` by default                                       |

`base/` is the warm worktree of the default branch Colony keeps for each repository: an
environment whose install files are those of `base/` gets its folders in seconds.

### caches

The caches of tools the commands use, which Colony shares between every repository of the Mac:
`go`, `ccache`, `gradle`, `xcode`, `cargo`, and `metro`, the transform cache of metro, which the
environments of a repository share.

### ports

The names of the ports of an environment (lowercase letters, digits and dashes), ten at most: each
is a port of the block an environment is given, `${ports.<name>}`.

### services

The services the environments of the repository use. A container (`postgres`, `redis`, `amqp`,
`s3`, `smtp`, `nats`, `container`) runs once per Mac for every repository of the workspace, each
environment its part of it (docs/services.md); a mock is an outside API (SMS, push, payments…) the
service of Colony fakes itself, from routes the repository keeps, with no container
(docs/mocks.md). A service is named with lowercase letters, digits and dashes.

| Key          | What it is                                                                         |
| ------------ | ---------------------------------------------------------------------------------- |
| `type`       | `postgres`, `redis`, `amqp`, `s3`, `smtp`, `nats`, `container` or `mock`           |
| `image`      | the image of a container, pinned to an exact version (`postgres:18.1-alpine`)      |
| `memory`     | the memory a container takes at most (`256m`, `1g`)                                |
| `extensions` | for a `postgres`: the extensions its databases get (`pg_trgm`)                     |
| `args`       | for a `postgres`: arguments of the server; for a `container`: its command          |
| `port`       | for a `container`: the port it listens on                                          |
| `isolation`  | for a `container`: `shared`, one for every environment                             |
| `env`        | for a `container`: its variables                                                   |
| `routes`     | for a `mock`: the folder of its routes in the repository (`mocks/sms`), YAML files |

`image` and `memory` are required of a container, `port` and `isolation` of a `container`, `routes`
of a mock. Each gives its fields to `${services.<name>.<field>}`:

| Type        | Fields                                                     |
| ----------- | ---------------------------------------------------------- |
| `postgres`  | `url`, `host`, `port`, `database`, `user`, `password`      |
| `redis`     | `url`, `host`, `port`, `database`, `prefix`                |
| `amqp`      | `url`, `host`, `port`, `vhost`, `user`, `password`         |
| `s3`        | `endpoint`, `bucket`, `access_key`, `secret_key`, `region` |
| `smtp`      | `url`, `host`, `port`                                      |
| `nats`      | `url`, `host`, `port`, `user`, `password`                  |
| `container` | `url`, `host`, `port`                                      |
| `mock`      | `url`                                                      |

The containers of a workspace are those of the default branch of its repositories: one a branch
adds takes effect once merged. An `smtp` is Mailpit v1.32.0 or later, which records the SMTP login
of a mail: Colony tells the mails of the environments apart by it. An official fake of a provider
(stripe-mock) is a container, not a mock. A `container` isolated per environment
(`isolation: per-env`) comes with a later version: `colony validate` refuses it, with its line.

### database

How the database of the repository, in one of its `postgres` services, is migrated and seeded
(docs/services.md).

| Key            | What it is                                                                        |
| -------------- | --------------------------------------------------------------------------------- |
| `service`      | the `postgres` service it lives in; required                                      |
| `shared_with`  | the repositories of the same owner writing into the same database (`feed-api`)    |
| `migrate`      | `run`, a command, or `sql`, files each applied once in a transaction, by name     |
| `seed`         | its scenarios, each a `run` or a `sql`; `default` is required, `sql: []` is empty |
| `rebuild_when` | the files whose change builds the templates again and migrates the environments   |

`base/` builds a template per scenario, after its install (docs/services.md). A command with
`database: fresh` runs on a database of its own, copied from the template of the scenario of its
environment and dropped once it ends, the processes it names running on it for the run
(processes.md).

### generated

Values Colony makes itself, for the keys and passwords of environments, never a value of
production: a name (a variable name), its `format`, and how large it is.

| Format                        | What it is                                        |
| ----------------------------- | ------------------------------------------------- |
| `hex`, `base64`, `base64url`  | `bytes` random bytes, from 16 to 1024, so encoded |
| `password`                    | `length` letters and digits, from 16 to 256       |
| `uuid`                        | a random UUID (version 4)                         |
| `ec-p256-pem`, `rsa-2048-pem` | a private key, PEM (PKCS #8)                      |

- A value is made at its first need, one per workspace of the Mac, which every repository of the
  workspace naming it shares: the seeds of a database encrypt and sign with it, and every copy of
  a template stays readable. `scope: env` makes one per environment instead, forgotten with it:
  an environment made again under the same name has values of its own.
- A size is that of the format: `bytes` for `hex`, `base64` and `base64url`, `length` for a
  `password`; the other formats take none.
- The repositories of a workspace naming the same value give it the same format: two formats are
  refused (`GENERATED_CONFLICT`).
- The values are kept on the Mac, in a file of the service under the root (`colony/generated/`,
  `0600`), out of every worktree. A value reaches a command through `env` alone, never its line,
  whose arguments any program of the Mac sees: `colony validate` refuses `${generated.…}` in a
  `run`. Colony never prints a value.
- `colony generated ls [--json]` lists the names of the values of the workspace of the current
  environment, and of the environment itself, never a value. `colony generated rotate <NAME>` makes
  a value of the environment (`scope: env`) again at its next need; a name it has no value of is
  refused (`UNKNOWN_GENERATED`). One the workspace shares is refused too (`GENERATED_SHARED`): it
  is rotated for every environment of the workspace, with
  `colony generated rotate --workspace <workspace> <NAME>`, from any folder: the databases seeded
  with the old one keep it until they are made again.

### env

The variables of every command, whose values may hold references (below). A command's own `env`
sets variables over them, and takes one off with `~` (null). A test runs with the variables its CI
gives it: a variable `env` gives the app but CI does not is taken off the test, else a default
branch green in CI fails in `colony check`.

### pass

The names of variables every command takes from the environment of whoever runs it: a test that
needs a key (`pass: [PAYMENTS_TEST_KEY]`). A command adds its own with its `pass`. Their values are
never part of the file, and Colony never writes, logs nor returns them; the cache of results keeps
a keyed fingerprint of them, never a value. Colony stores no secret for a repository: a command
that needs a key names it here.

A name is passed once: twice in a list, or in the `pass` of a command and of the file, is refused.
A variable comes from the file or from the caller, never both: a name `env` sets is refused, unless
the command takes it off with `~`.

### commands and extra

`commands` use a fixed vocabulary: `build`, `test`, `test:e2e`, `lint`, `typecheck`, `format` and
`check`. Any other command is in `extra`, named with lowercase letters, digits, colons and dashes.
Both run with `colony <command>` or `colony run <command> [-- arguments]`.

| Key           | What it is                                                                        |
| ------------- | --------------------------------------------------------------------------------- |
| `run`         | the line of shell it runs, in the worktree of the environment; required           |
| `cpu`         | the cores one run takes; required                                                 |
| `memory`      | the memory one run takes at most (`600m`, `1.5g`); required                       |
| `concurrency` | how many run at once on the Mac for this repository; no bound by default          |
| `timeout`     | how long one run may take (`90s`, `20m`); 10 minutes by default                   |
| `inputs`      | the patterns of the files it reads, the key of its results; every file by default |
| `cache`       | `false` never gives a result again; on by default                                 |
| `args`        | `required`: refused without arguments, for a command run on what an agent names   |
| `env`         | its own variables, over those of the file; `~` takes one off                      |
| `pass`        | the variables it takes from whoever runs it, beyond those of the file             |
| `devices`     | the profiles of `devices` it runs on, one at a time (an e2e of Maestro)           |
| `database`    | `fresh`: a database of its own for each run (database), dropped once it ends      |
| `processes`   | the processes of the file it reaches, started and ready before it runs            |
| `builds`      | the targets it builds first (below), each reused while its key is the same        |

A run starts once its cores and memory fit in what the Mac has left, all repositories together, and
within its `concurrency`. A command naming `processes` starts them first, those of the dependencies
before them, and runs once they are ready (processes.md); so does one naming `${deps.…}`, in its
line or its variables. A command that succeeded is not run again on the same files: asked again, it
gives the output of that run (commands.md, The cache of results), unless it names `processes` or
`devices`, or reaches `${deps.…}`: what runs beside it, which its files do not tell, may have
changed; nor when it runs on `database: fresh`, copied from a template of the default branch.
`cache: false` is for a command whose point is what it produces and git ignores (an app built, a
report), or one reading the commits, the network or the clock.

### check

`check` is the gate before a push: a list of commands of the file, run in order, required. A step
is the name of a command or of a target (below), or `{ do, when, unless }`: a step with `when`
runs only when files changed since the base of the environment match its patterns, and are not
all matched by `unless`.

- When `colony.yaml` is among the changed files, a step whose conditions it changed runs whatever
  the files: its command, its variables, the toolchains, the install, the ports. When the
  `colony.yaml` of the base is missing or unreadable, every step runs.
- A file deleted is a change for `when` and `unless`. A step given the changed files
  (`${changed.files}`) is given those still in the worktree, and still needs some.
- `check` is never a step of itself, nor is a command whose `args` are `required` or that runs on
  a device.

### References

A value of `env` or the `run` of a command may name what Colony gives an environment:

| Reference                     | What it is                                                         |
| ----------------------------- | ------------------------------------------------------------------ |
| `${ports.<name>}`             | a port of the environment                                          |
| `${services.<s>.<field>}`     | a field of a service, the part of it the environment holds (above) |
| `${generated.<NAME>}`         | a value generated, in a value of `env` alone                       |
| `${env.name}`                 | the name of the environment                                        |
| `${env.path}`                 | the folder of its worktree                                         |
| `${env.base}`                 | what it compares with to find the changed files                    |
| `${cpu}`                      | in a command: the cores it was given                               |
| `${changed.files}`            | in a command: the files changed since the base, each quoted        |
| `${changed.dirs}`             | in a command: the folders of those files, each once (`./cmd`)      |
| `${deps.<repo>.url}`          | the address of the first process a dependency runs (`http://…`)    |
| `${deps.<repo>.ports.<name>}` | a port of a dependency, in the block of the environment            |
| `${output}`                   | in the line of a build: its `output`                               |

Any other `${…}` is the shell's, and left to it (`${HOME}`, `${URL##*/}`). `base/` runs no
dependency, nor does a dependency: a variable naming `${deps.…}` is left out of their commands.
`${secrets.…}` is refused: Colony keeps no secrets, and a command names the variables it needs in
`pass`.

### builds

Targets of any language, each built once for its key, then reused: `base/` builds them after each
move of the default branch, and an environment asking the same key gets the output cloned into its
worktree instead of building it (docs/builds.md). A target is named with lowercase letters, digits
and dashes; `app-*` and `bundle-*` are those of `app`.

```yaml
builds:
  server:
    run: go build -o ${output} ./cmd/server
    inputs: ['**/*.go', go.mod, go.sum]
    env: [GOFLAGS, 'CGO_*']
    output: bin/server
    cpu: 4
    memory: 3g
```

| Key      | What it is                                                                         |
| -------- | ---------------------------------------------------------------------------------- |
| `run`    | the line that builds it, in the worktree; required                                 |
| `output` | the file or folder it makes, in the worktree, never through a link; required       |
| `inputs` | the patterns of the files it is built from, which its key hashes                   |
| `key`    | a command printing its key, in place of the files of `inputs` (a fingerprint)      |
| `env`    | the variables whose values are part of its key: names, or prefixes ending with `*` |
| `cpu`    | the cores it takes; required                                                       |
| `memory` | the memory it takes at most; required                                              |

`inputs` or `key` is required: they say when an output can be reused. The line of a build names
`${cpu}` and `${output}` alone, never what is the environment's own (`${env.path}`, `${ports.…}`,
`${changed.…}`, the services, the dependencies): `base/` builds it for every environment.
`colony build <target>` builds one; a command names those it needs first in its `builds`, and a step
of `check` may be a target.

### processes

The long-running programs of an environment (an API, a worker), which the service of Colony runs and
watches, never the agent (processes.md).

```yaml
processes:
  api: { run: pnpm start:dev, port: http, ready: /health, cpu: 1, memory: 600m }
  worker: { run: pnpm worker, ready: 'log "worker started"', start: manual, cpu: 1, memory: 1g }
```

| Key           | What it is                                                                                         |
| ------------- | -------------------------------------------------------------------------------------------------- |
| `run`         | the line of shell it runs, in the worktree of the environment; required                            |
| `port`        | the port of `ports` it listens on                                                                  |
| `ready`       | `/health`, an HTTP path answering 2xx or 3xx on its port; or `log "started"`, a line of its output |
| `start`       | `auto` (the default): `colony start` starts it; `manual`: when named; `never`                      |
| `cpu`         | the cores it takes; it holds half a core of the queue at most while it runs                        |
| `memory`      | the memory it takes at most, which it holds in the queue while it runs                             |
| `concurrency` | how many run at once on the Mac for this repository; no bound by default                           |

A process without `ready` is ready once started. A name is lowercase letters, digits and dashes,
never that of a command, its colons made dashes, `install`, nor one starting with `colony-`: they
would share a log; for the same reason, no command is named as a process (`metro` included). `cpu`
and `memory` are required but for `start: never`; an HTTP `ready` needs a `port`.

### depends

The other repositories of the workspace an environment runs (an app and its API), each with the
processes it starts:

```yaml
depends:
  api: { processes: [web] }
env:
  API_URL: ${deps.api.url}
```

An environment holds a worktree of each, of the same owner and workspace, on the head of its
default branch (processes.md). Not transitive: what a dependency depends on is not made. A
repository never depends on itself.

### metro

The JavaScript server of a React Native app, which Colony runs itself on the port `metro` of the
environment (`ports` names it), never building, installing nor opening an app.

| Key         | What it is                       |
| ----------- | -------------------------------- |
| `framework` | `expo` or `react-native`         |
| `cpu`       | the cores it takes while it runs |
| `memory`    | the memory it takes at most      |

### app

The mobile app of the repository, which Colony alone builds and installs on the devices.

| Key          | What it is                                                                                               |
| ------------ | -------------------------------------------------------------------------------------------------------- |
| `id.ios`     | the bundle id of the app on an Apple device (`com.example.app`)                                          |
| `id.android` | the package name of the app on Android (`com.example.app`)                                               |
| `scheme`     | the scheme of its deep links (`example`), by which the development client of Expo opens metro on Android |
| `ios`        | the build of the app for an Apple simulator: the target `app-ios`                                        |
| `android`    | the build of the app for an Android emulator: the target `app-android`                                   |
| `bundle`     | its frozen JavaScript bundle: the targets `bundle-ios` and `bundle-android`                              |

The build of a platform has its `build` (the line of shell that builds it), its `output` (the
`.app` or the `.apk` it makes, in the worktree, `${output}` in its line), its `key` (a command
printing what says when its output can be reused: the fingerprint of its native sources,
`pnpm exec fingerprint fingerprint:generate --platform ios | jq -r .hash`; required), and its `cpu`
and `memory`. An app needs its `metro` section. The ids and the scheme are held to their strict
patterns: the tools of a device read some of them through a shell.

`bundle` is the bundle a release of the app holds, built by Expo (`expo export:embed`) or React
Native (`react-native bundle`), as `metro` says, into `node_modules/.cache/colony/bundle-<platform>`:
its `inputs`, the patterns of the files it is built from (required), and its `cpu` and `memory`.
The `EXPO_PUBLIC_*` variables it inlines are part of its key. Each is a target, built once for its
key, then reused (docs/builds.md).

### devices

The profiles of the simulators and emulators the repository works on, named in lowercase letters,
digits and dashes (docs/devices.md).

| Key           | What it is                                                                                      |
| ------------- | ----------------------------------------------------------------------------------------------- |
| `platform`    | `ios` or `android`                                                                              |
| `model`       | the model of an Apple simulator (`iPhone 17`); required on iOS                                  |
| `runtime`     | the runtime of an Apple simulator, exact (`iOS 26.1`); required on iOS                          |
| `image`       | the system image of an emulator, arm64 (`system-images;android-36;google_apis;arm64-v8a`)       |
| `profile`     | the hardware of an emulator (`pixel_9`); `pixel_7` by default                                   |
| `permissions` | what the app is granted: `location`, `notifications`, `camera`…, or `android.permission.<NAME>` |
| `keep`        | the services of an Apple simulator its tests need, which slimming leaves on (`store`, `web`)    |
| `default`     | the profile a request naming none takes, one per platform                                       |

A platform needs the build of the app for it.

### cleanup

| Key         | What it is                                                                            |
| ----------- | ------------------------------------------------------------------------------------- |
| `paths`     | build folders Colony may empty in an idle environment when the disk runs low (`dist`) |
| `on_stop`   | commands of the repository run once the processes of an idle environment stopped      |
| `on_remove` | commands of the repository run before an environment is removed, two minutes each     |

Colony empties only a folder of `paths` git ignores and tracks nothing in. A command of `on_stop`
or `on_remove` runs two minutes at most; one that fails is logged, and blocks nothing.

### git

| Key          | What it is                                                                       |
| ------------ | -------------------------------------------------------------------------------- |
| `hooks`      | the folder of the hooks of the repository (`.husky`), which its environments run |
| `lfs`        | its clone needs Git LFS                                                          |
| `submodules` | its clone needs its submodules                                                   |

Without `hooks`, no hook runs in an environment.

### pnpm alone

pnpm alone installs and runs the packages of a repository: `colony validate` refuses `npm`, `npx`
and `yarn` in every line Colony runs (the install, its `after` and `update`, the commands, the
commands of `cleanup`). Use `pnpm install`, `pnpm exec` and `pnpm dlx`.

## Keys that come later

The schema has them, and a later version of Colony runs them; until then `colony validate` refuses
each, with its line (`NOT_YET_SUPPORTED`).

| Key                  | What it is                                    |
| -------------------- | --------------------------------------------- |
| `isolation: per-env` | a `container` given to each environment apart |
