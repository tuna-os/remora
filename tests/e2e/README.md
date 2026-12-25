# End-to-End Tests

`tests/e2e/run.sh` exercises `remora` inside a real booted `bootc` virtual machine (`QEMU` + `OVMF`), verifying the full layering and `bootc switch` lifecycle:

1. Builds a static `remora` binary (`CGO_ENABLED=0`).
2. Installs `quay.io/fedora/fedora-bootc:latest` (with `sshd` enabled) onto a raw disk image via `bootc install to-disk`.
3. Boots the disk in QEMU, where `remora` is already at `/usr/bin/remora` (the e2e base image `COPY`s it in at build time), and runs `remora init`.
4. Adds a `system_files/` overlay (which also carries the `remora` binary into the layered image) and a `build_files/*.sh` script, then runs `remora install htop` (which builds the layered image with `podman build --timestamp 0` and stages it via `bootc switch`).
5. Reboots the VM (asserting a new kernel `boot_id`) and verifies:
   - `bootc status` reports `localhost/remora:latest` with the expected digest,
   - `htop` is installed and on `PATH`,
   - the `system_files/` overlay and `build_files/` output landed in the booted image.
6. Runs `remora build` again with unchanged inputs and verifies the no-op rebuild invariant: the local image ID is unchanged, the booted digest is still one of the image's digests, and `bootc status` shows no staged deployment. The manifest digest may differ, because podman can rewrite only the manifest of the same image; `remora apply` must not switch then. The check is skipped if the upstream base image moved mid-run.
7. Exercises `remora enable` and `remora disable` against `remora-build.timer`.

A failed VM step ends the log with the failed command, the staged and booted image, and remora's last decisions. If the image build failed, the log then ends with the build's own output and error, which the GitHub Actions error annotation also carries.

If the no-op check fails after the rebuild, the annotation and the end of the log show both manifest digests, which values of the image manifest and config differ, what changed in `/etc/remora` since the first boot, which build steps of this boot used podman's cache, and which image layers differ.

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
