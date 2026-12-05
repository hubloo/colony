# Services and databases

The repositories of a workspace declare in their `colony.yaml` the services their work needs: a
Postgres, a Redis, a broker, an S3, a mail server, any image. Colony runs them once per Mac, for
every environment of the workspace, and gives each environment its part of them: its own database,
its own bucket, its own login. A repository never starts its own containers, nor fixes their ports:
it reads what Colony gives it through the references of its `colony.yaml`
(`${services.<name>.url}`…).

## A workspace

The services of the repositories of a workspace run in one project of containers, `colony-<ws>`
(a container is `colony-<ws>.<service>`: no other workspace reaches it, whatever the names), built
from the `colony.yaml` of the default branch of each repository: a service a branch adds
takes effect once merged (`SERVICE_NOT_ON_MAIN` until then). The same name with another image in
two repositories is refused (`SERVICE_CONFLICT`); the same name with the same image is one service,
given the largest memory any of them declares and every extension they name.

- The `colony.yaml` of the default branch of each repository is checked whole, as
  `colony validate` checks it: a file with a problem, a key of a later version included, refuses
  the services of its workspace, saying which repository and why, until it is fixed.
- Colony runs them on the engine of the Mac: OrbStack when it is there, else Docker. It names the
  socket of the engine on every call, never a docker context, which may be another machine, and
  runs docker with the few variables it needs. A value of a `colony.yaml` reaches its container as
  it is written: `${HOME}` in a variable of a container is those seven characters.
- Each port of a service is published on the loopback alone (`127.0.0.1`), on a port of
  30000–39999 it keeps (`ports.json` of the workspace), taken by no other workspace: macOS lets any
  program reach the loopback, while the addresses an engine gives are of the local network, which a
  program macOS has not allowed (a test just built) cannot reach.
- A container restarting over and over (an engine stopped under a database run without fsync) is
  made again empty: its anonymous volumes removed with it and its folder of `data/` removed.
  Colony looks at the containers once a minute at most, when an environment uses the services, and
  when they do not come up; a container is made again only once seen restarting at three looks in
  a row, five seconds apart, since its data goes with it. One that restarts once, or comes up
  slowly, keeps its data. The workspace then starts a new generation: the databases of the
  environments are migrated again before their next command, and the templates built again.
- A container a workspace no longer runs is removed with its anonymous volumes: none is left
  behind on the engine.
- Each workspace is worked on apart: one slow to come up holds no other, and two commands asking
  the same work (bringing the services up, making the database of an environment) wait for the
  one doing it.
- The services take memory from the Mac: the memory each declares, the largest of a name in a
  workspace, every workspace its own, is taken out of what the runs of the queue may use.

The folder of a workspace (`workspaces/<ws>/` of the root) holds what its containers mount and
what Colony keeps of them: `compose.yaml`, `data/<service>/`, `garage.toml`, `nats/<service>/`,
`ports.json`, `generation`, and `templates/`.

## The part of an environment

| type        | product                                               | an environment gets                                   |
| ----------- | ----------------------------------------------------- | ----------------------------------------------------- |
| `postgres`  | Postgres (user `colony`; fsync off; 1000 connections) | its database, copied from a template, with extensions |
| `redis`     | Redis (256 databases, LRU, no persistence)            | its database number, and a key prefix (`<env>:`)      |
| `amqp`      | LavinMQ                                               | its vhost                                             |
| `s3`        | Garage (one node)                                     | its bucket, and a key allowed on it alone             |
| `smtp`      | Mailpit v1.32.0 or later                              | its SMTP login, which tags its mails                  |
| `nats`      | NATS, JetStream on                                    | its account: its user, its subjects and streams       |
| `container` | any image (`isolation: shared`)                       | the shared container, at its URL                      |

A `container` given to each environment apart (`isolation: per-env`) comes with a later version:
`colony validate` refuses it.

- The name of a part reads like the name of its environment and ends with a short hash of it
  (`t_fix_login_3f2a9c1b0d`): two environments whose names read alike (`fix-login`, `fix_login`)
  never share a database, a bucket or an account.
- A part is kept on the record of its environment before it is made. An environment takes up only
  what its record holds: what a container holds under its name otherwise is a leftover of an
  environment gone, given back before the record keeps it, so that a new environment always
  starts from its own, and a give-back that fails is tried again the next time.
- `colony env rm` gives back what the record of the environment holds (its databases and its
  snapshots dropped, its Redis database emptied, its vhost, its bucket and its key removed, its
  mails deleted, its account removed), never what its `colony.yaml` declares now. Giving back is
  done whole again on every try: a part that cannot be given back keeps the environment, and
  every part on its record, to try again.

## Databases

`database` names the postgres service the repository writes into, the repositories of its owner it
shares it with (`shared_with`), how it is migrated (`migrate`: a command, or SQL files each run in
a transaction, recorded in `colony_sql_applied`; one applied whose content changed is refused,
`MIGRATION_CHANGED`) and the scenarios of its seed (`seed`: `default`, `empty`, `heavy`…).

