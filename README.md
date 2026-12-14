# snapmgr

A small local web server (single Go binary, no external dependencies) for
viewing and managing **btrfs** and **zfs** filesystems, subvolumes/datasets,
and snapshots on Unraid (or any Linux host with the `btrfs` and/or `zfs`
CLI tools installed).

- Backend: Go standard library only (`net/http`, `os/exec`).
- Frontend: plain HTML/CSS/JS, embedded into the binary with `go:embed`
  — no Node, no build step, one file to deploy.
- btrfs and zfs are handled as two independent code paths
  (`internal/btrfs`, `internal/zfs`) — nothing is "unified" under a
  common abstraction, by design.

## Features

- **Btrfs**: discovers every mounted btrfs filesystem, lists all
  subvolumes (with snapshots flagged), and lets you:
  - create, rename, and delete subvolumes and snapshots
  - view and edit subvolume properties (`ro`, `compression`, `label`, ...)
  - change which subvolume ID mounts by default (`set-default`)
- **ZFS**: discovers every imported pool and its filesystem datasets,
  lists snapshots per dataset, and lets you:
  - create, rename, and destroy datasets (non-recursive; zfs itself
    refuses if children/snapshots exist)
  - create (optionally recursive), rename, and destroy snapshots
  - view and edit every zfs property (`compression`, `quota`,
    `recordsize`, `atime`, custom user properties, ...), and reset a
    locally-set property back to its inherited/default value

## Build

```bash
go build -o snapmgr .
```

Produces a single static-ish binary (still dynamically linked against
glibc unless you set `CGO_ENABLED=0`, which is recommended for Unraid):

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o snapmgr .
```

## Run

```bash
./snapmgr                # 127.0.0.1:7890 only
./snapmgr -addr :7890    # the LAN too
```

Must run as root: subvolume and snapshot management is privileged.
snapmgr has **no login of its own**. On Unraid it listens on 127.0.0.1 and
opens through the Unraid page (behind the Unraid login); `-addr :7890`
opens it to anyone who can reach the port. Either way it refuses requests
from other web sites (Host and Origin checks, JSON-only changes).

## Unraid plugin

Install from **Plugins > Install Plugin** with:

```
https://raw.githubusercontent.com/mowmdown/unraid-snapmgr/main/snapmgr.plg
```

Then go to **Utilities > Snapmgr > Settings**, set *Enable web UI* to Yes
and hit Apply. The UI is under **Utilities > Snapmgr > Snapshots**, behind
the Unraid login. *LAN access on this port* also opens it at
`http://<server>:7890` with no login. The web UI starts with the array and
stops when the array stops; schedules, replication and buddies don't need
it.

Release a new version: commit, then `./build.sh` (needs `gh` logged in).
`./build.sh --local` only builds the package.

## btrfs mounts

All btrfs operations run on the filesystem's top-level subvolume (id 5).
Unraid mounts whole partitions, which already is id 5, so snapmgr just
uses `/mnt/cache`, `/mnt/disk1`, etc. If a filesystem is only mounted on
some other subvolume, snapmgr mounts its top level at
`/run/snapmgr/<uuid>` and unmounts it when it stops. Subvolume paths in
the UI and API are relative to the top level.

Snapshots go to `.snapshots/<subvolume path>/manual_<timestamp>` at the top level,
read-only. `.snapshots` is created as a subvolume on first use.

## API

All endpoints are under `/api`. A few examples:

- `GET /api/btrfs/filesystems`
- `GET /api/btrfs/subvolumes?mount=/mnt/disk1`
- `POST /api/btrfs/subvolumes` `{"mount","relPath"}` — create a plain subvolume
- `DELETE /api/btrfs/subvolumes` `{"absPath"}`
- `POST /api/btrfs/snapshots` `{"mount","sourceRelPath","readOnly"}` — goes to `.snapshots/<sourceRelPath>/manual_<timestamp>`
- `POST /api/btrfs/rename` `{"mount","oldRelPath","newRelPath"}`
- `POST /api/btrfs/set-default` `{"mount","id"}`
- `GET /api/btrfs/properties?path=/mnt/disk1/data`
- `POST /api/btrfs/properties` `{"path","name","value"}`
- `GET /api/zfs/pools`
- `GET /api/zfs/datasets`
- `POST /api/zfs/datasets` `{"name","properties":{"compression":"zstd"}}`
- `DELETE /api/zfs/datasets` `{"name"}`
- `POST /api/zfs/datasets/rename` `{"oldName","newName"}`
- `GET /api/zfs/snapshots?dataset=tank/appdata`
- `POST /api/zfs/snapshots` `{"dataset","name","recursive"}`
- `DELETE /api/zfs/snapshots` `{"name"}` (full `pool/dataset@snap` name)
- `POST /api/zfs/snapshots/rename` `{"oldName","newName"}`
- `GET /api/zfs/properties?name=tank/appdata`
- `POST /api/zfs/properties` `{"name","property","value"}`
- `POST /api/zfs/properties/inherit` `{"name","property","recursive"}`

## Notes / things to harden before exposing this widely

- No authentication, rate limiting or CSRF protection.
- Recursive `zfs destroy` is intentionally **not** exposed (for either
  datasets or snapshots) to avoid wiping an entire tree from a single UI
  click. `zfs destroy` on a dataset with children/snapshots will simply
  fail with zfs's own error message, which the UI surfaces as-is.
- `btrfs subvolume create` requires the parent directory to already
  exist (unlike `zfs create -p`, which creates intermediate datasets
  automatically) — creating `data/nested/new` in one go will fail unless
  `data/nested` is already there.
- Property editing is a thin proxy over `btrfs property set` / `zfs set`
  with no extra guardrails: e.g. setting a btrfs subvolume's `ro`
  property to `true` makes it read-only immediately, and changing a zfs
  dataset's `mountpoint` will remount it elsewhere. Both are reversible
  but take effect as soon as you hit Save.
- btrfs subvolume "size" isn't shown — real per-subvolume usage requires
  qgroups to be enabled, which isn't assumed here.
