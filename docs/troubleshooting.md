# Troubleshooting remora builds

This guide covers diagnosing failed or hung `remora` builds, inspecting the
generated build context, running `podman build` manually, resolving common error
messages, checking why automatic rebuilds did not run or produce a new
deployment, and recovering a staged update that was lost at shutdown.

If a rebuild succeeded and staged a deployment that broke the system at
runtime, follow the
[rollback runbook](../runbooks/rollback-a-bad-remora-build.md) first to stop
automation and recover a working boot entry. For the command reference and
manifest format, see the [README](../README.md).

---

## 1. Read `remora-build.service` logs

`remora build`, `remora install`, `remora remove`, `remora upgrade`, and
`remora rebase` (without `--no-build`) all hand off the build to systemd unit
`remora-build.service` and return immediately.

Follow a build in progress:

```bash
journalctl -fu remora-build.service
```

Inspect the most recent logs or logs from a specific timeframe:

```bash
journalctl -u remora-build.service -n 200 --no-pager
journalctl -u remora-build.service --since today --no-pager
journalctl -u remora-build.service -b -1 --no-pager   # previous boot
```

### How to read the output

`remora-build.service` is generated from `/etc/containers/systemd/remora.build`
and runs in three phases:

1. **`ExecStartPre=-remora --dir /etc/remora upgrade --no-build`** — Checks
   the registry with `skopeo` for a newer digest of your base image, refreshes
   `/etc/remora/base`, and regenerates `Containerfile` (and `remora.lock.yaml`
   on `dnf` and `apt` bases). Because the unit prefixes this step with `-`, a transient
   registry error logs a warning and continues building against the existing
   pin rather than aborting.
2. **`podman build`** — Builds the generated `Containerfile` in deterministic
   layers:
   - `FROM scratch AS ctx` + `COPY build_files` / `COPY system_files`
   - `FROM <base>@sha256:...`
   - **Layer 1 (`System files overlay and extra_run`)** — Copies
     `system_files/` onto `/` and runs manifest `extra_run` commands.
   - **Layer 2 (`Packages (manifest)`)** — Optionally `COPY`s
     `remora.lock.yaml`, runs package-manager pre-install setup (such as the
     `dnf` rpmdb copy-up), installs `packages:`, and scrubs variable package
     state (`/var/log/*`, `/var/tmp/*`, dnf history).
   - **Nix stage (optional, when `nix:` is set)** — Builds the Nix profile in
     `nix-build` and copies `/out/` into `/`.
   - **Layer 3 (`User build scripts, in lexical order`)** — Runs each
     `/etc/remora/build_files/*.sh` with `bash` under `set -euo pipefail`,
     printing `remora: running /ctx/build_files/<name>.sh` before each script.
   - **`RUN bootc container lint`** — Validates that the resulting filesystem
     satisfies bootc container rules.
3. **`ExecStartPost`** — Runs `remora --dir /etc/remora apply` (switches only
   if the built image digest changed) and `podman image prune` for bootc-labeled
   local builds older than 168 hours.

Look for the last step header or `remora: running ...` line before the exit
code to see which layer failed.

---

## 2. Inspect the generated `Containerfile` and build context

All build inputs and generated build context live under `/etc/remora/`:

```bash
ls -la /etc/remora
cat /etc/remora/remora.yaml
cat /etc/remora/base
cat /etc/remora/Containerfile
```

What each file is for:

| Path | Role |
|---|---|
| `/etc/remora/remora.yaml` | User manifest (`base`, `package_manager`, `packages`, `extra_run`, `image`, `schedule`, `lockfile`, `nix`) |
| `/etc/remora/base` | Digest-pinned base image ref actually used in `FROM` |
| `/etc/remora/base.previous` | Previous base pin kept by `upgrade` / `rebase` for `--previous` |
| `/etc/remora/Containerfile` | Generated build file (overwritten on every reconcile — never edit by hand) |
| `/etc/remora/remora.lock.yaml` | Resolved package lockfile (present only when lockfile resolution ran and succeeded) |
| `/etc/remora/build_files/*.sh` | Custom scripts executed in lexical order after package installation |
| `/etc/remora/system_files/` | File overlay copied onto `/` in Layer 1 |

To regenerate `/etc/remora/Containerfile` and check manifest/base resolution
without starting a build:

```bash
sudo remora generate
cat /etc/remora/Containerfile
```