- On `base/`, each scenario is a template: migrations, then its seed, built under a name apart and
  swapped in only once its `colony_seed_catalog (kind, name, data)` names an account (`kind`
  `account`, `data` its `email`, `password` and what it holds, `about`); a failure keeps the
  previous template, and is logged. The previous one is renamed aside and the next one takes its
  name in one transaction, and only then is the previous one dropped: an environment being made
  always finds a template to copy.
- `base/` builds them after its install, at the end of each of its passes, moved or not (every
  five minutes, and after `colony sync`): again when the files of `rebuild_when` change on the
  default branch, when the `database` section of its `colony.yaml` changes (a scenario added), or
  when the workspace starts a new generation. The pass compares those first, the services left as
  they are: one with nothing to build starts no container, and asks nothing of an engine that does
  not run. Only a pass that builds brings the services of the workspace up.
- Their migrations and seeds that are commands run in `base/`, as its install does, at the lowest
  priority of the queue (`base-<owner>-<name>` in `colony queue`, their logs
  `logs/base-<owner>-<name>/`), never holding a command of an environment, their variables
  (`${services.<db>.*}`) reaching the template being built. The pass holds the worktree of `base/`
  it reads until it ends.
- A build that failed (a seed that fails, no engine of containers) is logged, and tried again once
  what the templates are built from changes, an hour later, or when the service starts again; not
  at every pass.
- The repositories sharing a database (`shared_with`) build its templates one after the other,
  each again when its own files change, never because the other built them: the templates hold
  what the last of them built.
- An environment gets a copy of the template of its scenario (`default`; `colony db reset`
  chooses another), migrated to its worktree before any command once the files of `rebuild_when`
  changed in it. Two commands of an environment at once wait for the same migration. An
  environment whose database was made before its template existed (a repository just added) got
  it empty, then migrated, and keeps it: `colony db reset` copies it from the template.
- A migration that is a command runs as any command of Colony, in the queue; one Colony runs on its
  own puts back the tracked files it changed, one an agent asks for (`colony db migrate`,
  `colony db reset`) keeps what it writes there (a dump of the schema).

### database: fresh

A command with `database: fresh` (an e2e suite), alone or as a step of `check`, runs on a database
of its own, made for each of its runs:

- Before it asks for its place in the queue, its environment set up, the run gets a copy of the
  template of the scenario of its environment (empty when there is none yet), migrated to its
  worktree: a migration that is a command runs in the queue as `colony:migrate:fresh:<command>`,
  its log its own (`colony-migrate-fresh-<command>.log`, the colons of the command made dashes),
  its output in that of the run. It never replaces the migration of the environment, nor that of
  another command.
- The copy is named after the environment and the command: two runs of the command at once (asked
  again, or a step of `check` beside it) take turns, the second making its copy once the first
  dropped its own; two commands each have their own, at once.
- Its variables (`${services.<db>.*}` of the service of `database`) reach that copy for that run
  alone; the other services, another postgres service included, stay those of the environment,
  and so do the other commands of the environment meanwhile.
- The processes it names (an API its suite calls) run on that copy for the run (processes.md):
  each is stopped when it runs, started again with the variables of the run, and ready before the
  run starts. One run of an environment at a time holds its processes that way: another waits for
  it to put them back.
- Once the run ends, well or not (failed, timed out, replaced, stopped): its processes are stopped,
  those that ran before start again on the database of the environment, the end of the run not
  waiting for them to be ready, and the copy is dropped, the end of the run waiting a minute at
  most for the drop.
- The copy is kept on the record of the environment as it is made, so that a run cut short (the
  service stopped) leaves nothing once the environment is removed; the next run of the command
  drops the one left first.
- Its success is never given again (commands.md, The cache of results): its database is copied from
  a template `base/` builds from the default branch, which its files do not tell.

## colony db and colony data

They act on the database of the environment of the current folder, and of no other: the service
finds it by the real path of the folder (`POST /v1/database`, service.md).

| Command                       | What it does                                                                        |
| ----------------------------- | ----------------------------------------------------------------------------------- |
| `colony db migrate`           | applies the migrations of the worktree                                              |
| `colony db reset [scenario]`  | copies the database again from the template of its scenario, or another             |
| `colony db snapshot <name>`   | keeps the database as it is (`lowercase_name`, 40 characters at most), until env rm |
| `colony db restore <name>`    | puts the database back as the snapshot kept it                                      |
| `colony db sql "<statement>"` | runs one statement, read only, and prints the rows                                  |
| `colony data [kind]`          | what the seed made, of a kind (`account` or `accounts`: the logins), `--json`       |

`colony db sql` runs one statement in a read-only transaction, rolled back after it, stopped after
a minute. It prints the rows under the names of their columns (NULL for a null, at most 500 rows
and a megabyte of text, the spaces lining up its columns included, the first 1000 characters of a
value: a long value widens its column on every line). A statement that writes (insert, update,
delete, DDL), or several statements, is refused (`STATEMENT_FAILED`, exit 1) and changes nothing.
It connects as the user of the Postgres of the workspace, which the commands of the environment
hold already: the transaction keeps a statement from writing by mistake, it does not take away what
that user may do otherwise (`COPY … TO PROGRAM`, a function of the server).
