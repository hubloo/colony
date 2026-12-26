# Repositories and environments

Many agents work in the same repositories at once on one Mac. Colony keeps one clone of each
repository, a warm worktree of its default branch (`base/`), and gives each agent an
**environment**: a worktree of its own on its own branch, its block of ports, its install cloned
from `base/`. Nothing of an environment is shared with another but the clone and the caches.

## The root

Everything Colony keeps lives under its root (`COLONY_ROOT`, `~/.colony` by default,
docs/conventions/config.md):

```
~/.colony/
  tools/                  toolchains and tools Colony installs; tools/shims/, the shims of environments
  colony/                 the state of the service; envs/, the registry of the environments
  cache/, cache-trusted/  the caches of the tools, shared by every repository
  workspaces/<ws>/        the services of a workspace
  repos/<owner>/<name>/
    colony.json           the workspace of the repository
    git/                  the bare clone, fetched by Colony alone
    base -> envs/.base-a  the warm worktree of the default branch
    envs/<env>/           the worktrees of the environments
    logs/<env>/           the output of every command Colony ran for an environment
    homes/<env>/          what tools keep in a home, for one environment alone
    builds/, cache/, cache-trusted/, artifacts/
  .removing/              what is being removed: moved there in one rename, then deleted
```

## Repositories

- `colony repo add <owner/name> [url] [--workspace <ws>]` clones a repository for Colony, from its
  origin (`https://github.com/<owner>/<name>.git` by default): an empty bare repository whose
  origin is that URL, then fetched, so that no local branch is frozen on the day it was added. No
  hook runs in the clone, and no git maintains it on its own. An add whose first fetch fails is
  taken back, to be tried again. The repositories of a workspace share its services (`default`
  when none is named).
- `colony sync <owner/name>` fetches every branch of origin, forgets those origin deleted, and
  records its default branch. Agents do not fetch the shared clone themselves: they ask Colony.
- git reaches origin with the credentials of the user (their credential helper, their ssh agent), or
  with those of the account that asks when several share the root (docs/shared-root.md), and never
  asks on a terminal. Each worktree commits and signs as the git configuration of the user says.
- Every write of a clone (a fetch, its configuration, a worktree added or forgotten, a branch
  deleted) takes the lock of its repository: two never race on the lock files of git. Syncs asked
  at once fetch once: a sync waiting for another is done by it when that one started after it was
  asked. The configuration of a clone is written only for what changed.
- A lock file git left in a clone unchanged for ten minutes was left by a git that was killed, and
  would make every later git fail: `colony sync` and `colony gc` remove it, and say so.
- Colony maintains each clone every hour (`colony gc` too): its loose objects packed and its packs
  repacked incrementally, under the lock of its repository.

## base/

`base/` is a link to one of two worktrees of the default branch, `envs/.base-a` and
`envs/.base-b`: a new commit is prepared in the one `base/` does not link to, installed, then
swapped in by one rename of the link, so that an environment made meanwhile reads the old one or
the new one, never half of either. One pass of `base/` runs at a time for a repository. An
environment cloning its install from `base/` resolves it to its buffer once, and holds that buffer
while it clones: no pass prepares a buffer an install is cloning from. The pass building the targets
of `base/` (builds.md) holds the buffer it builds in the same way, until it ends or `base/` moves
on, which stops it; so does a pass building the templates of the databases (services.md), until
it ends.

The service keeps `base/` on the default branch: it fetches every repository at its start and every
five minutes (never on a shared root, docs/shared-root.md), and moves `base/` once the default
branch moved; `colony repo add` and `colony sync` move it too, in the background, once they
answered. The new buffer is installed from the current `base/` when its install files are the same,
else installed with the lowest priority of the queue
(`base-<owner>-<name>` in `colony queue`); an install that fails keeps `base/` where it was
(`BASE_INSTALL_FAILED`, in the log of the service). After each pass, moved or not, `base/` builds
the targets of its `builds` for the environments, again those that failed (builds.md), and the
templates of its databases, again when their files or the generation of their workspace changed
(services.md).

