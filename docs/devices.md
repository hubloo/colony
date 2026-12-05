# Devices and metro

A repository with a mobile app declares the simulators and emulators it works on in the `devices`
of its `colony.yaml` (docs/colony-yaml.md), and Colony keeps them for every repository of the Mac:
agents never boot, install nor drive a device themselves. Colony leases one to an environment,
installs its app, opens it on the metro of the environment, and reads and drives its screen as a
person would.

## Metro

The `metro` section (`framework: expo` or `react-native`, `cpu`, `memory`) is a process Colony
runs itself, named `metro`, on the port `metro` of the environment: `expo start --dev-client
--localhost` (on IPv4: Node would resolve localhost to `::1` first, which the app, `adb reverse`
and its check of readiness do not reach), or `react-native start`. It never builds, installs nor
opens an app, and with no terminal it asks nothing. It is ready when `/status` answers. Its
transform cache, keyed by what it transforms, is shared by the environments of the repository
(`caches: [metro]`). Opening the app on a device starts it first.

## Pools and leases

The `devices` of a `colony.yaml` are profiles: a platform, a model and a runtime for an Apple
simulator, a system image and a hardware for an Android emulator, the permissions its app is
granted, and for an Apple simulator the services it keeps. Colony keeps the devices of the Mac in
pools by profile, shared by the repositories wanting the same, erased and shut down until leased,
and their leases in `colony/devices.json` of the root.

- `colony device lease [profile]` (the default one): a device of its pool, made when the pool has
  room, once its memory fits in the queue of the Mac and a place is free among the devices booted at
  once; then the app of its platform built (or cloned from `base/`), installed and granted its
  permissions. A device failing to boot is removed and another tried, three at most.
- A pool full waits for one of its devices to come back, as a run waits in the queue: the lease
  gives up after as long as the queue lets any run wait (exit 3, `WAITED_TOO_LONG`).
- A lease is the service's, as a run is: it goes on when whoever asked it leaves, and ends only
  once done, given back (`colony device release`, `colony env rm`), stopped with the service, or
  given up (`WAITED_TOO_LONG`). `colony device lease` follows it 90 seconds, under the two minutes
  the shell of an agent gives a command, then says where it is and exits 3, the lease going on:

  ```
  colony: LEASE_GOES_ON: iphone: still being leased (building app-ios), it keeps its place → colony device lease iphone follows it again
  ```

  Asked again, it follows the same lease, from what it told since the last answer; once it ended,
  the first request asking is given its end (within 15 minutes), the next ones a lease again.
  Stopping `colony` (Ctrl-C) stops following, never the lease.

- An environment holds one device per profile: a second request for the same profile, at once or
  later, is given the same device. Every request for it while it is being leased or installed
  again (`lease`, `reinstall`, a run on it) joins that work rather than starting its own, and the
  devices of one platform of an environment share one build of its app at a time.
- A device stays leased while its app is built and installed, however long the build takes, and
  the install checks the device is still the one of that lease: a device given back meanwhile and
  leased to another environment never receives its app. A device whose app failed goes back once
  nothing uses it, unless the environment held it before.
- A lease unused for 15 minutes goes back, erased and shut down; never one a run or a request uses,
  its wait for a place included. Giving devices back (`colony device release`, the removal of their
  environment) first stops their leases in progress, the build of their app included, and the
  requests acting on them, and waits for them.
- A lease cancelled while its device boots puts the device back to rest in its pool: cancelled is
  not broken.
- The service starting again puts back at rest every device the one before had leased: what it held
  in memory (the places in the queue, among the booted devices) went with it. What a device being
  made left, made or half made, is removed by its name.

### The pools of the Mac

A pool is named after the device it keeps (`ios-iphone-17-ios-26-1`), which `colony device ls`
gives for each device. The configuration of the Mac (`machine.yaml`) bounds them, by the name of
the profile as `colony.yaml` writes it:

```yaml
devices:
  max_booted: 3 # booted at once; as many as the memory of the Mac holds by default
  pools: # 2 devices by default
    iphone: 3 # the pool of the profile iphone keeps 3 devices for its leases
    pixel: 1
```

A name of `pools` is written as the name of a profile (lowercase letters, digits and dashes) and
sizes the pool of every profile of that name, in every repository; one that is not, or a size
below 1, is refused when the configuration is read. Each lease reads them, with the Mac as last
measured: a change applies to the next lease, and a `machine.yaml` that does not read leaves its
defaults.

### The tools of the devices

The service finds the tools of the devices as it starts, among those `colony doctor --fix`
installs (machine.md): Xcode's `xcrun` and the simslim of the root for the Apple simulators, the
AXe beside it looked for at each call; the Android SDK of the root (adb, the emulator, the
`avdmanager` of its command-line tools) for the Android emulators, once `machine.yaml` wants a java
to run it on. A platform whose tools the Mac lacks runs no device (`PLATFORM_UNAVAILABLE`, exit 4):
once `colony doctor --fix` installed them, the service started again finds them. It only looks for
their files: a service starting on a Mac whose registry holds no device asks nothing of `simctl`,
adb nor an emulator.

### Apple simulators

