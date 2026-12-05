# The Mac: machine.yaml, colony doctor, colony can and the queue

Colony sizes everything it runs to the Mac it runs on: it measures the Mac, keeps part of it for
macOS and the apps of the user, and gives the rest to the runs of every agent through one queue.

## machine.yaml

`colony/machine.yaml`, under the root, is what the user wants of the Mac. Every key is optional:

```yaml
install:
  toolchains: { node: [24.11.0], go: [1.27.1], xcode: ['26.6'] }
  ios_runtimes: ['iOS 26.1']
  android_images: ['system-images;android-36;google_apis;arm64-v8a']
  android_packages: ['platforms;android-36', 'build-tools;36.0.0']
  tools: [maestro, ast-grep]
reserve: { cpu: 2, memory: 4g } # never given to the runs
devices: { max_booted: 3, pools: { iphone: 2 } }
```

- `reserve` is what the runs never get: 2 cores and 4g without one; a half it leaves out keeps its
  default (`reserve: { cpu: 4 }` keeps 4 cores and 4g).
- `devices.max_booted` bounds the simulators and emulators booted at once: without it, 1, 2 from
  24g of memory, 4 from 48g. `devices.pools` sizes the pool of each profile of device, by the name
  of the profile (`^[a-z][a-z0-9-]*$`), one device at least.
- `install` is what `colony doctor --fix` installs (below): exact versions of toolchains, Xcode
  among them, iOS runtimes, Android images and packages as `sdkmanager` names them, and tools of
  the catalog.
- An unknown key, a negative reserve or a pool not named as a profile refuses the file
  (`INVALID_MACHINE_YAML`).

## colony doctor

`colony doctor [--json]` measures the Mac and keeps the measure in `colony/machine.state.yaml`
(when the root exists): its cores, its memory, the disk of the root and its kind, OrbStack and the
memory it may take, the versions of Xcode, the iOS runtimes, and the toolchains, Android images and
packages and tools of the root. What cannot be measured is left out, never guessed. It then says the
budget left to the runs:

- the cores of the Mac less the reserve;
- its memory less the reserve and what OrbStack takes: all it may take (its own setting), or, once
  the services of the root are counted, what they declare and 1g of its own, never more than it may
  take. The service counts them with each measure, from the `colony.yaml` of the default branch of
  every repository; a count that fails leaves OrbStack all it may take.

A root on a volume that is not APFS is said: the environments, their installs and the builds are
then copied rather than cloned, slower. Last, it lists what `install` wants and the Mac lacks: a
toolchain counts when the root has it or the user already does (on the PATH their commands run
with); a tool counts when its link in `tools/bin` leads to a program, never a broken link; a version
mise left half installed is not counted. A tool of the root linked to another version than its pin
is said to be behind its pin, and counts as missing too.

The report, as text or with `--json`, is printed whatever the exit code: 0 when nothing is missing,
2 when `machine.yaml` cannot be read, 4 when the Mac cannot be measured or lacks something
(`MACHINE_INCOMPLETE`).

The service never waits for a measure, which takes half a minute on a Mac under load: it starts
from the Mac as last measured, then measures it again in the background and takes the budget it
finds. On a Mac it never measured, it starts from a provisional budget of 2 cores and 4g: the runs
that fit it start at once, and a larger one waits for the measure rather than being refused.

## colony doctor --fix

`colony doctor --fix` first installs what the Mac lacks, as far as Colony can, all of it under the
root and nothing in the home of the user, then measures the Mac again and reports as `colony
doctor` does. It holds a lock in `tools/` while it installs: a second one waits for the first, and
says so. Every program it runs (tar, ditto, mise and rustup, sdkmanager) runs in a folder of the
root with the environment of whoever runs Colony, never in their current folder.

