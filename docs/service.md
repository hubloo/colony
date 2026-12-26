# The service

Colony is one program, `colony`. `colony serve` is its service: it runs all the time, one per root,
and owns what lasts. Every other command is a client of the service, over a Unix socket, through
the public Go client any other program uses too (`github.com/hubloo/colony/pkg/client`).

You never have to start the service yourself: a command that needs it starts it when it does not
run. Starting it with your session is an option (`colony service install`, below).

## The files of the service

The service keeps its own files in the `colony/` folder of the root (`COLONY_ROOT`, `~/.colony` by
default; docs/conventions/config.md), which only you can open (`0700`), unless you share the root with
a group (docs/shared-root.md):

| File           | What it is                                                                   |
| -------------- | ---------------------------------------------------------------------------- |
| `colony.sock`  | the Unix socket the service listens on, which only you can open (`0600`)     |
| `colony.lock`  | the lock of the root, held by the service while it runs, with its pid        |
| `colony.log`   | the output of the service a command or your session started                  |
| `start.lock`   | the lock a command holds while it starts the service                         |
| `generated/`   | the values generated for colony.yaml, one file per workspace (`0600`)        |
| `mocks.secret` | the secret the URLs of the mocks are keyed with (`0600`), made once and kept |

The path of a Unix socket is at most 103 bytes on macOS: a root whose `colony/colony.sock` would be
longer is refused (`INVALID_ROOT`). Keep the root short; `~/.colony` always fits.

## One service per root

The service locks `colony.lock` as it starts and keeps it locked until it stops; the kernel lets it
go if the service dies. A second `colony serve` on the same root is refused, and ends with exit
code 2:

```
colony: another colony service (pid 41235) is running on /Users/you/.colony: SERVICE_RUNNING
```

A socket left behind by a service that died is replaced by the next one. A socket that still
answers is never replaced, even by a service that holds the lock: something else serves there.

## Starting on its own

When nothing answers on the socket (the socket is missing, or a service that died left it), a
command:

1. takes `start.lock`, so that commands starting at once start one service: the others find it
   answering once they hold the lock;
2. runs `colony serve`, the same `colony` executable, detached in a session of its own so that it
   outlives the command and the terminal, with `COLONY_ROOT` set to its root, its output appended
   to `colony.log` (moved to `colony.log.1` once past 10 MB);
3. waits for the socket to answer, up to 30 seconds, then sends its request.

A service that exits as it starts makes the command fail at once, naming the log. A service
refused because another holds the root (one stopping, or one your session started at the same
moment) makes the command wait for that one, and start one again if it stopped instead.

`colony version` starts nothing: it prints the version of `colony`, then the one of the service and
of its API when the service runs, or `service not running`.

```
$ colony version
colony v0.1.0 (0123456, go1.27.1)
service v0.1.0 (0123456, go1.27.1), API v1
```

## Stopping

The service stops on `SIGTERM` or `SIGINT`: it ends the streams it serves, removes its socket, clears
its pid from `colony.lock`, lets the root go and logs `stopped`. The one process that holds
`colony.lock` open is the service, which `lsof` names:

```sh
lsof -t ~/.colony/colony/colony.lock | xargs kill
```

Ask `lsof` rather than read the pid in the file: a service that died leaves its pid there, which
may be that of another process by then. The next command starts the service again.

## Starting with your session

```sh
colony service install
colony service uninstall
```

`colony service install` writes a LaunchAgent, `~/Library/LaunchAgents/io.github.hubloo.colony.plist`,
which launchd loads at each login: it runs `colony serve` on the root of the configuration
(`COLONY_ROOT` written in the job), the `colony` that ran the install, with its output appended to
`colony.log`. Nothing is loaded now: the service that runs keeps running, and your next session
starts it. launchd does not keep it alive: if it stops, the next command starts it again, as it
does without the LaunchAgent. Install again after you move `colony` or change the root.

`colony service uninstall` removes the LaunchAgent; a service that runs keeps running.

## The API

The API is HTTP on the socket, its routes versioned in their path (`/v1/…`), its messages defined in
protobuf (docs/conventions/api-evolution.md). Any HTTP client that speaks to a Unix socket reaches
it:

```sh
curl --unix-socket ~/.colony/colony/colony.sock http://colony/v1/version
```