Apple simulators are slimmed with [simslim](https://github.com/MobAI-App/simslim): the services a
simulator does not need are turned off, but those its profile keeps (`store`: push notifications;
`web`: universal links), about 1.2 GB instead of 4. A lease takes about 25 seconds, the first boot
after an erase. An app on an Apple simulator runs as a process of the Mac started by CoreSimulator,
as the user of the service: an app an agent builds reaches what that user reaches.

### Android emulators

An Android device is an emulator of the Android SDK of the root of Colony: an AVD per device, made
with `avdmanager` from the image of its profile and its hardware (a Pixel 7 by default; 2 GB of
memory), kept under the root, booted headless and wiped, 5 GB counted in the queue (its memory, and
its graphics drawn by the processor).

- A new AVD never takes the name of another device, and never replaces an AVD: its name is the
  first number its pool has free, and one an AVD of the Mac already has is skipped. What
  `avdmanager` leaves when it fails or is cut short is removed at once.
- Each emulator boots on a console port of 5554–5682, chosen and reserved for it until it stops:
  two boots at once never take the same port. One that fails to boot, or whose boot is given up,
  is killed by its process, whether adb sees it or not.
- adb installs its app, every runtime permission it declares granted, and grants those of the
  profile (`location`, `notifications`, `camera`…, or an `android.permission.<NAME>`).
- Before an app opens, the ports of the environment and that of its mocks are reached at the same
  ports of the loopback of the emulator (`adb reverse`): the app reaches its APIs and its metro at
  `127.0.0.1` as on an Apple simulator. The development client of Expo opens the metro by its deep
  link (`<app.scheme>://expo-development-client/?url=…`): an app on Android names its `scheme`.
- adb, `avdmanager` and the emulators run on the java `colony doctor --fix` installed the SDK
  with: the first java toolchain the configuration of the Mac wants, from the toolchains of the root,
  else the user's own.

### Bounds

Every call Colony makes to `simctl`, simslim, AXe, adb and `avdmanager` is bounded in time: a
minute for most calls, and for the whole stop of an emulator however many times it looks, four
minutes for a boot, five for what moves data (an install, an erase, the making of a device). A
device that stops answering fails the request; it never holds it.

## The app on a device

- `colony device open [profile]` starts the metro of the environment and launches the app on it
  (the development client of Expo gets it as its initial URL on an Apple simulator: a deep link
  would make iOS ask whether to open it).
- `colony device reinstall [profile]` installs the app again, built again when its key changed.
- `colony device shot [profile]` writes a screenshot in `.colony/shots` of the worktree, which git
  ignores, and gives its path.
- `colony device logs <profile> [lines]`, `colony device location <profile> <latitude> <longitude>`
  (`colony device location iphone 37.77 -122.42`),
  `colony device ls`, `colony device release [profile]` (every one by default).

The ids of the app and its scheme are held to their patterns (a bundle id, a package name, a
scheme), and so are the permissions of an emulator: the shell of an Android device reads them.

## Driving a screen

The screen of a device is driven as a person would, by Colony alone. Each command takes the
profile `--on` names, else the default one. Its other words are what it acts with, a dash first or
not (`colony device type -x`); after `--`, `--on` and `-h` are words too.

- `colony device ui` lists what the screen shows, a system alert included: each element, its kind,
  its label, its id (the testID of React Native, the accessibilityIdentifier of iOS, the
  resource-id of Android) and where a tap lands. It lists only what is on the screen: what the
  accessibility of the app lays out off it (the icons of another page of the home screen, the rows
  below a scroll) is left out.
- `colony device tap <label|id|x,y>` taps a point, or an element found by its name as below.
- `colony device type <text>` types in the field that has the focus; an emulator types ASCII only.
- `colony device swipe up|down|left|right` swipes across the middle of the screen, where the finger
  goes: up shows what is below.
- `colony device press home|back`.

An Apple simulator is driven by [AXe](https://github.com/cameroncooke/AXe), through its
accessibility (about a second a step), an emulator by adb (uiautomator, `input`). A permission the
profile cannot grant (tracking on iOS) is answered on its alert by a tap, never by changing the app.

### What a tap names

A tap looks for its name in four steps, case, curly quotes and spaces aside, and the first step that
finds something decides:

1. an element whose id is the name;
2. else an element whose label is the name;
3. else an element whose value is the name;
4. else an element whose label holds the words of the name, whole and in a row: `use your
   location` finds `Allow “Maps” to use your location?`, but `low` finds no `Allow`.

When the step finds one element, the tap lands on it. When it finds several, the tie-break is:

- the one button among them, when exactly one is a button (a button and the text beside it);
- else their place, when they all have the same (one element told twice, by its label and by its
  text);
- otherwise the name is refused (exit 2, `AMBIGUOUS_ELEMENT`, listing them): tap one by its id or
  its point. A name nothing carries is refused too (exit 2, `NO_ELEMENT`).

## Runs on a device

A command naming `devices` (an e2e of Maestro) runs on one device: of the profile `--on` names
(`colony test:e2e --on pixel -- .maestro/login.yaml`), else the first it names, never on all of
them. The device the environment holds is used, else one is leased for runs alone: the runs of an
environment on one profile share it, and it goes back once the last of them ends, unless the
environment leased it itself meanwhile (`colony device lease`), which keeps it. The app is installed and opened on the metro of the environment, and the command gets
`COLONY_DEVICE`, the name the tools of its platform give the device (the UDID of a simulator, the
adb serial of an emulator: `emulator-5556`), `COLONY_DEVICE_PROFILE` and `COLONY_DEVICE_PLATFORM`.
A failure keeps a screenshot and the last logs of the app in `.colony/e2e/<profile>`. Such a command
is never a step of `check`; `args: required` refuses it without arguments, so that an agent names
the flow or the tag it runs, never the whole suite.
