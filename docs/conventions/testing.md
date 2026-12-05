# Testing

- Every change comes with its tests. Go keeps 90 % of statements covered (`make test`, which runs
  `scripts/coverage.sh`); `main.go`, the generated code and the contract suites are left out.
- testify, the race detector, `t.Context()`, temporary directories (`t.TempDir()`, or
  `os.MkdirTemp("/tmp", …)` when a Unix socket needs a short path).
- `go test ./...` passes on the Mac of any contributor with nothing to set up. No test depends on a
  variable of the environment a developer would set (a test sets its own, with `t.Setenv`), on the
  network, or on the load of the machine: a test waits for a signal of the work it waits for, never
  a sleep, under a bound a busy machine never reaches. Two tests never share a name outside their
  temporary directory.
- The git of a test runs without the `GIT_*` variables of whoever runs the tests (`gittest.Exec`,
  `worktreetest.Git`, `worktreetest.Environ`): `git rebase --exec` or a hook sets `GIT_DIR`, which
  would make it commit into, or reconfigure, the repository of Colony itself.
- Each interface has a contract suite that every implementation runs: a package
  `internal/<domain>/<domain>test` next to the interface whose `Run` takes a constructor.
- The contract suites are left out of the coverage, since the tests of the implementations run
  them, and listed one by one in `scripts/coverage.sh`: `agenthook/agenthooktest`,
  `autostart/autostarttest`, `cloner/clonertest`, `confinement/confinementtest`, `device/devicetest`,
  `doctor/doctortest`, `env/envtest`, `event/eventtest`, `generated/generatedtest`, `git/gittest`,
  `machine/machinetest`, `proc/proctest`, `run/runtest`, `services/servicestest`, `tool/tooltest`,
  `toolchain/toolchaintest`, `transport/transporttest`, `userenv/userenvtest`, `worktree/worktreetest`.
  A new suite is added to that list and to this one; any other test helper counts.
- A test that needs the program itself (a client starting the service, the end-to-end test of
  `internal/app`) builds `colony` once for its package, into a short temporary folder, with the
  race detector when the tests run with it, and stops every service it started before it ends.
- A test of the routes, or of a command that asks the service, serves them with
  `internal/api/apitest`: the routes of the parts it gives, or a whole service of a temporary root
  (`NewService`), for the real client.
- A domain is tested against the mocks of its interfaces (`make generate`) or a fake of its own; an
  implementation is tested against the real tool it drives (git, a clone of APFS) in a temporary
  directory.
- A test that drives containers runs on the engine of the Mac (OrbStack, Docker) when it holds the
  image the test needs, and skips otherwise: it never downloads an image, and removes every
  container it starts.
- `scripts/release.sh` is tested by `scripts/release_test.sh` (`colony run test:release`): each test
  replays a history on a throwaway repository, with a bare origin and a fake `gh`, and drives the
  questions of the script with `expect`. It runs with `/bin/bash`, the bash 3.2 of macOS.
- CI runs the tests on macOS, each job within two minutes.
- Before pushing: `make lint` and `make test`.