| Route                            | Answer                                                                       |
| -------------------------------- | ---------------------------------------------------------------------------- |
| `GET /v1/version`                | the version of the service and the versions of the API it serves             |
| `GET /v1/events`                 | the events of the service, streamed as they happen                           |
| `POST /v1/runs`                  | runs a command of the environment of a folder, streams its output and end    |
| `POST /v1/runs/wait`             | follows again a command of the environment of a folder                       |
| `GET /v1/queue`                  | the queue of the Mac: its budget, what runs and what waits                   |
| `GET /v1/environments`           | the environments, by name                                                    |
| `POST /v1/environments`          | makes an environment                                                         |
| `GET /v1/environments/{name}`    | an environment                                                               |
| `POST /v1/environments:find`     | the environment whose worktree holds a folder                                |
| `DELETE /v1/environments/{name}` | removes an environment; `?discard=true` loses the work it holds              |
| `POST /v1/repositories`          | clones a repository, then makes its `base/` in the background                |
| `POST /v1/repositories:sync`     | fetches a repository, then moves its `base/` in the background               |
| `GET /v1/fetches`                | the fetches a client runs for a shared root, streamed (docs/shared-root.md)  |
| `POST /v1/fetches:end`           | tells how a fetch a client ran ended                                         |
| `POST /v1/gc`                    | removes what the root no longer needs, or lists it (`dry_run`)               |
| `GET /v1/du`                     | what the root holds, and the free space of its volume                        |
| `POST /v1/database`              | an action on the database of the environment of a folder (`colony db`)       |
| `POST /v1/processes:start`       | starts processes of the environment of a folder, answers once they are ready |
| `POST /v1/processes:list`        | the processes the environment of a folder started (`colony ps`)              |
| `POST /v1/processes:log`         | the end of the log of a process (`colony logs`)                              |
| `POST /v1/processes:stop`        | stops processes of the environment of a folder                               |
| `POST /v1/mocks:calls`           | the calls of the mocks of the environment of a folder (`colony mock calls`)  |
| `POST /v1/mocks:clear`           | forgets the calls of the mocks of the environment of a folder                |
| `POST /v1/generated:list`        | the names of the values generated for the environment of a folder, never one |
| `POST /v1/generated:rotate`      | makes a value generated again at its next need (`colony generated rotate`)   |
| `POST /v1/devices`               | an action of `colony device` for the environment of a folder, streamed       |

The messages of each route are in `proto/colony/v1`. A request is JSON, or binary protobuf under
`Content-Type: application/x-protobuf`; a field of JSON the service does not know is ignored. An
answer is JSON, or binary protobuf for a request that asks for `application/x-protobuf`. An answer
that is not a success carries an error: a stable code, a sentence, and the exit code of `colony`
it stands for (`exit_code`). Its status says how to take it: a 4xx a request refused as it is
(`404` what the Mac does not have, `409` what its state refuses now, `422` what ran and failed,
`400` the rest), `504` a wait given up, a 5xx a problem of the Mac.

```json
{ "code": "NOT_FOUND", "message": "no route /v1/nothing" }
```

### Runs

A run answers with a stream, as the events do: one JSON message per line. Its first line,
`accepted`, tells that the stream is live and names the run (`run_id`, which the events of its
commands carry, unique across the starts of the service). The output of the command comes as it is
written, valid UTF-8 (a byte that is not is replaced; the log keeps them all), then one last line:
its `end`, or, once the `wait` of the request elapsed (90 seconds by default), a `pending` saying
where the command is and where its output stopped (`offset`). The command keeps running in the
service, in its place, whatever becomes of the request: `POST /v1/runs/wait` follows it again,
from where the last answer stopped, or from the `from` it gives (0 for the whole output the service
keeps, its last megabyte). Two followers at once each get the whole output from where they start,
and output is counted given only once written to a follower. An answer that ends without a last
line comes from a service that stopped, and the command with it.

```sh
curl --unix-socket ~/.colony/colony/colony.sock http://colony/v1/runs \
  -d '{"folder":"/Users/you/.colony/repos/acme/api/envs/fix-login","command":"test","args":["-v"]}'
```

```
{"accepted":{"run_id":"run-mx8ud9ol-12","environment":"fix-login","command":"test"}}
{"output":{"text":"ok  \tacme/api/auth\t0.412s\n"}}
{"end":{"results":[{"name":"test","exit_code":0,"duration":"2.4s","log":"…/logs/fix-login/test.log","started":true}],"exit_code":0,"run_id":"run-mx8ud9ol-12"}}
```

The `end` holds a result for each command the run ran (its install first when it needed one, each
step of `check`), and the exit code of `colony` for the run (commands.md); a run refused before it
started ends at once, its `error` set. The variables a caller passes (`passed`) stay in memory, for
that run alone.

### Devices

`POST /v1/devices` runs an action of `colony device` (`lease`, `release`, `ls`, `open`,
`reinstall`, `shot`, `logs`, `location`, `ui`, `tap`, `type`, `swipe`, `press`) for the environment
of a folder, on the device of the profile it names (`name`; the default one when empty). A lease
boots a device and builds the app, for minutes: the answer is a stream, its first line `accepted`
once the environment is found, then what the action tells as it goes (`output`), then its `end`:
what it gives (`text`), or its `error` and the exit code of `colony device` it stands for. An action
refused before it started (no environment there, a `colony.yaml` that does not read) ends at once.
A lease, and a new install (`reinstall`), is the service's: every request for the same device joins
it, and once the `wait` of the request elapsed (90 seconds by default), or the caller left, the
answer ends with `LEASE_GOES_ON` (exit code 3), the lease going on; the same request asked again
follows it again, from what it told since the last answer (devices.md). Any other action is the
request's: a caller that leaves stops it.