- **The tools of the catalog**, each pinned to a release, the size of its archive and its SHA-256:
  `mise`, `simslim`, `sccache`, `ast-grep`, `axe` (AXe, which drives the screens of the
  simulators), `maestro` and `android-cmdline-tools` (sdkmanager and avdmanager). It installs those
  `install.tools` names and those what it wants needs: mise for the toolchains the user lacks,
  simslim and AXe for iOS runtimes, sccache for rust, the command-line tools of Android for its
  SDK. Every tool the root already has is brought to its pin, mise too when no toolchain is
  missing. An archive is downloaded into a folder of its own under `tools/`, never more than its
  pinned size (`DOWNLOAD_TOO_LARGE`), refused unless its checksum is the pinned one
  (`CHECKSUM_MISMATCH`), unpacked, renamed into `tools/<tool>/<version>`, then linked from
  `tools/bin`, the link swapped by a rename. A tool linked to another version than its pin is
  upgraded, a broken link repaired. The folder of a download an interrupted install left is
  removed.
- **The toolchains** the user lacks: a version the user already has is used as it is; mise
  installs the others into `tools/mise/installs/<toolchain>/<version>` (rust with rustup, in
  `tools/rustup` and `tools/cargo`), where the commands that pin them find them (commands.md). mise runs in its folder of the root and reads no setting above
  the root, nor any variable of mise or rustup of the user. An install mise left unfinished is
  made again.
- **The Android SDK**, into `tools/android-sdk`, with the sdkmanager of the catalog run on the first
  java of `install.toolchains` (the root's, or the user's own). Its licenses are accepted on behalf
  of the user, and the output says so; then come adb, the emulator and the command-line tools
  inside the SDK (`platform-tools`, `emulator`, `cmdline-tools;latest`), then `android_packages`
  and `android_images`.
- **Xcode and the iOS runtimes** are said, with how to install them by hand.

It exits 1 when an install failed, before what is left by hand; otherwise as `colony doctor`.

## colony can

`colony can [colony.yaml] [--json]` says whether this Mac can run the work of a repository, given
its `colony.yaml` (the one of the current folder by default): its exact toolchains, the root's or
the user's, OrbStack for its services, the runtimes and images of its devices, maestro and AXe to
drive them, and room in the budget for its largest run. It prints its verdict, as text or with
`--json`, and exits 0 when the Mac can, 4 when it cannot (`CANNOT_RUN`) or cannot be measured, 2
when the file cannot be read or has problems.

## The queue

Every command, build, process and device takes its place in one queue, all repositories together:

- A run starts only when the cores and the memory it declares fit in what remains of the budget,
  and within the `concurrency` of its command for its repository. A run asking more than the
  budget of the idle Mac is refused (`RUN_TOO_LARGE`).
- The others wait in order: `check` first, the work of `base/` last. A large run is never
  overtaken for ever by small ones: one held back by the budget stops the round, one held back by
  its concurrency alone lets the next ones pass. A run waiting takes a step up the priorities every
  10 minutes, so it is never left behind a stream of checks.
- The processes and the devices hold their places until they are stopped: a run asking more than
  they leave is given what they leave, once nothing else runs, rather than waiting for them.
- A run that waits while the Mac, measured again, gives less than it asks is given the whole budget
  once nothing runs.
- A run without a priority waits as any other run, before the work of `base/`.
- An environment running a command again replaces the run of that command, waiting or running
  (`RUN_REPLACED`); its place goes back to the queue, even when it had just been given.
- Every wait gives up after 30 minutes (`WAITED_TOO_LONG`), a command's as a process's or a
  device's.

## What Colony keeps

- The successes of the cache of results are in `colony/results/<owner>/<name>/<command>/<key>/`
  (`output.log`, then `result.json`, which names the output it was written with), which no
  environment reaches: none can forge a success. Each file is written whole and moved in place; a
  result whose output cannot be read whole is none.
- The outputs `base/` builds are in `repos/<owner>/<name>/builds/<target>/<key>/`: cloned into a
  folder apart, then moved in whole. A key kept is never overwritten, and an output that is a link,
  or under one, is refused (`BUILD_OUTPUT_THROUGH_A_LINK`).
- Each run marks its processes with `COLONY_RUN`, which they inherit: what left its process group (a
  daemon of a tool) is found by its mark and stopped with the run, and a service starting again
  first stops what the one before ran on its root.
