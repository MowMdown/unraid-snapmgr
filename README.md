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
./snapmgr -addr :7890
```

Then open `http://<host>:7890`.

**This tool must run as root** (or with `CAP_SYS_ADMIN` and access to the
`btrfs`/`zfs` binaries) because subvolume and snapshot management on
Linux requires privileged operations.

### Auth

By default there is **no authentication** — anyone who can reach the port
can create/delete snapshots. Set an access token before exposing this
beyond localhost:

```bash
SNAPMGR_TOKEN=some-long-random-string ./snapmgr -addr 0.0.0.0:7890
```

Then visit `http://<host>:7890/?token=some-long-random-string` once; the
browser stores it and sends it as a Bearer token on every request after
that.

## Running on Unraid

The simplest path is the **User Scripts** plugin or a tiny custom Docker
image:

```dockerfile
FROM scratch
COPY snapmgr /snapmgr
ENTRYPOINT ["/snapmgr", "-addr", ":7890"]
```

Run the container with `--privileged` (or at minimum bind-mount `/proc`,
the disks you want to manage, and give it access to the `btrfs`/`zfs`
binaries from the host — easiest is `--privileged -v /:/host` and running
`btrfs`/`zfs` against host-mounted paths, but the straightforward option
is running the binary directly on the Unraid host via User Scripts /
`go` array boot script rather than in a container, since Unraid's array
disks are already mounted on the host with `btrfs`/`zfs` available).

## Important assumption (btrfs)

Each btrfs filesystem is expected to be mounted at its **top-level
subvolume** (id 5) — i.e. the default whole-disk mount, not a mount
pinned to a specific `subvol=`/`subvolid=`. This is how Unraid mounts
btrfs array/pool disks by default. Under this assumption, subvolume
paths reported by the API/UI are simply relative to the mountpoint.

## API

All endpoints are under `/api`. A few examples:

- `GET /api/btrfs/filesystems`
- `GET /api/btrfs/subvolumes?mount=/mnt/disk1`
- `POST /api/btrfs/subvolumes` `{"mount","relPath"}` — create a plain subvolume
- `DELETE /api/btrfs/subvolumes` `{"absPath"}`
- `POST /api/btrfs/snapshots` `{"mount","sourceAbsPath","destRelPath","readOnly"}`
- `POST /api/btrfs/rename` `{"oldAbsPath","newAbsPath"}`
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

- No rate limiting or CSRF protection beyond the bearer token.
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