```sh
curl --unix-socket ~/.colony/colony/colony.sock http://colony/v1/devices \
  -d '{"folder":"/Users/you/.colony/repos/acme/app/envs/fix-login","action":"tap","args":["Sign in"]}'
```

```
{"accepted":{"environment":"fix-login"}}
{"end":{"text":"tapped Button \"Sign in\" id=sign-in at 196,640\n","error":null,"exit_code":0}}
```

A run of a command naming `devices` takes the profile its request names (`on`), else the first the
command names.

### The events

`GET /v1/events` answers with a stream: one JSON message per line (`application/x-ndjson`), each
written as soon as it is known.

```
{"hello":{"version":"v0.1.0","started":"2026-12-04T09:00:00Z"}}
{"event":{"time":"2026-12-04T09:01:12Z","run_started":{"run":{"id":"run-1","environment":"fix-login","command":"test"}}}}
```

- The first line is a `hello`: the service listens for this subscriber, and every event published
  from then on reaches it. `started` tells when the service started: when it changes, the service
  started again, and what a subscriber knew of its state is gone.
- Then each `event`, in the order it happened: an environment created (once ready) or removed, a
  run queued, started or ended, the queue after it changed. A run is a command asking for its
  place: a step of `check`, an install, the install of `base/` each are one. Its `id` is the same in
  its events and in the snapshots of the queue; a run given its success again from the cache of
  results is told its end alone. `run_ended` says how it ended (`outcome`: `RUN_OUTCOME_SUCCEEDED`,
  `_FAILED`, `_CACHED`, `_TIMED_OUT`, `_REPLACED`, `_GAVE_UP`, `_STOPPED`, `_ERROR`), its exit code
  and how long it ran. A `queue_snapshot` holds what runs and what waits, in order, each with its
  cores, its memory and since when, and the budget of the Mac and what of it is used.
- A subscriber that does not read as fast as the events come is dropped rather than holding back
  the service: the service keeps 1024 events for each subscriber, and gives up on a line it cannot
  write within 10 seconds. A subscriber that fell behind receives `{"dropped":{}}` as its last line;
  it subscribes again.
- The stream ends when the service stops.

A line of a kind a client does not know, from a newer service, is skipped.

## The Go client

```go
c, err := client.New(client.Options{
	Program: colonyPath, // the colony executable that starts the service; empty never starts it
})
if err != nil {
	return err
}
version, err := c.Version(ctx)
```

The client reads `/v1/version` before its first request, again after it started the service, and
again when the hello of the events tells that the service started again since the last one it
read. It refuses a service that does not serve its API (`INCOMPATIBLE_API`), saying which API each
side speaks. A program that keeps running once done with a client calls `Close`, which lets go of
the connections it keeps open. `Events` subscribes to the events and returns once the service listens; `Next` reads them
one by one, and says why the stream ended: the subscriber was dropped, the service went away, or
the context ended.

The client has a method per route, and is what the command line uses:

```go
answer, err := c.Run(ctx, client.RunOptions{Folder: worktree, Command: "test"}, os.Stdout)
switch {
case errors.Is(err, client.ErrServiceLost): // the service stopped, and the command with it
case err != nil: // client.ExitCode(err) is the exit code colony gives it
case answer.Pending != nil: // it goes on: c.Wait follows it again
default: // answer.End: its results, its error, its exit code
}
```

`Run` and `Wait` write the output to a writer as it comes (nil writes it nowhere), and tell the
first line, which names the run, to `Accepted` as soon as it comes; `Wait` follows from `From` when
set. `Queue`, `Environments`, `CreateEnvironment`, `Environment`, `FindEnvironment`,
`RemoveEnvironment`, `AddRepository`, `SyncRepository`, `CollectGarbage`, `DiskUsage`, `Database`
(its result and the output of what it ran, apart), `StartProcesses`, `Processes`, `ProcessLog` and
`StopProcesses` take the request message of their route and answer its messages; so do
`MockCalls`, `ClearMockCalls`, `Generated` and `RotateGenerated`. `Device` writes what an action on
a device tells to a writer as it comes, and answers its end. `RunOptions.On` names the device a run
naming `devices` runs on. `Options.Fetch` is how the client fetches for the service of a shared root
(docs/shared-root.md). An error the service answers is an `*APIError`, its status, its code and its
sentence; `errors.Is` matches it to an error whose text is its code.
