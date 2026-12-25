# End-to-End Tests

`tests/e2e/run.sh` exercises `remora` inside a real booted `bootc` virtual machine (`QEMU` + `OVMF`), verifying the full layering and `bootc switch` lifecycle:

1. Builds a static `remora` binary (`CGO_ENABLED=0`).
2. Installs `quay.io/fedora/fedora-bootc:44` (with `sshd` enabled) onto a raw disk image via `bootc install to-disk`. The default is pinned to 44 because staged finalization failed on 45 ([#297](https://github.com/tuna-os/remora/issues/297)). The test image also masks `boot.automount`, to work around an [ostree bug](https://github.com/ostreedev/ostree/commit/84188e3) that causes that failure.
3. Boots the disk in QEMU, where `remora` is already at `/usr/bin/remora` (the e2e base image `COPY`s it in at build time), and runs `remora init`.
4. Adds a `system_files/` overlay and a `build_files/*.sh` script, then runs `remora install htop` (which builds the layered image with `podman build --timestamp 0` and stages it via `bootc switch`).
5. Reboots the VM (asserting a new kernel `boot_id`) and verifies:
   - `bootc status` reports `localhost/remora:latest@<digest>` with the expected digest,
   - `htop` is installed and on `PATH`,
   - the `system_files/` overlay and `build_files/` output landed in the booted image.
6. Runs `remora build` again with unchanged inputs and verifies the local image digest is unchanged and `bootc status` shows no staged deployment (the no-op rebuild invariant). The check is skipped if the upstream base image moved mid-run.
7. Exercises `remora enable` and `remora disable` against `remora-build.timer`.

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