## Environments

- `colony env new --repo <owner/name> --name <name> [--branch <b>] [--base origin/<b>] [--link <path>] [--json]`
  makes an environment: its worktree, locked, on `colony/<name>` from the default branch of
  origin, or on a branch of origin taken up where it is (`--branch`), or on a new branch from
  another branch of origin (`--base`, fetched once when the clone does not have it yet, and what
  `colony check` compares with), or on a new branch from the last commit of another environment of
  the same repository, whose base it takes (`--from <env>`, for a session duplicated or forked from
  another: its commits are in the shared clone, nothing is pushed first, and what it has not
  committed stays there; `INVALID_SOURCE` for one of another repository, being made or removed, or
  asked with `--base`). It starts from the full name of a ref of origin, which no local
  branch can be taken for; a branch named `origin/…`, `refs/…` or `HEAD` is refused
  (`INVALID_BRANCH`), and so is a branch another worktree has checked out (`BRANCH_CHECKED_OUT`). The folders of `install.clone` are cloned from `base/` (APFS)
  when its install files are the same: a folder that would leave the worktree, or that a link on
  its way would lead elsewhere, in the worktree or in `base/`, is refused (`UNSAFE_PATH`), since
  Colony removes and writes it. Its ports are a block of ten in 20000–29999, named after `ports`
  of `colony.yaml`. A repository naming others in `depends` gets a worktree of each, for its
  agents to read, detached on the head of their default branch, their ports after its own in its
  block (processes.md).
- `--link <path>` makes a link to the worktree at a path of your choice, for a tool that looks for it
  there (below). It takes the place of nothing but an empty folder: a path that holds anything else
  is refused (`LINK_TAKEN`), and so is one whose folder does not exist or that is under the root
  (`INVALID_LINK`). The link goes with the environment, however it goes, unless something else took
  its place since; an environment kept keeps it.
- A repository without a `colony.yaml` on the commit the environment starts from has no
  environment (`NO_COLONY_FILE`); a file that does not read is refused, and so is one with the
  problems `colony validate` lists (`COLONY_FILE_PROBLEMS`), or naming what a later version of
  Colony brings (`NOT_YET_SUPPORTED`). A git that fails reading the file is an error of its own,
  never taken for no file.
- The record of an environment is written first, `creating`, before its worktree is made: the
  cleanup never takes the folder of an environment being made for one it has no record of. The
  registry is locked only to read and write records, never while a worktree is made or removed.
- A local branch holding commits origin lacks is never reset to make an environment on it: the
  environment is refused (`UNPUSHED_WORK`).
- `colony env show [name] [--json]` shows an environment, the one of the current folder by
  default; `colony env ls [--json]` lists them.
- `colony env rm <name> [--discard]` removes an environment: its runs stop, its devices go back
  (those still being leased for it included, the build of their app stopped: devices.md), its
  processes stop, its part of the services is given back (what its record says it was given, never
  what a `colony.yaml` declares now), its worktrees move into `.removing` and the clones forget
  them, its local branch goes, then its record, its home and its shims, the calls of its mocks and
  the values generated for it alone (`scope: env`). Its logs stay. A branch renamed since goes under
  its new name. Another branch its worktree was moved to goes too, unless it holds a commit origin
  lacks: `--discard` keeps that one, which may be the work of another.

### In a tool that opens worktrees of its own

Some tools give each conversation a worktree at a path they choose, and let a command of yours make
it: `--link` puts an environment there. A tool that checks that the worktree is one of the repository
of its project only takes an environment when that project is an environment too, since Colony never
uses your own clone: make one for it, and keep it.

