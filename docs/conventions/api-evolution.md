# API evolution

The schema in `proto/colony/v1` is read by clients and services of different ages: the command line
of one version may talk to the service of another, and a program built with an older public client
(`pkg/client`) to a newer service. Every change keeps both readable.

## The API

- The schema is in `proto/colony/v1`, one file per service, linted by buf (`STANDARD`); the Go
  code generated from it is in `pkg/gen`, public, for `pkg/client` and the programs that import it.
  Each route is an RPC of a service whose `google.api.http` option names its method and path.
- An answer is JSON by default, with the names of the schema (`api_versions`) and every field,
  set or not; binary protobuf for a request whose `Accept` asks for `application/x-protobuf`.
- An answer that is not a success carries an `Error`: a stable code in `SCREAMING_SNAKE_CASE`
  (`NOT_FOUND`, `METHOD_NOT_ALLOWED`) and a sentence.
- A route that streams (`/v1/events`, and the output of a run) answers with one JSON message per
  line (`application/x-ndjson`), each flushed as it is written. Its messages are a `oneof` of
  frames: a first frame that tells the stream is live, the frames of what streams, and a last
  frame for an end the client must tell apart from the service going away (`Dropped`).
- The routes served today are those of the table of docs/service.md: the version, the events, the
  runs (`POST /v1/runs`, `/v1/runs/wait`, streams whose first frame, `accepted`, names the run),
  the queue, the environments, the repositories, the fetches of a shared root (`GET /v1/fetches`, a
  stream whose first frame, `fetcher`, names the client), the cleanup, the database and the
  processes of an environment, the calls of its mocks and the names of its generated values, and the
  actions on its devices (`POST /v1/devices`, a stream whose first frame, `accepted`, names the
  environment).

## Versions

- The routes are versioned in their path (`/v1/…`) and their messages in their package
  (`colony.v1`).
- `/v1/version` gives the version of Colony and the versions of the API it serves
  (`api_versions`). The public client (`pkg/client`) reads it before its first request, again
  after it started the service and when the hello of a stream tells that the service started
  again, and refuses a service whose list lacks its own version (`INCOMPATIBLE_API`), saying which
  version each side speaks, rather than misread it.

## Additive changes only

- A new field is always optional, and its zero value means what an older peer already did: an
  empty string, a zero or an unspecified enum value is the sensible default, never a new behavior.
- A new enum value is ignored by an older peer, which falls back to the unspecified value.
- A new frame of a stream, or a new kind of event, is a new case of its `oneof`: an older client
  reads it as a frame or an event of no kind, and skips it. The public client reads every message
  with `DiscardUnknown`, so that the fields a newer service adds never fail it.
- A field whose absence differs from its zero value is `optional` (presence is tracked).
- A JSON field a request has that the service does not know is ignored, so that a newer client still
  reaches an older service; but a route that would then answer that something changed while nothing
  did, as one that updates settings, refuses it (`INVALID_ARGUMENT`). Binary protobuf ignores
  unknown fields everywhere.

## Never delete

- A field, an enum value or a message is never removed nor renamed: it is deprecated, then its
  number and its name are reserved (`reserved 6; reserved "workspace";`) so they are never reused.
- A field never changes its type or its number.

## Breaking changes

A change that cannot be additive is a new version of the API: new routes under `/v2/…` and new
messages in `colony.v2`, and `v2` added to `api_versions`. `/v1` keeps being served during a
transition, and `v1` kept in the list, until no supported client uses it.

## Checked in CI

`buf breaking` runs in CI on pull requests: it compares the schema with the one of the branch the
pull request merges into, with the `WIRE_JSON` rules of `buf.yaml`, so the binary encoding and the
JSON one both stay readable.
