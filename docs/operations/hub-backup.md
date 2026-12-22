# Scheduled hub backups

The hub holds Persona's state: two Postgres databases (the hub's and the built-in manager's) and the files under the
runtime home (`~/.persona`). `scripts/operations/persona_backup.py` backs them up on a schedule with
[restic](https://restic.net), which stores each version incrementally (content-defined deduplication), compresses and
encrypts it on the hub, and applies a retention policy. A daily copy can go to any S3-compatible bucket.

It is operator tooling: it changes nothing in the hub and uses two existing commands for the parts that need the
server's knowledge. Compared with them:

| | `persona_backup.py` | `personad backup create` ([server.md](../server/server.md#whole-install-backup-personad-backup)) | `personad dr backup` |
| --- | --- | --- | --- |
| Hub running | Yes | No (`--writes-quiesced`) | Yes |
| Databases | Hourly, uncompressed custom-format dumps restic deduplicates | Yes | Yes, as one encrypted archive |
| Runtime files | Everything except registered paths that are rebuilt or temporary (below) | Configuration, keys, `managers/assistant`, `extensions`, `skills`, knowledge base | Configuration and keys only |
| Versions and retention | 24 hourly, 14 daily, 8 weekly, 6 monthly by default | One full bundle per run | One full archive per run |
| Off the machine | Repository on another machine; optional S3-compatible copy | No | No |

The daily `personad dr backup` archive it also keeps is the input of `personad dr promote`, which restores the
databases into quarantine so nothing in flight is sent twice ("Restore" below).

## What goes in

Each run makes three snapshots in one repository, under one restic host name (`host`, default `persona-hub`, so the
history stays one history when the hub moves to another machine):

| Snapshot | Tags | Content |
| --- | --- | --- |
| `/hub.pgdump` | `persona-db`, `hub` | `pg_dump --format=custom --compress=0` of the hub database, streamed into restic |
| `/manager.pgdump` | `persona-db`, `manager` | The same for the built-in manager's database |
| The runtime home | `persona-files` | `~/.persona`, plus the knowledge base when `kb_dir` puts it elsewhere and any `extra_paths` |
| `/persona-dr.psdr` (daily) | `persona-dr` | A `personad dr backup` archive, encrypted with the DR key |

The databases are found as `personad backup` finds them: `PERSONA_DATABASE_URL` or `hub.json`'s `database_url`, and
`manager.json`'s `database_url` or `database_name` (default `<hub database>_manager`). An independently hosted manager
is out of scope. The password reaches `pg_dump` through a private password file that is deleted after the run, never
an argument or an environment variable. The dumps are uncompressed so restic can find the unchanged parts.

**Files.** Everything under the runtime home is backed up except the paths registered in `RUNTIME_PATH_SPECS`
([runtime-layout.md](runtime-layout.md)) that `CLASSIFICATION` in the script skips, each with a reason:
programs and caches that are installed or fetched again (`bin/`, `web/`, `cache/`, `extensions/cache/`, …), locks,
sockets and unfinished writes, logs, earlier backups and preimages (`backups/`, `controlled-upgrade/`, `update/`, …),
the identity and sign-ins of the computer itself (`machine-uid`, `agy-profiles/`, `link-tls/`, …), Agent work and Node
queues (`task-workspaces/`, `node-spool.jsonl*`, …), and inside each knowledge base its search index, lock and
diagnostics. Hub-transcribed meeting audio (`recordings/*/attachments/audio/`) is always skipped: it is deleted once
the minutes are written, and no backup may keep it ([meeting-minutes.md](../assistant/meeting-minutes.md)).

A path nobody registered is backed up, so a missed registration costs space, not data.
`scripts/operations/test_persona_backup.py` fails when a registered path has no classification. A PR that adds a
runtime path therefore also decides here whether a backup keeps it ([runtime-layout.md](runtime-layout.md#adding-a-new-runtime-path)).

Files that change or vanish while the backup reads them are reported, and the snapshot is still made.
The databases are consistent per database; the hub and manager dumps are taken one after the other.

## Requirements

- Linux with a systemd user manager and linger on (`loginctl enable-linger <user>`), as the hub's own service needs.
- restic 0.17 or newer (`--stdin-from-command`). The official static binary needs no root.
- `pg_dump` and `pg_restore` of the database server's major version on `PATH` (the PGDG `postgresql-client-<major>`
  package). The shipped Docker Compose deployment, whose database host is not reachable from the host, is not covered.
- `personad` with the `dr` commands, for `dr-daily` and `drill --dr-verify`.
- A repository restic can reach without an interactive prompt: SFTP to another machine with a key that works without
  an SSH agent (timers have none), a [rest-server](https://github.com/restic/rest-server), or an S3-compatible bucket.

## Install

```sh
# 1. restic: download a release and check it against the release's SHA256SUMS before installing.
V=<version>; F=restic_${V}_linux_amd64.bz2
curl -fsSLO https://github.com/restic/restic/releases/download/v$V/$F
curl -fsSLO https://github.com/restic/restic/releases/download/v$V/SHA256SUMS
grep " $F\$" SHA256SUMS | sha256sum -c - && bunzip2 -c $F > ~/.local/bin/restic && chmod 755 ~/.local/bin/restic

# 2. The script, a private configuration directory, and two secrets.
install -D -m 644 scripts/operations/persona_backup.py ~/.local/lib/persona-backup/persona_backup.py
install -d -m 700 ~/.config/persona-backup
install -m 600 scripts/operations/persona-backup.example.json ~/.config/persona-backup/config.json   # then edit
(umask 077; python3 -c 'import secrets; print(secrets.token_urlsafe(36))' > ~/.config/persona-backup/restic-password)
personad dr keygen --output ~/.config/persona-backup/dr.key

# 3. Create the repository, look at what a run takes, and run it once.
python3 ~/.local/lib/persona-backup/persona_backup.py init
python3 ~/.local/lib/persona-backup/persona_backup.py run --dry-run
python3 ~/.local/lib/persona-backup/persona_backup.py run

# 4. The timers.
cp scripts/operations/persona-backup*.service scripts/operations/persona-backup*.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now persona-backup.timer persona-backup-daily.timer persona-backup-check.timer persona-backup-drill.timer
```

**Keep both secrets somewhere else too** (a password manager, and paper). The repository password opens every
snapshot; the DR key opens the daily archives. If they exist only on the hub, losing the hub loses the backups.
Every snapshot holds `secret.key`, `hub.json` (database password, tokens) and push keys, so the repository password
protects all of them. The configuration, password file, DR key and off-site settings must be mode 0600: the script
refuses them otherwise.

The configuration (`~/.config/persona-backup/config.json`, or `--config`, or `PERSONA_BACKUP_CONFIG`):

| Key | Default | Meaning |
| --- | --- | --- |
| `repository` | required | restic repository, for example `sftp:<backup host>:/srv/persona-backup/restic` |
| `password_file` | required | The repository password file (0600) |
| `restic` | `restic` | The restic program |
| `host` | `persona-hub` | restic host name of every snapshot |
| `persona_home` | `PERSONA_HOME` or `~/.persona` | Runtime home |
| `personad` | `<persona_home>/bin/personad` | For `dr-daily` and `drill --dr-verify` |
| `pg_dump`, `pg_restore` | on `PATH` | PostgreSQL clients |
| `dr_key_file` | none | `personad dr keygen` key (0600); `dr-daily` fails without it |
| `offsite_env_file` | none | Off-site settings (below) |
| `retention` | `{"hourly": 24, "daily": 14, "weekly": 8, "monthly": 6}` | Kept database and file snapshots |
| `dr_retention` | `{"daily": 7, "weekly": 4}` | Kept daily DR archives |
| `check_read_data_subset` | `5%` | How much data `check` reads back |
| `stale_after_hours` | `3` | When `status` calls the hourly backup stale |
| `state_dir` | `~/.local/state/persona-backup` | Lock, status file, temporary files |
| `extra_paths` | none | More directories to back up with the files |

The timers: `persona-backup.timer` hourly (`run`); `persona-backup-daily.timer` at 03:30 (`daily`: `dr-daily`, `prune`,
`copy-offsite`); `persona-backup-check.timer` weekly (`check`, of both repositories); `persona-backup-drill.timer`
monthly (`drill --dr-verify --record-drill`). The timers use the machine's clock; move the daily one to a quiet local hour with
`systemctl --user edit persona-backup-daily.timer`. All commands take one lock, so they never run against the
repository at the same time; each service runs with `Nice=19`, idle I/O priority and `UMask=0077`.

## Off-site copy (S3-compatible)

`copy-offsite` copies the snapshots the off-site repository lacks with `restic copy`, then applies the same retention
there. Any S3-compatible service works. Put its settings in the file `offsite_env_file` names (0600,
`scripts/operations/persona-backup-offsite.example.env`):

| Variable | Meaning |
| --- | --- |
| `S3_ENDPOINT` | `https://…` endpoint of the service; empty switches the copy off |
| `S3_BUCKET`, `S3_PREFIX` | Bucket, and an optional folder in it |
| `S3_REGION` | Region the service expects (some want `auto`); empty for its default |
| `S3_BUCKET_LOOKUP` | Optional `auto`, `dns` or `path` |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | A key limited to that bucket |
| `RESTIC_PASSWORD_FILE` | Optional separate password; the primary repository's by default |

Create the off-site repository once with `persona_backup.py init --offsite`: it copies the primary repository's
chunking parameters, so copies deduplicate the same way. The data is encrypted before it leaves the hub. The key needs
delete rights for the retention; where the service offers object locking or versioning, it protects the copy from a
compromised hub.

The weekly `check` reads back the off-site copy too (`check-offsite` in the status file; `check --offsite` checks only
the copy). restic then also finds packs that went missing in the bucket, for example to a lifecycle rule that matches
the prefix, so keep the copy's prefix out of any expiry rule. `drill --offsite` restores from the copy.

## Status

`persona_backup.py status` prints each command's last result, and `status --json` the whole status file. It exits 1
when the hourly backup has not succeeded for `stale_after_hours`, a command failed twice in a row, or the last `check`,
`check-offsite` or `drill` failed even once (lost or damaged data cannot wait for a retry), so a monitor can run it. The journal has each run's counts: `journalctl --user -u persona-backup`.

## Restore

Stop the hub and the built-in manager before replacing anything they write:
`systemctl --user stop personad.socket personad`. Work from a scratch directory, never over the live files.

- **Files.** `restic snapshots --tag persona-files`, then `restic restore <snapshot> --target <scratch> --include <path>`
  (or `restic dump <snapshot> <file>`), and move back only what you need. Set `RESTIC_REPOSITORY` and
  `RESTIC_PASSWORD_FILE` as in the configuration.
- **Databases, quarantined (preferred).** `restic dump latest --tag persona-dr /persona-dr.psdr > <scratch>/persona-dr.psdr`,
  then `personad dr promote --archive <scratch>/persona-dr.psdr --key-file <DR key> …` (`personad dr promote -h`). It
  restores both databases, the configuration and keys into quarantine: queued outgoing messages become uncertain and
  schedules pause until `personad dr uncertain list|resolve` and `personad dr unquarantine --confirm`. This loses at
  most a day.
- **Databases from an hourly dump.** `restic dump --tag persona-db,manager latest /manager.pgdump > <scratch>/manager.pgdump`
  and `pg_restore --exit-on-error --no-owner --no-acl --dbname=<new database>`. This is closer in time but not
  quarantined: queued messages may be sent again and due schedules run when the hub starts. Use it to recover data,
  or when that risk is accepted.
- **A new machine.** Install the same Persona version (programs are not in the backup), Postgres and restic; restore
  the files into the runtime home; restore the databases as above; point the hub's address at the new machine. Clients
  keep their pairing when the hub's identity files and TLS setup are the same. A replaced primary that comes back
  fences itself once the new one has been promoted.

## Drill

`persona_backup.py drill` restores the latest snapshots into scratch space (`--scratch`, default under the state
directory) from the primary repository, or with `--offsite` from the off-site copy, and checks them:

- both database dumps stream through `pg_restore` in full;
- the files restore with `restic restore --verify`, after a free-space check;
- with `--dr-verify`, `personad dr verify` restores the latest DR archive into a temporary database on the hub's
  database server and checks it; `--record-drill` records the result so `personad hub doctor` shows the drill's age.

It starts no service. Run it on another machine (with the configuration, restic and `pg_restore`) to prove the
repository is usable without the hub; `check` reads back `check_read_data_subset` of the stored data.

## Effect on the hub

- Each run reads both databases once inside a read-only snapshot. While a dump runs, a migration that changes a
  table waits for it, and so do the queries queued behind that migration. Stop the timer around deploys
  ([hub-update.md](hub-update.md#6-direct-deploys-when-a-change-on-the-default-branch-is-urgently-needed)).
- restic keeps a cache in `~/.cache/restic` and needs temporary space for `dr-daily` (one archive) and `drill` (one
  restore, checked first).
- Only changed chunks travel to the repository after the first run.
