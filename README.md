# Colony

Run many coding agents on one Mac without slowing it down.

Colony gives each agent its own workspace, shares clones and caches between them, and runs
their installs, builds and tests through one queue sized to your Mac.

## Requirements

- macOS: Colony is built for the Mac alone, and runs on no other system.
- Go 1.27.1 or later, to install it.

## Install

```sh
go install github.com/hubloo/colony@latest
colony version
```

Go puts the command in the binaries folder of your Go workspace: add that folder to your `PATH` if
your shell does not find `colony`.

## Contributing

Start with [the guide for contributors](AGENTS.md): it explains how the repository is organized,
the everyday commands, and the conventions to read before you change a topic.

## License

Colony is licensed under the [Apache License, Version 2.0](LICENSE).
