# End-to-End Tests

`tests/e2e/run.sh` exercises `remora` inside a real booted `bootc` virtual machine (`QEMU` + `OVMF`), verifying the full layering and `bootc switch` lifecycle:

1. Builds a static `remora` binary (`CGO_ENABLED=0`).
2. Installs `quay.io/fedora/fedora-bootc:latest` (with `sshd` enabled) onto a raw disk image via `bootc install to-disk`.
3. Boots the disk in QEMU, where `remora` is already at `/usr/local/bin/remora` (the e2e base image installs it there at build time), and runs `remora init`.
4. Adds a `system_files/` overlay (which also carries `remora` into the layered image, because the upstream base has none) and a `build_files/*.sh` script, then runs `remora install htop` (which builds the layered image with `podman build --timestamp 0` and stages it via `bootc switch`).
5. Reboots the VM (asserting a new kernel `boot_id`), waits for boot to finish, including the boot-time `remora-build.service`, and verifies:
   - `bootc status` reports `localhost/remora:latest`, bare or pinned to its own digest, with the expected digest and nothing staged,
   - `htop` is installed and on `PATH`,
   - the `system_files/` overlay and `build_files/` output landed in the booted image.
6. Runs `remora build` again with unchanged inputs and verifies the no-op rebuild invariant: the local image ID is unchanged, the booted digest is still one of the image's digests, and `bootc status` shows no staged deployment. The manifest digest may differ, because podman can rewrite only the manifest of the same image; `remora apply` must not switch then. The check is skipped if the upstream base image moved mid-run. If it moved at any time since the install, the booted-digest and staged-deployment checks here and the staged-deployment check in step 5 are skipped.
7. Installs the `bootc` wrapper (`remora shims --bootc`), through the image overlay where `/usr/local` is read-only, checks that `remora layered` recognises the booted deployment and that `customize` reaches remora, and removes it again.
8. Exercises `remora enable` and `remora disable` against `remora-build.timer`.

A failed VM step ends the log with the reason (the step, and the failed command or message), after the staged and booted image and remora's last decisions. On GitHub Actions an `::error::` annotation carries the reason to the check run. If the image build failed, the log also shows the build's own output and error, which the annotation carries too.

If a successful rebuild left the wrong result (the no-op check, or a deployment staged after the reboot), the annotation and the log show both digests, which values of the image manifest and config differ from the first boot, what changed in `/etc/remora`, which build steps of this boot used podman's cache, and which image layers differ.

The e2e base image masks `boot.automount`. The installed disk has no separate `/boot` partition, so ostree before 2026.7 can otherwise fail to finalize a staged deployment at reboot ([bootc#2402](https://github.com/bootc-dev/bootc/issues/2402)).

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
