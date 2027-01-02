# remora 🐟

**User-friendly local layering for bootc systems, the container-native way.**

A remora rides along on a bigger fish. This remora rides along on your bootc
base image: it keeps a small manifest of packages and customizations, builds
them into a local derived image, and rebases your system to it — rebuilding
automatically whenever the base updates. It is the container-native answer to
`rpm-ostree install`, and it works on **dnf, zypper, pacman, apt, portage (emerge), and apk** bases.

Based on the local image factory pattern from
[renner0e/server](https://github.com/renner0e/server),
[zerolayer](https://github.com/akdev1l/zerolayer), and the Universal Blue
["locally built, automatically updating custom bootc image"](https://universal-blue.discourse.group/t/locally-built-automatically-updating-custom-bootc-image/11706)
thread.

<!-- hive-contribute-plea: donated-compute appeal, keep in sync across repos -->
## Contribute compute — no code needed

**[Donate time with your AI CLI](https://hub.tunaos.org/#contribute).**

Your machine runs one task at a time using your signed-in AI coding CLI.
The relay alternates between eligible **School** (OS) and **Reef** (apps)
hives after each task. If one hive has no work, the other can continue.

The guide covers prerequisites, verified `just` setup, credentials, provider
costs, and how to stop with Ctrl+C. Your subscription quota or API charges apply.
Never post account credentials or API keys in issues or pull requests.

## How it works

```
remora.yaml + base pin ──► Containerfile ──► podman quadlet (.build)
                                                  │ on schedule / on demand
                                                  ▼
                                    localhost/remora:latest
                                                  │ ExecStartPost: remora apply
                                                  ▼
                    bootc switch localhost/remora:latest@sha256:...
                              (skipped when the digest did not change)
```

- Your customizations live in `/etc/remora/`: a YAML manifest, optional
  `build_files/*.sh` scripts, and a `system_files/` overlay copied over `/`.
- remora generates a Containerfile from them (never edit it by hand) with
  per-package-manager cache mounts and a final `bootc container lint`. The
  overlay, the package transaction, and your build scripts each get their own
  layer, so editing a script does not invalidate the package install.
- The base image is **pinned to a digest** in `/etc/remora/base`. A tag moves
  under you; a digest does not, so two rebuilds a week apart produce the same
  image unless `remora upgrade` moved the pin on purpose.
  A digest written in `base:` itself is yours to move: `upgrade` keeps it.
- A podman-systemd `.build` unit refreshes the pin, rebuilds with
  `--timestamp 0`, and hands off to `remora apply`, which rebases only when
  the built image's digest actually changed. Reboot into the update as usual.

### Why the digest matters

Two details are easy to get wrong and both are load-bearing:

- **Switching to a bare tag is not enough.** `bootc switch
  localhost/remora:latest` hands bootc the same image specification on every
  run, so a rebuild that produced new content under an unchanged tag risks
  never being staged. remora resolves the freshly built digest and switches to
  `tag@sha256:...`.
- **Reproducible layers make the no-op path real.** `--timestamp 0` plus a
  deterministic Containerfile and a scrub of build-varying state (logs, dnf
  history) means identical inputs produce an identical digest. `remora apply`
  compares that against the staged/booted deployment and does nothing when
  they match — so the nightly timer stops minting a fresh deployment every
  night just to install the same packages again.

## Installation

Remora publishes standalone Linux binaries for amd64 and arm64 on the
[Releases](https://github.com/tuna-os/remora/releases/latest) page. Download
the binary and checksum file for the latest release, verify the download, and
install it in `/usr/local/bin`:

Run this as a script (`bash install-remora.sh`) rather than pasting it line by
line, so that a failed download or a failed checksum stops it before the
`sudo install`:

```bash
#!/usr/bin/env bash
set -euo pipefail

arch=$(uname -m)
case "$arch" in
  x86_64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported architecture: $arch" >&2; exit 1 ;;
esac

# -f makes an HTTP error a non-zero exit instead of a saved error page.
curl -fLO "https://github.com/tuna-os/remora/releases/latest/download/remora-linux-${arch}"
curl -fLO "https://github.com/tuna-os/remora/releases/latest/download/checksums.txt"

# Verify BEFORE installing, and stop here if the hash does not match. remora
# runs as root, installs shims into /usr/local/bin ahead of /usr/bin on PATH,
# and owns a timer that rebases the host image — a binary that failed this
# check must never reach /usr/local/bin.
sha256sum --check --ignore-missing checksums.txt

sudo install -m 0755 "remora-linux-${arch}" /usr/local/bin/remora
rm "remora-linux-${arch}" checksums.txt
```

`checksums.txt` alone proves only transit integrity — it is served from the
same place as the binary. Release binaries (`remora-linux-amd64`,
`remora-linux-arm64`) and `checksums.txt` also carry keyless GitHub artifact
attestations (Sigstore build provenance) linking each file to this repository's
release workflow.

With the [GitHub CLI](https://cli.github.com/), verify provenance of the
downloaded binary and `checksums.txt` before running `sudo install`:

```bash
gh attestation verify "remora-linux-${arch}" --repo tuna-os/remora
gh attestation verify checksums.txt --repo tuna-os/remora
```

`--repo tuna-os/remora` sets the trust root so verification passes only for
attestations signed with a short-lived Sigstore certificate tied to a workflow
in `tuna-os/remora` and recorded in Sigstore's transparency log. Earlier
releases without provenance metadata publish `checksums.txt` only.

To build from source instead, install the Go version declared in `go.mod`,
clone this repository, and run:

```bash
go build -o remora ./cmd/remora
sudo install -m 0755 remora /usr/local/bin/remora
```

## Quickstart

```bash
sudo remora init                 # set up /etc/remora + quadlet + timer
sudo remora install htop vim     # layer packages, rebuild, rebase
sudo remora enable               # rebuild automatically (default: daily 04:00)
remora status
```

Coming from `rpm-ostree install`? The
[rpm-ostree migration guide](docs/migrating-from-rpm-ostree.md) maps its
commands and state onto remora's and ends with a checklist for moving an
existing system over.

## Manifest (`/etc/remora/remora.yaml`)

```yaml
base: ""                  # empty = follow the booted image
package_manager: ""       # empty = auto-detect (dnf | zypper | pacman | apt | portage | apk)
packages:
  - htop
  - tailscale
remove: []                # base packages to uninstall (dnf, apt, pacman)
lock_base: false          # true = only add; base packages keep their version (dnf, apt)
extra_run:                # verbatim shell, runs BEFORE package install —
  - dnf config-manager addrepo --from-repofile=https://pkgs.tailscale.com/stable/fedora/tailscale.repo
image: localhost/remora:latest
schedule: "*-*-* 04:00:00"
lockfile: true            # omit for auto; false forces installing from the list above
nix:                      # optional: Nix packages baked into the image
  nixpkgs: github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567  # must pin a commit
  packages: [ripgrep, helix]   # attribute paths in that nixpkgs
```

- **`build_files/*.sh`** run in lexical order at the end of the build —
  enable services, tweak configs, or call exotic builders (this is where a
  [BuildStream](https://buildstream.build/) `bst build && bst checkout` step
  would go; remora doesn't wrap bst, it just gives it a home).
- **`system_files/`** is copied onto `/` verbatim (e.g.
  `system_files/etc/sysctl.d/99-tuning.conf`).
- **`lockfile`** (see [Lockfiles](#lockfiles)): leave it unset for auto,
  `false` opts out, and `true` also resolves on dnf bases without the manifest
  plugin, by a trial install.

### Keeping the base as shipped: `lock_base`

A package you layer can pull in a newer version of a library the base image
already has, and then the running system is no longer the one the image was
tested as. With `lock_base: true` the package step may only add: every
installed package keeps its version, and the build fails if a package would
need a newer one. A distribution can ship it in its default manifest.

The trade-off is that an install can fail until the base image catches up with
the repository. Layered packages then move when the base does, and no lockfile
is used. It works on dnf and apt bases. It is not offered on pacman bases,
because Arch does not support installing without upgrading. It does not cover
what `extra_run` or `build_files/` scripts do.

### Removing base packages: `remove`

```yaml
remove:
  - toolbox
```

Listed packages are uninstalled before `packages:` are installed, and names
the base does not have are skipped. It works on dnf, apt and pacman bases.
`remora remove PKG` only takes a package out of `packages:`; it does not edit
this list. `remove` and `lock_base` cannot be used together.

### Local package files

A package file in `system_files/` can be named by its path in `packages:`:

```yaml
packages:
  - /usr/share/remora-rpms/example-1.0-1.x86_64.rpm   # from system_files/usr/share/remora-rpms/
```

### Going back to the base image

`sudo remora reset` switches bootc back to the base image, without the local
layer, and turns off remora's rebuild triggers. Reboot to finish. The manifest
is kept, so `remora enable` and `remora build` bring the layer back.

### Labels

The local image carries `io.github.bootc-dev.local.remote-base-ref` (the image
it follows) and `io.github.bootc-dev.local.builder`, the names
[proposed upstream](https://forge.fedoraproject.org/atomic/tracker/issues/4)
for `bootc status` to read. bootc does not read them yet.

### Keeping the base as shipped: `lock_base`

A package you layer can pull in a newer version of a library the base image
already has, and then the running system is no longer the one the image was
tested as. With `lock_base: true` the package step may only add: every
installed package keeps its version, and the build fails if a package would
need a newer one. A distribution can ship it in its default manifest.

The trade-off is that an install can fail until the base image catches up with
the repository. Layered packages then move when the base does, and no lockfile
is used. It works on dnf and apt bases. It is not offered on pacman bases,
because Arch does not support installing without upgrading. It does not cover
what `extra_run` or `build_files/` scripts do.

### Removing base packages: `remove`

```yaml
remove:
  - toolbox
```

Listed packages are uninstalled before `packages:` are installed, and names
the base does not have are skipped. It works on dnf, apt and pacman bases.
`remora remove PKG` only takes a package out of `packages:`; it does not edit
this list. `remove` and `lock_base` cannot be used together.

### Local package files

A package file in `system_files/` can be named by its path in `packages:`:

```yaml
packages:
  - /usr/share/remora-rpms/example-1.0-1.x86_64.rpm   # from system_files/usr/share/remora-rpms/
```

### Going back to the base image

`sudo remora reset` switches bootc back to the base image, without the local
layer, and turns off remora's rebuild triggers. Reboot to finish. The manifest
is kept, so `remora enable` and `remora build` bring the layer back.

### Labels

The local image carries `io.github.bootc-dev.local.remote-base-ref` (the image
it follows) and `io.github.bootc-dev.local.builder`, the names
[proposed upstream](https://forge.fedoraproject.org/atomic/tracker/issues/4)
for `bootc status` to read. bootc does not read them yet.

### Nix packages

The `nix:` section layers Nix packages next to the distro packages. Nix is not
a `package_manager` value: it is base-independent and composes with every
family. The packages are realised into one system profile in a separate,
digest-pinned build stage and the resulting `/nix` store is copied into the
image, so `bootc status` sees it and `bootc rollback` unwinds it. The profile
is at `/nix/var/nix/profiles/remora`, and `/etc/profile.d/remora-nix.sh`
puts its `bin` on `PATH`.

Design and decisions: [proposal 0002](docs/proposals/0002-nix-packages.md).

- The store is **read-only** at runtime. `nix profile install` on the running
  host cannot work; edit the manifest and rebuild instead.
- There is no runtime GC. Paths leave the image when a rebuild drops them.
- `nixpkgs` must name a commit, not a branch. `remora upgrade` re-pins it:
  it resolves the head of `nix.branch` (default `nixos-unstable`) with
  `git ls-remote` and rewrites `nix.nixpkgs` in `remora.yaml`. Rewriting the
  manifest does not preserve comments.
- Extra flakes go under `nix.inputs`: a map of name to `{url, branch}`, where
  `url` is `github:owner/repo/<40-hex rev>` (`nixpkgs` is a reserved name).
  List their packages as `<input>#<attrpath>`; a bare path still means
  nixpkgs. `remora upgrade` re-pins each input that sets `branch`, and leaves
  the others alone.
- `remora install --nix ripgrep helix` and `remora remove --nix ripgrep` edit
  `nix.packages` (attribute paths, validated) and rebuild, honouring
  `--no-build`. `install --nix` needs an existing `nix:` section with a pinned
  `nixpkgs`; it never creates one. Removing the last package drops the whole
  `nix:` section, and with it the Nix layer.
- Editing `packages:` does not rebuild the Nix closure, and editing `nix:`
  does not rebuild the package layer.
- The Containerfile gains one more `<<'REMORA_EOF'` heredoc (in the Nix
  stage) when `nix:` is set; without it the output is unchanged.

### Examples

Here are realistic configurations for common use cases.

#### Minimal: just packages

Install a few packages with no custom scripts or overlays:

```yaml
# /etc/remora/remora.yaml
base: ""
package_manager: ""
packages:
  - vim
  - htop
  - tmux
image: localhost/remora:latest
schedule: "*-*-* 04:00:00"
```

This is the equivalent of `remora install vim htop tmux` and is all you need for simple package layering. No build scripts or overlays.

#### Service enablement: systemd services + config files

Enable a service and overlay its config file:

```yaml
# /etc/remora/remora.yaml
base: ""
package_manager: ""
packages:
  - podman
  - podman-compose
image: localhost/remora:latest
schedule: "*-*-* 04:00:00"
```

```bash
#!/usr/bin/env bash
# /etc/remora/build_files/10-enable-podman.sh
# Runs as root inside the image build, after packages are installed,
# so no sudo. `systemctl enable` only writes the unit symlinks.
set -euo pipefail
systemctl enable podman.socket
```

```toml
# /etc/remora/system_files/etc/containers/containers.conf
# Copied onto / verbatim; overrides /usr/share/containers/containers.conf.
[containers]
log_driver = "journald"
```

The resulting `/etc/remora` tree (`remora init` creates the directories;
you add the two files):
```
/etc/remora/
├── remora.yaml                    # manifest
├── base                           # pinned base image digest (created by remora)
├── build_files/
│   └── 10-enable-podman.sh
└── system_files/
    └── etc/containers/containers.conf
```

#### Repository setup + packages (dnf example)

Add a package repository before installing packages from it:

```yaml
# /etc/remora/remora.yaml
base: ""
package_manager: ""
packages:
  - tailscale
  - terraform
extra_run:
  - dnf config-manager addrepo --from-repofile=https://pkgs.tailscale.com/stable/fedora/tailscale.repo
  - dnf config-manager addrepo --from-repofile=https://rpm.releases.hashicorp.com/fedora/hashicorp.repo
image: localhost/remora:latest
schedule: "*-*-* 04:00:00"
```

The `extra_run` commands run before the packages are installed, so the repository is ready when `dnf install` is called. For non-dnf bases, replace with package-manager equivalents (e.g., `zypper ar` for zypper, `add-apt-repository` for apt).

### Lockfiles

Where the base image's package manager can resolve a package list to an exact
set, remora does that first and writes `/etc/remora/remora.lock.yaml` into the
build context, which the Containerfile `COPY`s and installs from.

This is what makes an unchanged rebuild free. Without it the build layer's
cache key is the literal string `dnf -y install htop vim`, which never changes
— podman cannot tell whether today's `htop` resolves to the same package as
yesterday's. With a lockfile the cache key is the *resolved set*: nothing
changed upstream ⇒ byte-identical lockfile ⇒ the `COPY` hits cache ⇒ identical
image digest ⇒ `remora apply` skips the rebase entirely.

#### Format and behavior

Today this is implemented for **dnf** (using
[`dnf5 manifest`](https://github.com/rpm-software-management/dnf5) /
`dnf5-plugin-manifest`) and **apt** (using `apt-get` simulation). Resolution
runs in a container started from the pinned base image, never on the host — the
base image's repositories and installed set are what the build will actually see.

Remora delegates the lockfile format directly to the package manager rather
than maintaining its own schema: `dnf5 manifest new --use-system --refresh`
resolves `packages:` (plus their missing dependencies) against the packages
already present in the base image and writes `dnf5`'s native YAML manifest to
`/etc/remora/remora.lock.yaml`, caching repository metadata on the host under
`/var/cache/remora/libdnf5`. During the image build, the generated
Containerfile `COPY`s `remora.lock.yaml` into `/run/remora/remora.lock.yaml`,
runs `dnf5 manifest install --assumeyes --manifest /run/remora/remora.lock.yaml`,
and then removes `/run/remora` so the lockfile itself is not left in the final
image.

An illustrative `remora.lock.yaml` (the exact fields and values are defined
by dnf5, not remora; see the
[dnf5 manifest documentation](https://dnf5.readthedocs.io/en/latest/dnf5.8.html)
and `dnf5 manifest --help` in your base image for the authoritative schema):

```yaml
document: rpm-package-manifest
version: 0.0.1
data:
  packages:
    install:
      - name: htop
        repo_id: fedora
        arches:
          x86_64:
            nevra: htop-3.3.0-3.fc42.x86_64
            checksum: sha256:<digest>
            size: 189000
```

Each entry pins a package to an exact NEVRA, with the repository it came from
and a checksum, so `dnf5 manifest install` fetches precisely those RPMs. Because
the file lists only that resolved set, an unchanged set produces a
byte-identical lockfile — which is what gives the no-op rebuild guarantee.

#### dnf bases without the manifest plugin

Stock `fedora-bootc` does not ship `dnf5-plugin-manifest`. Set
`lockfile: true` there and remora resolves by a trial install instead: it
installs `packages:` in a throwaway container from the base image, writes the
exact versions that added or upgraded to `/etc/remora/remora.lock.txt`, and
the build installs those. Layered packages then update when the repositories
do, not only when the base does. It downloads the packages on every
resolution, so it is not the default. It is skipped when `extra_run` or
`system_files/` can add repositories, which the trial container would not have.

#### When it is written and refreshed

When `packages:` is non-empty and `lockfile: false` is not set in `remora.yaml`:

- **Written / refreshed**: `remora build`, `remora install`, and
  `remora remove` (without `--no-build`), as well as `remora upgrade` and
  `remora rebase` (both with and without `--no-build`, because the base pin
  changed — `remora-build.service` runs `remora upgrade --no-build` in
  `ExecStartPre` right before `podman build`). Each run resolves fresh against
  the current pinned base with `--refresh` and replaces `remora.lock.yaml`
  atomically, so you never need to delete the lockfile by hand after a base
  upgrade or package change.
- **Not written (and any existing lockfile removed)**: `remora init`,
  `remora generate`, `remora install --no-build`, and
  `remora remove --no-build` skip resolution so they do not pull or start the
  base image just to probe it, and clear any previous `remora.lock.yaml` so an
  older resolved set cannot survive unverified. Empty `packages:`,
  `lockfile: false`, and package managers without a resolver also clear any
  stale lockfile.

#### Fallback and troubleshooting

Resolution is entirely best-effort. When it cannot run or fails, remora deletes
any stale `remora.lock.yaml`, falls back to installing directly from `packages:`
(printing `..., spec list)` instead of `..., lockfile)`), and explains why on
stderr:

- **Unavailable** (`podman` missing on the host, or `dnf5` /
  `dnf5-plugin-manifest` missing in the base image):
  `remora: dnf5 manifest is unavailable in <base>; installing from the package list instead`
- **Resolution error** (for example an unreachable repository or unknown
  package): `dnf5 manifest new` output is streamed to stderr, followed by
  `remora: dnf5 manifest failed (<error>); installing from the package list instead`

For scheduled or service builds, inspect `journalctl -u remora-build.service` to
see the stderr diagnostics. Set `lockfile: false` in `/etc/remora/remora.yaml`
to opt out of resolution explicitly.

#### Manual edits unsupported

`remora.lock.yaml` is generated build state — **manual edits are
unsupported**. Any hand-edited changes are overwritten or deleted on the next
`remora` reconciliation (`build`, `install`, `remove`, `upgrade`, `rebase`,
`generate`, or scheduled `remora-build.service` run). To change layered
packages, use `remora install` / `remora remove` or edit `packages:` in
`/etc/remora/remora.yaml`.

## Package-manager shims

```bash
sudo remora shims
```

installs interception shims in `/usr/local/bin`, ahead of `/usr/bin` in PATH.
On some bootc systems that directory is machine-local and writable. On others,
such as fedora-bootc, it is part of the read-only image, so remora puts the
shims in `/etc/remora/system_files/usr/local/bin` instead; run `sudo remora
build` and reboot to get them. `dnf install foo` — which
could never work against a read-only `/usr` anyway — now explains what's
going on and offers to run `remora install foo` for you. Read-only
subcommands (`search`, `info`, `pacman -Q`, …) pass through to the real
binary, and so do `--help`, `--version` and dry-run flags such as
`apt install -s` or the bundled `apt -qs install`, and `emerge --pretend` or
`pacman -S --print`. Options before or after the subcommand (`dnf -y install`,
`apt -t bookworm install`) do not hide it, but `remora install` takes package
names only, so the shim does not pass them on and lists the ones it dropped
(`-y` and `-q` are dropped without a note). `sudo remora shims --remove`
uninstalls; foreign files are never overwritten or deleted.

## `bootc customize` (optional bootc wrapper)

```bash
sudo remora shims --bootc
```

installs a small `bootc` wrapper in `/usr/local/bin` (through the image overlay
where that is read-only, like the shims above). It is separate from the
package-manager shims and is never installed unless you ask.

- `bootc customize ...` runs `remora ...`, so `bootc customize install htop`
  is `remora install htop`.
- A bare `bootc upgrade` on a remora-layered system runs `remora upgrade`,
  which is what picks up new base images there. With any flag it warns and
  passes through to the real `bootc`.
- Every other command passes through unchanged.

It only catches calls that find `/usr/local/bin/bootc` first on `PATH`.
Services that call `/usr/bin/bootc`, including bootc's own update service,
skip it. Some distributions leave `/usr/local/bin` out of sudo's search path;
there, `sudo bootc customize` reaches the real `bootc`, so use it from a root
shell or call `sudo remora` directly. `bootc status` still shows the local
image. `sudo remora shims --remove` takes the wrapper out.

## Arch (pacman) bases

Arch does not support installing a package without upgrading the system, so on
pacman bases each package build runs `pacman -Syu`: the local image gets
current versions of the base's packages along with yours. The kernel, and any
package with files under `/usr/lib/modules`, stays at the base image's
version, because remora does not rebuild the initramfs. A build that would
change the kernel fails. Kernel updates arrive with the base image.

## uupd integration (zero dependencies)

If [uupd](https://github.com/ublue-os/uupd) is present, `remora init` drops
in a plain systemd override so every uupd run rebuilds the local image
*first* — uupd's own gating (battery, metered network, inhibitors) and
notification/reboot handling then apply the fresh build. No remora timer
needed on those systems, and no linkage in either direction: it's one
`Wants=`/`After=` drop-in.

## Commands

| Command | Effect |
|---|---|
| `remora init` | Create `/etc/remora`, install quadlet + timer (+ uupd hook) |
| `remora install PKG...` | Add to manifest, rebuild, rebase |
| `remora remove PKG...` | Remove from manifest, rebuild, rebase |
| `remora list` | Show layered packages |
| `remora build` | Rebuild + rebase now |
| `remora apply` | Rebase to the built image, but only if its digest changed |
| `remora upgrade` | Refresh the pinned base digest, then rebuild + rebase |
| `remora rebase IMAGE` | Point the manifest at a new base image, then rebuild |
| `remora rebase --previous` | Go back to the base pinned before the last upgrade/rebase (kept in `/etc/remora/base.previous`), then rebuild |
| `remora rollback [--clear \| --status]` | Roll back to the previous deployment and hold the rejected build across rebuilds/restarts (`--status` to inspect, `--clear` to lift) |
| `remora enable` / `disable` | Turn automatic rebuilds on/off: the timer and, where uupd is installed, the uupd hook |
| `remora status` | Booted image, manifest summary, timer state |
| `remora generate` | Reconcile the Containerfile, build quadlet, and timer without building |
| `remora shims [--remove]` | Install/remove package-manager interception |
| `remora shims --bootc` | Install the optional `bootc` wrapper |
| `remora layered` | Succeed only if the next boot is remora's local image |
| `remora reset` | Switch back to the base image without the layer, and disable rebuilds |

`--no-build` on install/remove/upgrade/rebase edits state without triggering a
build; `--dir` overrides the state directory (useful for tests/CI); a relative
path is resolved against the current directory. The
installed quadlet and timer follow the state directory that `remora init` set
them up for. A command given another `--dir` writes the build context of that
directory. It leaves installed units unchanged and prints a warning that names
their directory.
`--verbose` (or `REMORA_DIAGNOSTICS=1`) emits structured `slog` diagnostic logs
to stderr (useful for systemd runs via a unit drop-in).
`--apply` and `--soft-reboot auto|required` on `apply` pass through to
`bootc switch` to reboot immediately.

They do not apply to `build`. `remora build` starts `remora-build.service` and
returns; the rebase happens afterwards from that unit, which always calls a
plain `remora apply`. To build and reboot in one sitting, wait for the unit to
finish (`journalctl -fu remora-build.service`), then reboot — the unit's apply
has already staged the new deployment, so a later `remora apply --apply` reports
that there is nothing to do and does not reboot for you.

### `remora upgrade`, not `bootc upgrade`

Once remora has rebased the system onto its local image, `bootc upgrade` no
longer knows how to update you — it sees `containers-storage:localhost/remora:latest`
and cannot recognize the base image underneath the local layer. Use
`remora upgrade`, which refreshes the pinned base digest and rebuilds on top
of it. To go back to a system managed by bootc alone, run
`bootc rebase <base image>` and `remora disable`, which turns off remora's
timer and removes the uupd hook (`/etc/systemd/system/uupd.service.d/10-remora.conf`)
that `remora init` writes on hosts with uupd.

### When a rebuild goes wrong

`bootc rollback` on its own does not persist remora state: it changes which
deployment boots, without telling remora which build failed. Use
`sudo remora rollback` instead to queue `bootc rollback` and record a
persistent hold (`/var/lib/remora/rollback.json`) against the rejected
derived and base digests. While that hold is active, scheduled timer and uupd
rebuilds will not re-apply the rejected build or walk back onto the held base
digest. The hold is lifted automatically once `remora upgrade` finds the
registry serving a different base digest (switching to a new build alone does
not lift it), or you can clear it with
`sudo remora rollback --clear` (inspect with `remora status` or
`remora rollback --status`). See
[runbooks/rollback-a-bad-remora-build.md](runbooks/rollback-a-bad-remora-build.md)
for the full recovery procedure.

For diagnosing build failures, inspecting the generated `Containerfile`,
debugging `podman build` manually, and checking timer logs, see the
[troubleshooting guide](docs/troubleshooting.md).

## Building

```bash
go build ./cmd/remora
go test ./...
```

## License

Apache-2.0
