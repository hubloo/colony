# Go style

## Layout

```
main.go             the one binary: declares the program and its commands, no logic
internal/app/       assembles the modules of the service, serves it (colony serve)
internal/config/    the env-tagged configuration of the service and of the command line
internal/<domain>/  module.go when it gives Fx something, the code of the domain, mocks/
pkg/client/         the public Go client of the service
pkg/gen/            the Go code generated from proto/, public for pkg/client and its users
pkg/kit/            the shared kit: cli, config, logger
pkg/version/        the build metadata, set by -ldflags or read from what go install records
```

`main.go`, at the root of the module, is the one Go file there and the one binary: it is what makes
`go install github.com/hubloo/colony@latest` give a command named `colony`. Never add a `cmd/`
directory, nor another binary.

## Fx

- One `var Module = fx.Module("<name>", ...)` per package that gives Fx something: a constructor,
  a lifecycle hook. A package that gives Fx nothing (a reader of a file, pure functions) has no
  module.
- Constructors are named `New<Thing>` and return the interface.
- The package that owns a resource registers its lifecycle hooks.

## Interfaces and implementations

- The interface is exported and named after its role (`Registry`, `Transport`); its
  implementations are unexported and named after their technology.
- Receivers use a full name (`s *socket`).
- `ctx context.Context` is the first parameter of anything that does I/O or can block.

## The command line

- `main.go` lists the commands; each package that owns one builds its `*cobra.Command`.
- A command writes to the writers cobra gives it, never to `os.Stdout`.
- The exit codes: 0 done, 1 the command failed, 2 refused, 3 a wait given up, 4 a problem of the
  Mac. A command ends with a `*cli.ExitError` (`pkg/kit/cli`) for a code other than 1.

## HTTP

The API is served by `net/http` on the configured transport. Routes are versioned in their path
(`/v1/…`).

## Errors

- Domain errors are sentinel values whose text is a stable `SCREAMING_SNAKE_CASE` code.
- Check with `errors.Is` / `errors.As`; wrap with `fmt.Errorf("context: %w", err)`.

## Logging

- `zerolog.Logger` is injected through Fx; the global logger is forbidden.
- Log fields, not formatted strings. Never log a key, a token, or the value of a variable a caller
  passes (config.md).

## Enforced by the linter

`golangci-lint` forbids reading the environment outside `pkg/kit/config`, `fmt.Print*`, the global
logger, and imports of `internal/` from `pkg/`.