> **Note:** `remora generate` skips lockfile resolution and removes any stale
> `remora.lock.yaml`, so the regenerated `Containerfile` uses the plain
> `packages:` install command until the next `remora build` or `upgrade --no-build`.

Also inspect the generated systemd quadlet and timer if unit arguments look
unexpected:

```bash
cat /etc/containers/systemd/remora.build
cat /etc/systemd/system/remora-build.timer
```

---

## 3. Run `podman build` manually for debugging

When `journalctl` output is truncated or you want interactive layer-by-layer
output, run `podman build` directly with the same settings from
`/etc/containers/systemd/remora.build` (`Pull=newer`, `SetWorkingDirectory=/etc/remora`,
`PodmanArgs=--timestamp 0`, and `ImageTag` defaulting to
`localhost/remora:latest`):

```bash
sudo podman build \
  --pull=newer \
  --timestamp 0 \
  --tag localhost/remora:latest \
  /etc/remora
```

If `remora.yaml` sets a custom `image:` field, pass that value to `--tag`
instead of `localhost/remora:latest`.

Useful debugging variations:

```bash
# Capture the full output to a file while watching it (best for finding hangs
# or script errors). Podman prints plain step output when stdout is not a TTY.
sudo podman build \
  --pull=newer \
  --timestamp 0 \
  --tag localhost/remora:latest \
  /etc/remora 2>&1 | tee /tmp/remora-build.log

# Bypass podman layer cache when testing stale cache or mirror issues
sudo podman build \
  --no-cache \
  --pull=newer \
  --timestamp 0 \
  --tag localhost/remora:latest \
  /etc/remora

# Include podman debug logging (registry pulls, mounts, storage)
sudo podman --log-level=debug build \
  --pull=newer \
  --timestamp 0 \
  --tag localhost/remora:latest \
  /etc/remora
```

If the manual build succeeds and you want to stage the new image:

```bash
sudo remora apply
```

---

## 4. Common failure scenarios

### `podman build` hangs or times out

**Likely causes:**
- Registry pull (`--pull=newer` or `skopeo inspect`) stalled on DNS, TLS, or a
  slow mirror.
- A package manager inside the build (`dnf`, `apt-get`, `pacman`, `zypper`,
  `emerge`, `apk`) or `nix build` is waiting on an unreachable mirror or
  substituter.
- A command in `extra_run` or `build_files/*.sh` is waiting for interactive
  confirmation on stdin (there is no TTY inside `remora-build.service`).

**How to diagnose and fix:**

1. Check service status and active podman containers:
   ```bash
   systemctl status remora-build.service
   sudo podman ps
   ```
2. Test registry connectivity directly against the pinned base:
   ```bash
   base_name=$(sed 's/@sha256:.*//' /etc/remora/base)
   sudo skopeo inspect --format '{{.Digest}}' "docker://${base_name}"
   ```
3. Stop the hung service and reproduce manually, teeing the output to a log, to
   see the exact command that stalls:
   ```bash
   sudo systemctl stop remora-build.service
   sudo podman build --pull=newer --timestamp 0 --tag localhost/remora:latest /etc/remora 2>&1 | tee /tmp/remora-build.log
   ```
4. Audit `/etc/remora/remora.yaml` (`extra_run:`) and
   `/etc/remora/build_files/*.sh` to ensure every command runs non-interactively
   (pass `-y` / `--yes` / `--noconfirm`, avoid prompts or `read`).

### Package resolution fails or hits version conflicts

On `dnf` bases, `remora` attempts best-effort lockfile resolution before
building by running `dnf5 manifest new --use-system --refresh` inside a
container started from the base image (caching metadata in
`/var/cache/remora/libdnf5`). On `apt` bases it resolves with an `apt-get -s`
simulation instead, with the same automatic fallback; the specifics below are
for `dnf`.

**Key behaviors to know:**
- **No manifest plugin:** set `lockfile: true` to resolve by a trial install
  instead; that lockfile is `/etc/remora/remora.lock.txt`.
- **Fallback is automatic:** If `dnf5-plugin-manifest` is absent or
  `dnf5 manifest new` fails, `remora` prints
  `remora: dnf5 manifest failed (...); installing from the package list instead`,
  clears any stale `remora.lock.yaml`, and falls back to `dnf -y install`.
