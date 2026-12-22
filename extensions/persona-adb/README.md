# Persona ADB direct (`persona-adb`)

Let the assistant drive an Android phone over ADB from a Persona node on the
same LAN: generic `adb shell`, screenshots, UI-tree dumps, taps/swipes/keys,
UTF-8 text through the verified clipboard → long-press → system Paste menu
path, and APK install.

The extension has two programs built from one module:

- the **hub program** (default command) serves `personaadb_*` connector tools,
  approval cards, audit log and the per-device lease;
- the **node program** (`<binary> node`, declared in `manifest.node`) runs on
  the configured Mac/Linux Persona machine and execs its local `adb`.

The hub never reaches the phone network itself; the pairing keys stay on the
node. See `../../docs/extensions/persona-adb.md` for the full guide.

## Safety

There is no command-content blacklist: `personaadb_shell` runs what it is
given. Destructive, install, payment/publish and secure-settings intents raise
an approval card by default (`require_confirmation`, can be turned off for the
owner's own hub). Every call is appended to a local JSONL audit log;
`personaadb_disconnect` drops wireless endpoints and leases. Passwords, OTP
codes, biometrics and payment confirmation are left to the owner.

## Tests

```sh
go -C extensions/persona-adb test ./...
gofmt -l extensions/persona-adb
```

The node tests use a POSIX fake `adb` script; no real device or network is
used.
