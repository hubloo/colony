# The service

Colony is one program, `colony`. `colony serve` is its service: it runs all the time, one per root,
and owns what lasts. Every other command is a client of the service, over a Unix socket, through
the public Go client any other program uses too (`github.com/hubloo/colony/pkg/client`).

You never have to start the service yourself: a command that needs it starts it when it does not
run. Starting it with your session is an option (`colony service install`, below).

## The files of the service

The service keeps its own files in the `colony/` folder of the root (`COLONY_ROOT`, `~/.colony` by
default; docs/conventions/config.md), which only you can open (`0700`):

| File          | What it is                                                               |
| ------------- | ------------------------------------------------------------------------ |
| `colony.sock` | the Unix socket the service listens on, which only you can open (`0600`) |
| `colony.lock` | the lock of the root, held by the service while it runs, with its pid    |
| `colony.log`  | the output of the service a command or your session started              |
| `start.lock`  | the lock a command holds while it starts the service                     |
| `generated/`  | the values generated for colony.yaml, one file per workspace (`0600`)    |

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

| Route             | Answer                                                           |
| ----------------- | ---------------------------------------------------------------- |
| `GET /v1/version` | the version of the service and the versions of the API it serves |
| `GET /v1/events`  | the events of the service, streamed as they happen               |

An answer is JSON, or binary protobuf for a request that asks for `application/x-protobuf`. An
answer that is not a success carries an error: a stable code and a sentence.

```json
{ "code": "NOT_FOUND", "message": "no route /v1/nothing" }
```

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
- Then each `event`, in the order it happened: an environment created or removed, a run queued,
  started or ended, the queue after it changed.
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