- **`extra_run` repos are not present during resolution:** `dnf5 manifest new`
  probes the base image directly before `extra_run` runs. If a package comes
  from a third-party repo added via `extra_run`, resolution fails to find it
  and falls back to Layer 2 (`dnf -y install`), where Layer 1's `extra_run`
  *has* already configured the repo.

**How to diagnose and fix real package/conflict errors:**

1. Check the Layer 2 output in `journalctl -u remora-build.service -n 200 --no-pager`
   for the package manager's dependency or 404 error.
2. Refresh the base pin in case your manifest references package versions that
   expect a newer base:
   ```bash
   sudo remora upgrade --no-build
   ```
3. If `dnf5 manifest` itself resolves incorrectly or misbehaves on a particular
   base, disable lockfile resolution in `/etc/remora/remora.yaml`:
   ```yaml
   lockfile: false
   ```
   Then regenerate and rebuild:
   ```bash
   sudo remora build
   ```
4. If a package was renamed, removed upstream, or conflicts with the base
   image, update the manifest without triggering intermediate builds using
   `--no-build`:
   ```bash
   sudo remora remove conflicting-pkg --no-build
   sudo remora install replacement-pkg --no-build
   sudo remora build
   ```

### Syntax errors or failures in `build_files/*.sh`

Scripts in `/etc/remora/build_files/*.sh` execute in lexical order in Layer 3
using `bash "$script"` under `set -euo pipefail`. Because Layer 3 runs after
the package layer, fixing a build script reuses the cached package layer.

**How to diagnose and fix:**

1. Find which script failed in the logs (`remora: running /ctx/build_files/...`):
   ```bash
   journalctl -u remora-build.service -n 200 --no-pager
   ```
2. Validate shell syntax before rebuilding:
   ```bash
   bash -n /etc/remora/build_files/*.sh
   ```
   If `shellcheck` is installed:
   ```bash
   shellcheck /etc/remora/build_files/*.sh
   ```
3. Check for container build-environment traps:
   - **No running systemd:** `systemctl enable myservice.service` works
     (creates symlinks), while `systemctl start` / `restart` fails because PID 1
     is not systemd inside `podman build`.
   - **No `/home` or user session:** Scripts run as `root` building an OS
     image; `/home` is not part of the image filesystem.
   - **Undefined variables or non-zero exits:** Every script runs under
     `set -euo pipefail`. Guard optional checks with `|| true` or `if ...; then`.
   - **`bootc container lint` failures:** Leaving files under `/run` or
     non-persistent runtime paths causes `RUN bootc container lint` to fail at
     the end of the build. Use `/etc/tmpfiles.d/` (via `system_files/`) for
     runtime directories or clean up temporary files before the script exits.

---

## 5. Common error messages

### `rpmdb` corruption / `database disk image is malformed`

- **Cause:** On `dnf` bootc bases, the base image's RPM database sits in a
  lower read-only overlayfs layer where SQLite cannot perform atomic renames.
  `remora` v0.4.4+ injects a copy-up (`cp -a` + `rpm --rebuilddb`) in Layer 2
  before installing packages. You can still hit this if running an older
  `remora` release, or if an `extra_run` command invokes `rpm`/`dnf` to write
  to the rpmdb in Layer 1 before the copy-up runs.
