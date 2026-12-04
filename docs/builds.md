# Builds

A target is built once for its key, then reused: a target of `builds`, in any language, the app of
a platform (`app.ios`, `app.android`: the targets `app-ios` and `app-android`) and its frozen
JavaScript bundle (`app.bundle`: `bundle-ios` and `bundle-android`, built by `expo export:embed` or
`react-native bundle` into `node_modules/.cache/colony/bundle-<platform>`). colony-yaml.md lists
their keys.

## Its key

The key of a target holds:

- what builds it: its line as it runs, its output, its inputs, its key command and the variables
  it names;
- the toolchains its repository pins (`toolchain`), as they are found on the Mac, never only as
  they are pinned; a tool the repository does not pin is not in it;
- the Mac: its system and its architecture alone (`darwin`, `arm64`), not the version of macOS;
- the values of the variables it names (`env`: a name, or a prefix ending with `*`; a bundle names
  `EXPO_PUBLIC_*`, which it inlines);
- the output of its `key` command, a fingerprint of what it is built from
  (`pnpm exec fingerprint fingerprint:generate --platform ios | jq -r .hash`, the hash alone), or
  else the content of the files its `inputs` match, as git sees them: the files it tracks as they
  are, and the new ones it does not ignore. A link counts as the path it holds.

A file git ignores is in no key: the `.env` files Expo reads, and inlines in a bundle, are not, nor
is anything a build reads out of the repository. What changes a build and is not in its key is in
its `env` (the variables it names), its `inputs` or its `key` command. The line of a build names
`${cpu}` and `${output}` alone, never what is the environment's own (`${env.path}`, `${ports.…}`,
`${changed.…}`): `colony validate` refuses it, and a value of the environment in a line makes a key
of no other environment.

A key command that fails fails the build, with its output. A worktree with a submodule that has
changes of its own has no key: its target is built, never reused nor kept.

## base/ builds them

After each move of the default branch, `base/` builds every target of its repository, in the
background and at the lowest priority of the queue, and keeps each output in `builds/` of the
repository, under its key; a key kept already is not built again. A target that fails is logged,
and its environments build their own.

- An environment asking a target whose key `base/` kept gets the output cloned into its worktree
  (APFS: in a moment, sharing the blocks until either side writes them; a copy on another volume),
  in place of what was there, and says so in its output and its log:

  ```
  [colony: bin/server reused, base/ built it 2h0m0s ago for the same key 3f2a9c1e0b7d: nothing built again]
  ```

- What an environment builds is its own, never kept for the others: a worktree an agent writes
  never feeds another. `base/` builds with caches of its own (`cache-trusted/`), which no
  environment writes (commands.md).
- A pass of `base/` holds the buffer it builds in: no pass of `base/` prepares that buffer until it
  lets it go (environments.md). Once `base/` moved to the other buffer, a pass still building in
  the one it left is stopped, its commit no longer the last; one pass of a repository runs at a
  time.
- The key of an output is computed again once it is built: an output is kept only when its files
  did not change while it was built, never under a key that does not describe it.
- The output of a target is removed before it builds, in `base/` as in an environment: `base/`
  keeps the files git ignores from one commit to the next, and what a build left before is never
  passed off as what it made. A build that ends well without its `output`, or with an output that
  is a link or under one, fails: nothing out of the worktree is ever kept. An output is never the
  worktree itself, nor removed or cloned through a link of the worktree.
- A clone that fails (the volume full) makes the environment build its own.

## Asking a target

`colony build <target>` builds a target, or clones it from `base/`. A command names the targets it
needs in its `builds`, built first: the command runs only once they are there. A step of `check`
may be a target. A build has 45 minutes, its key command 5.

## Cleanup

A build unused for 14 days goes; with less than 20 % of the volume free, every one but the last
used of its target (`colony gc`, environments.md).
