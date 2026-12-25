# End-to-End Tests

`tests/e2e/run.sh` exercises `remora` inside a real booted `bootc` virtual machine (`QEMU` + `OVMF`), verifying the full layering and `bootc switch` lifecycle:

1. Builds a static `remora` binary (`CGO_ENABLED=0`).
2. Installs `quay.io/fedora/fedora-bootc:latest` (with `sshd` enabled) onto a raw disk image via `bootc install to-disk`.
3. Boots the disk in QEMU, where `remora` is already at `/usr/local/bin/remora` (the e2e base image installs it there at build time), and runs `remora init`.
4. Adds a `system_files/` overlay (which also carries `remora` into the layered image, because `/usr/local` is part of the image and does not survive a rebase) and a `build_files/*.sh` script, then runs `remora install htop` (which builds the layered image with `podman build --timestamp 0` and stages it via `bootc switch`).
5. Reboots the VM (asserting a new kernel `boot_id`), waits for boot to finish, including the boot-time `remora-build.service`, and verifies:
   - `bootc status` reports `localhost/remora:latest@sha256:…` with the expected digest,
   - `htop` is installed and on `PATH`,
   - the `system_files/` overlay and `build_files/` output landed in the booted image.
6. Runs `remora build` again with unchanged inputs and verifies the local image digest is unchanged and `bootc status` shows no staged deployment (the no-op rebuild invariant). The digest check is skipped if the upstream base image moved mid-run. The staged-deployment checks here and in step 5 are skipped if it moved at any time since the install.
7. Exercises `remora enable` and `remora disable` against `remora-build.timer`.

On failure the log ends with the failed check (or the last host step), after the service journal tail, a short deployment summary and the previous boot's `ostree-finalize-staged.service` journal; before that journal it shows the `/boot` mounts and the state of `boot.automount`. On GitHub Actions that last line is an `::error::` annotation, so the check run shows the reason.

As a workaround, the e2e base image masks `boot.automount`, which is suspected of covering `/boot` so that a staged deployment is not applied at shutdown.

## Prerequisites

- `go`, `podman`, `qemu-system-x86_64`, `ovmf`, `losetup`, `blkid`, `partprobe`, `udevadm`, `jq`, `ssh`/`scp`/`ssh-keygen`, `sudo`
- Hardware KVM (`/dev/kvm`) is recommended (the script falls back to TCG if unavailable)

## Running

```bash
just e2e
# or
bash tests/e2e/run.sh
```

Environment overrides: `BASE_IMAGE`, `TEST_PKG`, `DISK_SIZE`, `FILESYSTEM`, `SSH_PORT`, `SSH_TIMEOUT_SEC`, `WORK_DIR`, `KEEP_WORK_DIR=1`.
