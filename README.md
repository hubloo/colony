# Colony

**Colony — all your coding agents on one Mac, organized like a colony.**

- **Each agent has its place**: its own worktree from one shared clone, its installs ready in
  seconds.
- **Nothing is done twice**: one clone per repository, one cache per tool, each build made once
  and reused.
- **Every run takes its turn**: installs, builds and tests go through one queue sized to your Mac,
  so ten agents finish sooner than ten agents fighting.

> **Status: under construction.** Colony is built in the open, piece by piece. Today the command
> only prints its version: nothing here is ready to run your agents yet.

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
