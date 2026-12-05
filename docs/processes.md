# Processes

A process of `processes` (an API, a worker) is run by the service of Colony, never by the agent: in
a process group of its own, in the worktree of its environment, with the variables of `env`, its
output appended to `logs/<environment>/<process>.log` of its repository. Its line runs as the line
of a command does (commands.md): the environment of the user, the caches of the tools, the
toolchains its repository pins, the confinement of the Mac.

## Starting and stopping

- `colony start [process]` starts one, or all those of `start: auto` (the default), the processes
  of the dependencies first, and returns once each is ready: its `ready` path answers 2xx or 3xx on
  its port, or its `ready: log "…"` line is in what it wrote since it started (never in what a run
  before wrote), within 2 minutes (`PROCESS_NOT_READY`, with the end of its log). One without
  `ready` is ready once started. A process already starting or ready is left as it is.
- A command naming `processes` starts them first the same way, and runs once they are ready; so
  does a command naming `${deps.…}`, which starts those of its dependencies.
- `colony ps` lists them: their state (`starting`, `ready`, `stopped`, `crashed`), their address
  (`http://localhost:<port>`), how many times they were started again, their log, and why a crashed
  one crashed.
- `colony logs <process> [-n lines]` prints the end of its log, 100 lines by default.
- `colony stop [process]` stops one, or all of them: its whole group (SIGTERM, then SIGKILL five
  seconds later), and everything it started out of its group, found by the mark of its runs
  (`COLONY_RUN`). One still waiting for its place in the queue gives up its wait and never starts.
- A start goes on when whoever asked for it leaves: only its wait ends. One asked while the process
  stops starts it again once it stopped; one asked while it starts again after an exit waits until
  it is ready again.

A name unknown to its `colony.yaml` is refused (`UNKNOWN_PROCESS`, naming those it has), and so is
one of `start: never` (`PROCESS_NEVER_STARTS`).

## On the database of a run

A command with `database: fresh` runs on a database of its own (services.md), and so do the
processes it names: an API its e2e suite calls reaches the copy the suite runs on.

- Once the copy is made and migrated, the processes of the dependencies start, on their own
  databases, as for any command naming processes; then each process the command names is stopped
  when it runs, started again with the variables of the run, its `${services.<db>.*}` naming the
  copy, and the run starts once each is ready. It keeps its name, its port and its log
  (`colony ps`, `colony logs`).
- Once the run ends, well or not, they are stopped; those that ran before it start again with the
  variables of the environment, the end of the run not waiting for them to be ready, and those
  started for the run alone stay stopped.
- One run of an environment at a time has its processes on a database of its own: another, of
  another command, waits until the first put them back. A command of the environment asking for
  one of them meanwhile finds it running, on the copy.

A command naming `processes` without `database: fresh` starts them on the database of its
environment, before it waits for its place; a `check` starts those of its steps the same way, but
for a step with `database: fresh`, whose run starts its own.

## In the queue of the Mac

A process takes its place in the queue of the Mac (machine.md) before it starts, and holds it until
it stops: its memory, and half a core at most, since it waits more than it works. A run asking more
than what the processes and the devices leave is given what they leave once nothing else runs,
rather than waiting for them.

## Exiting unasked

A process that exits unasked is started again, 3 times in 5 minutes at most; past that it is
`crashed` (`PROCESS_CRASHED`), with the end of its log. Before it starts again, and when it is
declared crashed, what its run started goes with it: its group, and what left its group, by the
mark of the run. A crashed process stops with what every run of it marked, and gives its place
back. A process that never gets ready is crashed too, stopped the same way, and not started again.

## Stopping on their own

The processes of an environment stop, and give their places back:

- when the environment ran no command of Colony for 30 minutes: an environment is busy while one of
  its commands runs or waits for its place, however long ago it was asked, and for 30 minutes after
  its last command ended or its last request came. The commands of `cleanup.on_stop` of its
  `colony.yaml` then run, two minutes each; one that fails is logged and blocks nothing;
- before `colony env rm` looks at the work of the environment, those of its dependencies with
  them: none starts again until the environment is removed, or kept;
- when the service stops.

## Dependencies

A repository working with another of its workspace (an app and its API) names it in `depends`,
with the processes it runs:

```yaml
depends:
  api: { processes: [web] }
env:
  API_URL: ${deps.api.url}
```

- An environment then holds a worktree of each dependency, of the same owner and workspace, on the
  head of its default branch, detached, its install cloned from its `base/`, its ports named
  `<repo>.<port>` after those of the environment in its block. It is for the agents to read:
  nothing enforces it on a Mac whose agents are trusted, but the changes it holds are taken for its
  processes' and go with the environment, while a commit made there keeps the environment as one of
  its own would (`UNPUSHED_WORK`). Not transitive: what a dependency depends on is not made, and
  a variable of its `colony.yaml` naming `${deps.…}` is left out of its processes. A repository
  never depends on itself.
- A dependency the Mac does not hold (`colony repo add`), of another workspace, without a
  `colony.yaml` or one not declaring the processes named, or whose ports do not fit in the block,
  refuses the environment (`INVALID_DEPENDENCY`, `NO_COLONY_FILE`, `NO_PORTS_LEFT`), leaving
  nothing of it.
- Its processes run in its worktree, with the variables of its own `colony.yaml`, known as
  `<repo>/<process>` (`colony logs api/web`, its log `logs/<environment>/api-web.log` of the
  dependency), and start before those of the environment, before an app opens on a device
  (devices.md), and before a command naming `${deps.<repo>.…}`, which is never given a result
  again: what the processes of a dependency answer, its files do not tell.
- `${deps.<repo>.url}` is the address of the first process it runs (`http://127.0.0.1:<port>`),
  `${deps.<repo>.ports.<name>}` a port of it.
