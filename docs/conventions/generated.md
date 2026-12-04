# Generated code

- Never edit generated code by hand: the mocks (`make generate`, mockery, as `.mockery.yml` says),
  and the code generated from `proto/` (buf).
- Generated code is committed, in its own commit, and CI fails when it drifts (`make drift`).
