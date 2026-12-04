# API evolution

The schema in `proto/colony/v1` is read by clients and services of different ages: the command line
of one version may talk to the service of another, and a program built with an older public client
(`pkg/client`) to a newer service. Every change keeps both readable.

## Versions

- The routes are versioned in their path (`/v1/…`) and their messages in their package
  (`colony.v1`).
- `/v1/version` gives the version of Colony and the one of its API. A client refuses an API it does
  not know, and says so, rather than misread it.

## Additive changes only

- A new field is always optional, and its zero value means what an older peer already did: an
  empty string, a zero or an unspecified enum value is the sensible default, never a new behavior.
- A new enum value is ignored by an older peer, which falls back to the unspecified value.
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
messages in `colony.v2`. `/v1` keeps being served during a transition, until no supported client
uses it.

## Checked in CI

`buf breaking` runs in CI on pull requests: it compares the schema with the one of the branch the
pull request merges into, with the `WIRE_JSON` rules of `buf.yaml`, so the binary encoding and the
JSON one both stay readable.
