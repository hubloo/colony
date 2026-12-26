# A root several accounts share

A root belongs to the account that runs its service, and to it alone. On a Mac where several people
run agents, each from an account of their own, a **shared root** gives them one place for the
repositories, the environments and the caches, while each keeps their own credentials: the service
fetches nothing itself, and the `colony` a person runs fetches for what they ask, with their git and
their account of the forge. Nobody's key is left on the Mac for the others.

It is an option of the service: `COLONY_GROUP` names the group of the Mac whose accounts share the
root (docs/conventions/config.md). Without it, nothing here applies.

## What changes

- The accounts of the group reach the service: its folder is crossed (`0710`) and its socket opened
  (`0660`) by the group. The other files of the service stay its account's alone.
- A repository is fetched only for a request, by the account that sends it: `colony repo add`,
  `colony sync`, `colony env new`, and `colony env rm` when commits seem to be missing from origin.
  The service fetches nothing every five minutes, so `colony env new` fetches first, the
  repositories it depends on included, and makes nothing when that fails: an agent never starts from
  an old commit without a word. `colony env new --from` starts from a commit of the clone, and
  fetches nothing.
- `base/` follows what was last fetched: at once after `colony repo add` and `colony sync`, within
  five minutes after an environment.
- A repository one account added is there for all of them, whatever their rights on the forge: they
  read its clone and work in its environments. To push, each needs rights of their own.
- An account of the group never starts the service: the one it belongs to does.

The commands of the environments, `colony test` and the others, run in the service, as its account:
one queue for the Mac, whoever asks. An agent edits, commits and pushes as the account it runs in.

Everyone in the group can change the clones, their configuration and the hooks of the worktrees,
which the git of the others then runs: share a root with people you would let run a command as you,
never to keep them apart.

## Setting it up

One account holds the service and the root, one group the people. This makes both, for a root in
`/Users/Shared/colony`, an account `colony` made beforehand (System Settings, or `sysadminctl`) and a
person `you`:

```sh
sudo dseditgroup -o create dev
sudo dseditgroup -o edit -a colony -t user dev
sudo dseditgroup -o edit -a you -t user dev

sudo mkdir -p /Users/Shared/colony/repos
sudo chown -R colony:dev /Users/Shared/colony
sudo chmod 750 /Users/Shared/colony
```

What anyone creates in `repos/` is for the whole group, whatever its mode says: two rules every folder
made there takes after, the first for the folders and the second for the files. Set them while
`repos/` is empty.

```sh
sudo chmod +a "group:dev allow list,add_file,search,delete,add_subdirectory,delete_child,readattr,writeattr,readextattr,writeextattr,readsecurity,directory_inherit" /Users/Shared/colony/repos
sudo chmod +a "group:dev allow read,write,append,delete,readattr,writeattr,readextattr,writeextattr,readsecurity,file_inherit,directory_inherit,only_inherit" /Users/Shared/colony/repos
```

The service runs as `colony`, from a LaunchDaemon, `/Library/LaunchDaemons/colony.plist`, loaded with
`sudo launchctl bootstrap system /Library/LaunchDaemons/colony.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>colony</string>
  <key>UserName</key><string>colony</string>
  <key>GroupName</key><string>dev</string>
  <key>ProgramArguments</key>
  <array><string>/usr/local/bin/colony</string><string>serve</string></array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>COLONY_ROOT</key><string>/Users/Shared/colony</string>
    <key>COLONY_GROUP</key><string>dev</string>
    <key>HOME</key><string>/Users/colony</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
</dict>
</plist>
```

Each person names the root in their shell, and has their git work in the folders `colony` owns there,
which it refuses otherwise:

```sh
echo 'export COLONY_ROOT=/Users/Shared/colony' >> ~/.zshenv
git config --global --add safe.directory '/Users/Shared/colony/*'
```

They log in to the forge as anywhere else (an ssh key, a credential helper): `colony repo add` takes
the address they would clone from, and everyone fetches from that one.

## How a client fetches

A client that asks the service for something it may fetch for watches `GET /v1/fetches` first: the
stream names it, then asks it the fetches of the requests that carry that name (`fetcher`), one by
one. It runs `git fetch` in the clone named (`colony` refuses a folder that is no clone of its
root), tells the end of each to `POST /v1/fetches:end`, and leaves once its request is answered. The
service holds the lock of the repository meanwhile, as it does for a fetch of its own; a client that
leaves ends the fetch it runs, and its request with it.

The Go client does all of it, given how to fetch (`Options.Fetch`). A request that names nobody fails
with `NO_FETCHER`, a fetch that fails with `FETCH_FAILED` and what git said. `GET /v1/version` says
whether the root is shared (`shared`).