[T3 Code](https://github.com/pingdotgg/t3code), for example, runs the `worktreeLayout` of the
`t3.json` of its project:

```sh
colony env new --repo acme/api --name t3-api
t3 project add "$(colony env show t3-api --json | jq -r '.checkouts[0].path')" --title api
```

```json
{
  "worktreeLayout": {
    "create": "colony env new --repo acme/api --name \"$(basename \"$T3_WORKTREE_ROOT\")\" --branch \"$T3_WORKTREE_BRANCH\" --link \"$T3_WORKTREE_PROJECT_PATH\"",
    "remove": "colony env rm \"$(basename \"$T3_WORKTREE_ROOT\")\""
  }
}
```

The `t3.json` goes in the worktree of `t3-api`. Committed to the repository, it would reach those who
open a clone of their own in T3 Code, where these commands give a worktree it refuses.

### Removing loses no work

`colony env rm` stops the runs of an environment, gives its devices back, and marks it `removing`
before it looks at its work, so that nothing changes its worktree meanwhile. It keeps the environment, ready again, and
says why, when removing it would lose work:

- `UNCOMMITTED_WORK`: its worktree holds a change not committed, a file git does not ignore
  included, whatever the git configuration of the user leaves out of `git status`
  (`status.showUntrackedFiles`), or its state cannot be read;
- `UNPUSHED_WORK`: its branch, or where its worktree or the worktree of a dependency is, holds a
  commit origin lacks. A commit is
  saved when a branch of origin reaches it, or when its change is in the default branch of origin
  under another commit (`git cherry`): a pull request merged by rebase does not keep its
  environment. A merge commit is never saved that way: how it resolves its parents is work of its
  own. Origin is fetched once to tell, and a fetch that fails keeps the environment.

`--discard` removes it all the same, the work with it. Both refusals exit with code 2.

## Cleanup

`colony gc [--dry-run] [--json]` keeps the root within bounds now, through the service, which does
it at its start and every hour. It lists what it removed, the environments it made match the
registry included; `--dry-run` lists what a pass would remove, removing nothing. The service knows
which environments run a command or wait for one, and spares them. `colony du [--json]` says what the root holds: by repository, its clone,
environments, caches, logs, artifacts, homes and builds; the tools, caches and state of Colony; and
the free space of its volume.

A pass first makes the environments match the registry:

- a record whose worktree is gone, or that a stopped Colony left `creating` or `removing` for an
  hour, goes with its part of the services; its branch is kept when it holds a commit origin lacks.
  One left `removing` whose worktree is still there has its work looked at again, never removed
  blind: what holds work is kept, ready again;
- a folder of `envs/` no record holds goes when it holds no work: no change git has not
  committed, and, detached, no commit origin lacks; one holding work, or whose state cannot be
  read, is kept and logged. It is unlocked first, then moved into `.removing` under the lock of the
  registry, the records read again, then its clone forgets it;
- a worktree its clone keeps locked while its folder is gone and no record holds it, which a
  removal cut short leaves, is forgotten: it would keep its name from a new environment.

Paths are compared as they really are, the links on their way resolved: the root may be named
through a link (`/tmp` is `/private/tmp` on macOS).

Then it maintains the clones, and removes:

- the logs, artifacts and home of an environment gone, untouched for 7 days, its shims at once,
  and the logs of a live one older than 7 days; never the home and the shims of `base/`;
- the results of commands and the builds unused for 14 days;
- under 30 % of the volume free, the build folders (`cleanup.paths` of `colony.yaml`) of the
  environments idle, the oldest first: only a folder git ignores and tracks nothing in;
- under 20 % free, every result whatever its age, and every build but the last used of its target.

Under 10 % of the volume free and under 20 GB, no new environment is made (`VOLUME_FULL`) until it
is freed: the root shares the volume of the system on most Macs, whose large disks keep room for
many environments under a tenth of them.

Nothing is removed outside the root but the link of an environment that goes (`--link`). What goes
moves into `.removing` first, in one rename, then is deleted, read-only folders (the modules of Go)
made writable first, each logged with the bytes it freed.