- **Fix:**
  1. Verify `/etc/remora/Containerfile` contains the `rpmdb_dir` copy-up block
     (if not, upgrade `remora` and run `sudo remora generate`).
  2. Avoid writing to the rpmdb (such as `rpm --import` or `dnf install`) in
     `extra_run`; prefer `dnf config-manager addrepo` in `extra_run` or move
     custom `rpm` steps to `build_files/*.sh` (which runs after Layer 2).
  3. If podman's build cache itself is corrupted, rebuild with `--no-cache`
     (see [Section 3](#3-run-podman-build-manually-for-debugging)) or verify
     storage health:
     ```bash
     sudo podman system check
     ```

### `Permission denied` / `Read-only file system`

- **Running `remora` without `sudo`:** Commands that modify `/etc/remora`,
  systemd units, root's podman storage, or bootc deployments require root.
  Run with `sudo remora ...`.
- **Running `dnf install` / `apt install` directly on the host:** `/usr` is
  read-only on bootc systems. Use `sudo remora install <pkg>` instead (or run
  `sudo remora shims` so direct package-manager invocations redirect
  automatically).
- **Running `nix profile install` at runtime:** The `/nix` store baked by
  `remora` is read-only at runtime. Edit `nix:` in `/etc/remora/remora.yaml`
  and run `sudo remora build`.
- **Registry authentication denied (`unauthorized` / `access denied`):**
  `remora-build.service` runs as `root`, so credentials in your user's
  `~/.config/containers/auth.json` are not visible to it. Log in as root:
  ```bash
  sudo podman login <registry>
  ```
- **File permissions in `system_files/`:** Files under
  `/etc/remora/system_files/` are copied onto `/` preserving mode (`cp -avf`).
  Verify permissions on staged config files or executables:
  ```bash
  find /etc/remora/system_files -ls
  ```

### `no local image localhost/remora:latest — run 'remora build' first`

- **Cause:** `remora apply` ran when no locally built image existed under the
  manifest's `image:` tag (for example, before the first build succeeded or
  after manual `podman rmi`).
- **Fix:**
  ```bash
  sudo remora build
  journalctl -fu remora-build.service
  ```

### `could not pin ... to a digest; building from the unpinned ref`

- **Cause:** `skopeo inspect` could not resolve the digest of `base:` in
  `/etc/remora/remora.yaml` (offline host, typo in image ref, or missing root
  registry credentials).
- **Fix:** Check `base:` in `/etc/remora/remora.yaml` and verify `skopeo` can
  reach it as root:
  ```bash
  sudo skopeo inspect --format '{{.Digest}}' docker://<image:tag>
  ```

### `could not detect package manager` / `probing ... for its package manager`

- **Cause:** An explicit `base:` image could not be probed via `podman run` or
  uses an unrecognized `ID=` in `/etc/os-release`.
- **Fix:** Set `package_manager:` explicitly in `/etc/remora/remora.yaml` to
  one of `dnf`, `zypper`, `pacman`, `apt`, `portage`, or `apk`, then run
  `sudo remora generate`.

### `these packages would change the kernel` (pacman bases)

- **Cause:** A package in `packages:` brought in a kernel or a kernel module
  built for a different kernel than the base image's. remora holds the base's
  kernel because it does not rebuild the initramfs.
- **Fix:** Remove that package from `/etc/remora/remora.yaml`, or use a base
  image that ships the kernel or module you want.

### Manifest validation errors

- `package name "..." contains shell metacharacters`: Remove spaces, quotes, or
  shell operators from `packages:` entries in `/etc/remora/remora.yaml`.
- `nix.nixpkgs must pin a commit, like github:NixOS/nixpkgs/<40-hex rev>`:
  Branches and tags are rejected; pin the full 40-character commit SHA.
- Run `sudo remora generate` after editing `/etc/remora/remora.yaml` to
  validate the manifest immediately without starting a build.

### `Remounting /boot read-write: Invalid argument`

See [Staged update is lost at shutdown](#8-staged-update-is-lost-at-shutdown).

---

## 6. When to use `--no-build`

`--no-build` is supported by `install`, `remove`, `upgrade`, and `rebase`. It
updates `/etc/remora/remora.yaml` and/or `/etc/remora/base` and reconciles the
generated `Containerfile` and systemd units, **without** starting
`remora-build.service`.

Use `--no-build` when you want to:

- **Batch multiple manifest/script changes into one build:**
  ```bash
  sudo remora install --no-build htop ripgrep
  sudo remora remove --no-build nano
  # edit /etc/remora/build_files/*.sh or /etc/remora/remora.yaml
  sudo remora build
  ```
- **Inspect the generated `Containerfile` before building** (for example, after
  moving the base pin):
  ```bash
  sudo remora upgrade --no-build
  cat /etc/remora/Containerfile
  sudo remora build
  ```
- **Recover from a broken input before re-enabling builds** (see the
  [rollback runbook](../runbooks/rollback-a-bad-remora-build.md)):
  ```bash
  sudo remora rebase --previous --no-build
  sudo remora remove broken-pkg --no-build
  sudo remora build
  ```

---

## 7. Timer runs (or doesn't run) and produces no deployment

### Case A: The build ran and succeeded, but `bootc status` shows no new deployment

This is often **expected behavior**. `remora` is designed around reproducible
no-op rebuilds:

- Identical inputs (pinned base digest + deterministic `Containerfile` +
  `--timestamp 0` + `remora.lock.yaml`) produce the exact same image digest.
- `remora apply` checks `bootc status --json` for the currently staged or
  booted digest. When they match, it prints:
  `localhost/remora:latest is already staged or booted (sha256:...) — nothing to do`
  and skips `bootc switch`.

Check what happened on the last run:

```bash
journalctl -u remora-build.service -n 100 --no-pager
sudo bootc status
cat /etc/remora/base
```

Things to check:

1. **A deployment is already staged:** `sudo bootc status` shows a `staged`
   entry waiting for a reboot.
2. **Base pin did not move because the registry was unreachable:** Because
   `ExecStartPre` runs `remora upgrade --no-build` with `-`, an offline error
   is non-fatal and the service rebuilds the old pin (producing the same
   digest). Look for `skopeo inspect` errors near the top of the service log.
3. **Package layer cache hit without a lockfile:** Package managers without a
   lockfile resolver (`zypper`, `pacman`, `portage`, `apk`), and `dnf` or `apt`
   builds where resolution was skipped or failed, key podman's package layer on
   the literal `RUN` command string. If the base pin did not move,
   podman reuses the cached package layer even when repo packages updated.
   Force a fresh package transaction manually when needed:
   ```bash
   sudo podman build --no-cache --pull=newer --timestamp 0 --tag localhost/remora:latest /etc/remora
   sudo remora apply
   ```

### Case B: Automatic rebuilds are not running at all

Check overall status, timer state, and timer logs:

```bash
remora status
systemctl status remora-build.timer
systemctl list-timers --all remora-build.timer
journalctl -u remora-build.timer -u remora-build.service -n 100 --no-pager
```

Common causes and fixes:

- **Timer is disabled or inactive:**
  ```bash
  sudo remora enable
  ```
- **System uses `uupd` (Universal Blue / TunaOS):** On hosts with `uupd`,
  `remora init` hooks rebuilds into `uupd.service` via
  `/etc/systemd/system/uupd.service.d/10-remora.conf` (`Wants=remora-build.service`,
  `After=remora-build.service`). Rebuilds follow `uupd`'s schedule and
  inhibitors (battery, metered network) rather than `remora-build.timer`.
  Inspect `uupd`:
  ```bash
  systemctl cat -- uupd.service | grep -A3 remora
  journalctl -u uupd.service -n 100 --no-pager
  ```
- **Quadlet service not generated or out of date:** Confirm
  `/etc/containers/systemd/remora.build` exists and systemd knows about the
  generated service, then regenerate and reload if needed:
  ```bash
  systemctl cat remora-build.service
  sudo remora generate
  sudo systemctl daemon-reload
  ```

---

## 8. Staged update is lost at shutdown

A rebuild stages a deployment, but after the reboot the host is still on the old
image and nothing is staged. Check the finalize log of the boot that shut down:

```bash
journalctl -b -1 -u ostree-finalize-staged.service
```

This section applies if it shows:

```
error: Remounting /boot read-write: Invalid argument
```

**Cause:** `systemd-gpt-auto-generator` puts `boot.automount` for the unused EFI
system partition over ostree's `/boot`. When it has idled out, finalization at
shutdown can fail. This is an ostree bug, not specific to remora
([bootc#2622](https://github.com/bootc-dev/bootc/issues/2622), a duplicate of
[bootc#2402](https://github.com/bootc-dev/bootc/issues/2402)), fixed in
[ostree 2026.7](https://github.com/ostreedev/ostree/pull/3690). Check the booted
version with `ostree --version`.

**Affected disk layouts:** `/boot` is a directory on the root filesystem (no
separate `/boot` partition), there is an EFI system partition, and `/etc/fstab`
has no entry for `/boot` or the ESP. A default `bootc install to-disk` creates
this layout. It was
[reproduced upstream](https://github.com/ostreedev/ostree/pull/3690) with
fedora-bootc 44 and 45 (UEFI and BIOS), CentOS Stream 9 and 10 (BIOS), and
Silverblue with no ESP line in `/etc/fstab`. Hosts with a separate `/boot`
partition, or a `/boot` or ESP entry in `/etc/fstab`, are not affected.

**Workaround** (affected layouts only, until the booted image has the fixed
ostree): mask the automount and reboot, then stage the image again and reboot
into it:

```bash
sudo systemctl mask boot.automount
sudo systemctl reboot
# after the reboot
sudo remora apply
sudo systemctl reboot
```

The mask lives in `/etc`, so later deployments keep it. Once the booted image
has the fixed ostree, remove it:

```bash
sudo systemctl unmask boot.automount
```
