#!/usr/bin/env bash
# End-to-end test for remora inside a real booted bootc VM (QEMU + OVMF).
#
# Installs quay.io/fedora/fedora-bootc onto a disk image, boots it in QEMU,
# runs remora init + remora install + podman build + bootc switch, reboots into
# the layered deployment, verifies the package/overlay/build-script artifacts,
# and asserts that an unchanged rebuild is a real no-op.
#
# Requirements on the host:
#   go, podman, qemu-system-x86_64, OVMF (UEFI CODE+VARS), losetup, blkid,
#   partprobe, udevadm, ssh, scp, ssh-keygen, jq, truncate, sudo.
# Hardware KVM (/dev/kvm) is strongly recommended; falls back to TCG if absent.

set -euo pipefail

BASE_IMAGE="${BASE_IMAGE:-quay.io/fedora/fedora-bootc:latest}"
TEST_PKG="${TEST_PKG:-htop}"
DISK_SIZE="${DISK_SIZE:-24G}"
FILESYSTEM="${FILESYSTEM:-xfs}"
SSH_PORT="${SSH_PORT:-2222}"
SSH_TIMEOUT_SEC="${SSH_TIMEOUT_SEC:-240}"
KEEP_WORK_DIR="${KEEP_WORK_DIR:-0}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK_DIR="${WORK_DIR:-$(mktemp -d /var/tmp/remora-e2e.XXXXXX)}"
INSTALL_IMAGE="localhost/remora-e2e-base:latest"
SSH_KEY="$WORK_DIR/test_key"

LOOP_DEV=""
MNT_DIR=""
BOOT_MNT=""
QEMU_PID=""
TAIL_PID=""
LAST_STEP="(none)"
# Where a failed check block records its reason, inside the VM.
FAILURE_FILE="${FAILURE_FILE:-/run/remora-e2e-failed}"

step() {
    LAST_STEP="$*"
    printf '[e2e %s] %s\n' "$(date -u +%H:%M:%S)" "$*"
}

die() {
    printf '[e2e ERROR] %s\n' "$*" >&2
    exit 1
}

# Short state of the VM, for the log of a failed run.
vm_diagnostics() {
    vm_ssh "journalctl -b -u remora-build.service --no-pager -n 40 | cut -c1-250" >&2 || true
    vm_ssh bash >&2 <<'EOF' || true
bootc status --json | jq -r '.status as $s | ("staged", "booted", "rollback")
    | "\(.): \($s[.].image.image.image // "none") \($s[.].image.imageDigest // "")"' | cut -c1-250
echo "localhost/remora:latest: $(podman inspect --format '{{.Digest}}' localhost/remora:latest)"
EOF
    # An automount over /boot can stop a staged deployment from being applied.
    vm_ssh "{ findmnt -R /boot; systemctl is-enabled boot.automount; } | cut -c1-250" >&2 || true
    # A staged deployment is applied at shutdown, so this is the previous boot.
    vm_ssh "journalctl -b -1 -u ostree-finalize-staged.service --no-pager -n 20 | cut -c1-250" >&2 || true
}

# On GitHub Actions the reason is an error annotation, readable from the check
# run without the log. The runner decodes %25, %0D and %0A.
report_failure() {
    local reason="$1"
    if [ -n "${GITHUB_ACTIONS:-}" ]; then
        reason=${reason//\%/%25}
        reason=${reason//$'\r'/%0D}
        reason="::error::${reason//$'\n'/%0A}"
    fi
    printf '%s\n' "$reason" >&2
}

cleanup() {
    # $? is the status the script is exiting with. The checks run in the VM are
    # silent, so on failure show its state before it is stopped.
    local status=$? last_step="$LAST_STEP" failure=""
    if [ "$status" -ne 0 ] && [ -n "$QEMU_PID" ]; then
        vm_diagnostics
        failure=$(vm_ssh "cat $FAILURE_FILE" 2>/dev/null) || failure=""
    fi
    if [ -n "$TAIL_PID" ]; then
        kill "$TAIL_PID" 2>/dev/null || true
    fi
    if [ -n "$QEMU_PID" ]; then
        step "Stopping QEMU (PID $QEMU_PID)..."
        kill "$QEMU_PID" 2>/dev/null || sudo kill "$QEMU_PID" 2>/dev/null || true
        wait "$QEMU_PID" 2>/dev/null || true
    fi
    if [ -n "$BOOT_MNT" ]; then
        sudo umount "$BOOT_MNT" 2>/dev/null || true
        sudo rmdir "$BOOT_MNT" 2>/dev/null || true
    fi
    if [ -n "$MNT_DIR" ]; then
        sudo umount "$MNT_DIR" 2>/dev/null || true
        sudo rmdir "$MNT_DIR" 2>/dev/null || true
    fi
    if [ -n "$LOOP_DEV" ]; then
        step "Detaching loop device $LOOP_DEV..."
        sudo losetup -d "$LOOP_DEV" 2>/dev/null || true
    fi
    if [ "$KEEP_WORK_DIR" = "0" ] && [ -d "$WORK_DIR" ]; then
        sudo rm -rf "$WORK_DIR" 2>/dev/null || rm -rf "$WORK_DIR" || true
    fi
    # Last, so that the job log ends with the reason.
    if [ "$status" -ne 0 ]; then
        report_failure "${failure:-[e2e FAILED] during host step: $last_step}"
    fi
}
trap cleanup EXIT

find_ovmf() {
    local pair code vars
    local -a pairs=(
        "/usr/share/OVMF/OVMF_CODE_4M.fd:/usr/share/OVMF/OVMF_VARS_4M.fd"
        "/usr/share/OVMF/OVMF_CODE.fd:/usr/share/OVMF/OVMF_VARS.fd"
        "/usr/share/edk2/ovmf/OVMF_CODE.fd:/usr/share/edk2/ovmf/OVMF_VARS.fd"
        "/usr/share/edk2-ovmf/x64/OVMF_CODE.fd:/usr/share/edk2-ovmf/x64/OVMF_VARS.fd"
    )
    for pair in "${pairs[@]}"; do
        code="${pair%%:*}"
        vars="${pair##*:}"
        if [ -f "$code" ] && [ -f "$vars" ]; then
            OVMF_CODE="$code"
            OVMF_VARS_TEMPLATE="$vars"
            return 0
        fi
    done
    return 1
}

preflight() {
    step "Checking host prerequisites..."
    local cmd
    for cmd in go podman qemu-system-x86_64 ssh scp ssh-keygen losetup blkid partprobe udevadm jq truncate sudo; do
        command -v "$cmd" >/dev/null 2>&1 || die "missing required command: $cmd"
    done
    find_ovmf || die "no matched OVMF CODE+VARS firmware pair found"
    step "Using OVMF CODE=$OVMF_CODE VARS=$OVMF_VARS_TEMPLATE"
}

pull_with_retries() {
    local image="$1"
    local i
    for i in 1 2 3; do
        if sudo podman pull "$image"; then
            return 0
        fi
        [ "$i" -lt 3 ] || return 1
        sleep $((i * 10))
    done
}

build_binary() {
    step "Building static remora binary..."
    (
        cd "$REPO_ROOT"
        CGO_ENABLED=0 go build -o "$WORK_DIR/remora" ./cmd/remora
    )
}

prepare_base_image() {
    step "Pulling $BASE_IMAGE..."
    pull_with_retries "$BASE_IMAGE" || die "failed to pull $BASE_IMAGE"

    step "Building SSH-enabled base image ($INSTALL_IMAGE)..."
    local cf="$WORK_DIR/Containerfile.e2e-base"
    cat > "$cf" <<EOF
FROM $BASE_IMAGE
COPY remora /tmp/remora
# The documented install path. It is part of the image, so the init step also
# puts the binary in the overlay of the layered image.
RUN mkdir -p "\$(readlink -m /usr/local/bin)" && \\
    install -m 0755 /tmp/remora /usr/local/bin/remora && rm /tmp/remora
# systemd-gpt-auto-generator can automount the ESP over /boot, and its idle
# timeout then keeps a staged deployment from being applied at shutdown.
RUN systemctl enable sshd && \\
    mkdir -p /etc/ssh/sshd_config.d && \\
    printf 'PermitRootLogin prohibit-password\n' > /etc/ssh/sshd_config.d/90-e2e.conf && \\
    systemctl mask bootc-fetch-apply-updates.timer && \\
    systemctl mask boot.automount
# Keep the journal across the reboot, for diagnostics of a failed run.
RUN mkdir -p /etc/systemd/journald.conf.d && \\
    printf '[Journal]\nStorage=persistent\n' > /etc/systemd/journald.conf.d/90-e2e.conf
EOF
    sudo podman build --quiet -t "$INSTALL_IMAGE" -f "$cf" "$WORK_DIR"
}

create_disk() {
    step "Creating sparse disk image ($DISK_SIZE, $FILESYSTEM)..."
    rm -f "$SSH_KEY" "$SSH_KEY.pub"
    ssh-keygen -t ed25519 -N "" -f "$SSH_KEY" >/dev/null

    truncate -s "$DISK_SIZE" "$WORK_DIR/disk.raw"
    LOOP_DEV=$(sudo losetup --show -f -P "$WORK_DIR/disk.raw")
    step "Attached $LOOP_DEV"

    sudo podman run --privileged --pid=host --rm \
        --security-opt label=disable \
        -v /dev:/dev \
        -v /var/tmp:/var/tmp \
        -v /tmp:/tmp \
        -v "$WORK_DIR":/workspace \
        "$INSTALL_IMAGE" \
        bootc install to-disk \
        --generic-image \
        --filesystem "$FILESYSTEM" \
        --root-ssh-authorized-keys /workspace/test_key.pub \
        "$LOOP_DEV"

    sudo losetup -d "$LOOP_DEV"
    LOOP_DEV=$(sudo losetup --show -f -P "$WORK_DIR/disk.raw")
    sudo partprobe "$LOOP_DEV" 2>/dev/null || true
    sudo udevadm settle 2>/dev/null || true

    BOOT_MNT="$WORK_DIR/mnt-boot"
    mkdir -p "$BOOT_MNT"
    local part entries conf patched=0
    for part in "${LOOP_DEV}"p*; do
        [ -b "$part" ] || continue
        sudo mount "$part" "$BOOT_MNT" 2>/dev/null || continue
        for entries in "$BOOT_MNT/loader/entries" "$BOOT_MNT/boot/loader/entries"; do
            [ -d "$entries" ] || continue
            for conf in "$entries"/*.conf; do
                [ -f "$conf" ] || continue
                if ! grep -q 'console=ttyS0' "$conf"; then
                    sudo sed -i 's|^\(options .*\)$|\1 console=ttyS0,115200n8 console=tty0 systemd.log_level=info plymouth.enable=0 systemd.show_status=1|' "$conf"
                    patched=$((patched + 1))
                fi
            done
        done
        sudo umount "$BOOT_MNT"
    done
    rmdir "$BOOT_MNT"
    BOOT_MNT=""
    [ "$patched" -gt 0 ] || die "did not find any BLS entries to patch on $LOOP_DEV"
    step "Patched $patched BLS entry/entries for serial console output."

    sudo losetup -d "$LOOP_DEV"
    LOOP_DEV=""
}

vm_ssh() {
    ssh -i "$SSH_KEY" -p "$SSH_PORT" \
        -o BatchMode=yes \
        -o ConnectTimeout=3 \
        -o StrictHostKeyChecking=no \
        -o UserKnownHostsFile=/dev/null \
        -o LogLevel=ERROR \
        root@localhost "$@"
}

# Runs the script on stdin in the VM. A failed check there is reported with the
# block's name, its line and the command, and saved for cleanup to repeat.
# Command substitutions inherit the trap, where a non-zero status can be
# expected, so only the block's own shell reports. A real failure in one still
# fails the command around it.
vm_check() {
    local name="$1" script
    shift
    # The trap's line numbers count the two prelude lines; subtract them.
    script=$(
        printf 'block=%q failure_file=%q\n' "$name" "$FAILURE_FILE"
        cat <<'PRELUDE'
e2e_failed() { [ "$BASH_SUBSHELL" -eq 0 ] || return 0; local msg="[e2e FAILED] block $block: $1"; msg=${msg//$'\n'/ }; msg=${msg:0:250}; echo "$msg" >&2; echo "$msg" >"$failure_file" || true; }; set -E; trap 'e2e_failed "line $((LINENO - 2)): $BASH_COMMAND"' ERR
PRELUDE
        cat
    )
    vm_ssh bash -s -- "$@" <<<"$script"
}

# SSH is back before boot has finished, and remora-build.service runs at boot.
wait_for_boot_build() {
    vm_check boot-wait <<'EOF'
set -euo pipefail
# A degraded system also exits non-zero; only 124 means boot did not finish.
status=0
timeout 900 systemctl is-system-running --wait || status=$?
if [ "$status" -eq 124 ]; then
    e2e_failed "boot did not finish within 900s"
    exit 1
fi
state=$(systemctl is-active remora-build.service || true)
case "$state" in
    failed | activating)
        e2e_failed "remora-build.service is $state after boot"
        exit 1
        ;;
esac
EOF
}

start_vm() {
    local vars="$WORK_DIR/ovmf_vars.fd"
    cp "$OVMF_VARS_TEMPLATE" "$vars"
    chmod u+w "$vars"
    truncate -s "$(stat -c %s "$OVMF_CODE")" "$vars"

    local kvm_flag="" cpu_flag="-cpu max"
    if [ -e /dev/kvm ] && [ -r /dev/kvm ] && [ -w /dev/kvm ]; then
        kvm_flag="-enable-kvm"
        cpu_flag="-cpu host"
        step "Launching QEMU with KVM acceleration..."
    else
        step "Launching QEMU without KVM (/dev/kvm unavailable or not writable; using TCG)..."
    fi

    : > "$WORK_DIR/qemu.log"
    # shellcheck disable=SC2086
    qemu-system-x86_64 \
        -machine q35 \
        -m 4096 \
        -smp 2 \
        -nographic \
        $kvm_flag \
        $cpu_flag \
        -drive if=pflash,format=raw,readonly=on,file="$OVMF_CODE" \
        -drive if=pflash,format=raw,file="$vars" \
        -drive file="$WORK_DIR/disk.raw",format=raw,if=virtio \
        -netdev user,id=n1,hostfwd=tcp::"$SSH_PORT"-:22 \
        -device virtio-net-pci,netdev=n1 \
        < /dev/null > "$WORK_DIR/qemu.log" 2>&1 &
    QEMU_PID=$!

    tail -F -q -n 0 --pid="$QEMU_PID" "$WORK_DIR/qemu.log" 2>/dev/null \
        | sed -u 's/\x1b\[[0-9;]*[a-zA-Z]//g' \
        | grep --line-buffered -E '\[FAILED\]|Failed to start|Kernel panic|emergency|Welcome to|Booting|sshd' \
        | awk '{ print "[vm] " $0; fflush() }' &
    TAIL_PID=$!
}

wait_for_ssh() {
    local label="$1"
    local prev_boot_id="${2:-}"
    local start=$SECONDS
    local attempt=0
    local boot_id=""

    while [ $((SECONDS - start)) -le "$SSH_TIMEOUT_SEC" ]; do
        if ! kill -0 "$QEMU_PID" 2>/dev/null; then
            echo "=== QEMU serial log tail ===" >&2
            tail -n 100 "$WORK_DIR/qemu.log" >&2 || true
            die "QEMU exited unexpectedly while waiting for $label"
        fi
        if boot_id=$(vm_ssh "cat /proc/sys/kernel/random/boot_id" 2>/dev/null) && [ -n "$boot_id" ]; then
            if [ -z "$prev_boot_id" ] || [ "$boot_id" != "$prev_boot_id" ]; then
                step "$label ready after $((SECONDS - start))s (boot_id=$boot_id)"
                if [ -n "$TAIL_PID" ]; then
                    kill "$TAIL_PID" 2>/dev/null || true
                    TAIL_PID=""
                fi
                printf '%s' "$boot_id" > "$WORK_DIR/last_boot_id"
                return 0
            fi
        fi
        attempt=$((attempt + 1))
        if [ $((attempt % 5)) -eq 0 ]; then
            step "Waiting for $label ($((SECONDS - start))s elapsed)..."
        fi
        sleep 3
    done

    echo "=== QEMU serial log tail ===" >&2
    tail -n 100 "$WORK_DIR/qemu.log" >&2 || true
    die "timed out waiting for $label after ${SSH_TIMEOUT_SEC}s"
}

run_vm_tests() {
    local boot_id_1 boot_id_2

    wait_for_ssh "initial VM boot"
    boot_id_1=$(cat "$WORK_DIR/last_boot_id")

    step "Checking remora binary baked into the image..."
    vm_ssh "remora --help >/dev/null"

    step "Pre-pulling base image inside VM (with retries)..."
    vm_check pre-pull "$BASE_IMAGE" <<'EOF'
set -euo pipefail
base="$1"
for i in 1 2 3; do
    podman pull "$base" && exit 0
    [ "$i" -lt 3 ] || false
    sleep $((i * 10))
done
EOF

    step "Initializing /etc/remora and staging overlay + build script..."
    vm_check init "$BASE_IMAGE" <<'EOF'
set -euo pipefail
base="$1"
mkdir -p /etc/remora
cat > /etc/remora/remora.yaml <<YAML
base: ${base}
packages: []
YAML
remora init

test -s /etc/remora/base
grep -q "^${base}@sha256:" /etc/remora/base
grep -q "^FROM ${base}@sha256:" /etc/remora/Containerfile
test -f /etc/containers/systemd/remora.build
test -f /etc/systemd/system/remora-build.timer

mkdir -p /etc/remora/system_files/etc/ssh/sshd_config.d
printf 'PermitRootLogin prohibit-password\n' > /etc/remora/system_files/etc/ssh/sshd_config.d/90-e2e.conf
printf 'remora-e2e-overlay-ok\n' > /etc/remora/system_files/etc/remora-e2e-marker
# The layered image is built from the upstream base, which has no remora.
install -D -m 0755 /usr/local/bin/remora /etc/remora/system_files/usr/local/bin/remora

mkdir -p /etc/remora/build_files
cat > /etc/remora/build_files/10-e2e.sh <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
systemctl enable sshd
systemctl mask bootc-fetch-apply-updates.timer
printf 'remora-e2e-buildfile-ok\n' > /usr/share/remora-e2e-buildfile
SCRIPT
chmod 0755 /etc/remora/build_files/10-e2e.sh
EOF

    step "Running remora install $TEST_PKG (build + bootc switch)..."
    if ! vm_ssh "remora install $TEST_PKG"; then
        vm_ssh "journalctl -u remora-build.service --no-pager || true; cat /etc/remora/Containerfile || true" >&2 || true
        die "remora install $TEST_PKG failed"
    fi

    step "Verifying staged deployment before reboot..."
    local staged_digest
    staged_digest=$(vm_check staged "$TEST_PKG" <<'EOF'
set -euo pipefail
pkg="$1"
# Every check below is silent, so say which one failed and what it saw.
report() {
    [ "$BASH_SUBSHELL" -eq 0 ] || return 0
    echo "staged verification failed: $1" >&2
    echo "local digest: ${local_digest:-unset}, staged digest: ${staged_digest:-unset}" >&2
    bootc status --json >&2 || true
}
trap 'e2e_failed "line $((LINENO - 2)): $BASH_COMMAND"; report "$BASH_COMMAND"' ERR
# Capture first: under pipefail, grep -q exiting early can kill remora with SIGPIPE.
list_out=$(remora list)
grep -qx "$pkg" <<<"$list_out"
status_out=$(remora status)
grep -q 'localhost/remora:latest' <<<"$status_out"
bootc status --json | jq -e '
    .status.staged != null and
    .status.staged.image.image.image == "localhost/remora:latest@" + .status.staged.image.imageDigest and
    .status.staged.image.image.transport == "containers-storage"
' >/dev/null
local_digest=$(podman inspect --format '{{.Digest}}' localhost/remora:latest)
staged_digest=$(bootc status --json | jq -r '.status.staged.image.imageDigest')
test -n "$local_digest"
test "$local_digest" = "$staged_digest"
printf '%s' "$staged_digest"
EOF
    )
    step "Staged deployment digest: $staged_digest"

    local base_before_reboot
    base_before_reboot=$(vm_ssh "cat /etc/remora/base")

    step "Rebooting VM into layered remora image..."
    vm_ssh "systemctl reboot" || true
    sleep 5
    wait_for_ssh "post-switch VM boot" "$boot_id_1"
    boot_id_2=$(cat "$WORK_DIR/last_boot_id")
    [ "$boot_id_1" != "$boot_id_2" ] || die "boot_id did not change across reboot"

    step "Waiting for boot and the boot-time rebuild to finish..."
    wait_for_boot_build

    step "Verifying booted layered deployment, package, overlay, and build script..."
    vm_check booted "$TEST_PKG" "$staged_digest" "$base_before_reboot" <<'EOF'
set -euxo pipefail
pkg="$1"
expected_digest="$2"
base_before_reboot="$3"

bootc status --json | jq -e --arg d "$expected_digest" '
    .status.booted.image.image.image == "localhost/remora:latest@" + $d and
    .status.booted.image.image.transport == "containers-storage" and
    .status.booted.image.imageDigest == $d
' >/dev/null

# The boot-time rebuild stages a new image if the upstream base moved.
base_now=$(cat /etc/remora/base)
if [ "$base_now" = "$base_before_reboot" ]; then
    bootc status --json | jq -e '.status.staged == null' >/dev/null
else
    echo "Upstream base moved since install ($base_before_reboot -> $base_now); skipping staged check"
fi

rpm -q "$pkg"
command -v "$pkg" >/dev/null
test "$(cat /etc/remora-e2e-marker)" = "remora-e2e-overlay-ok"
test "$(cat /usr/share/remora-e2e-buildfile)" = "remora-e2e-buildfile-ok"
status_out=$(remora status)
grep -q 'localhost/remora:latest' <<<"$status_out"
EOF

    step "Verifying no-op rebuild invariant on booted host..."
    vm_check no-op-rebuild "$base_before_reboot" <<'EOF'
set -euxo pipefail
base_before_reboot="$1"
base_before=$(cat /etc/remora/base)
digest_before=$(podman inspect --format '{{.Digest}}' localhost/remora:latest)

remora build

base_after=$(cat /etc/remora/base)
digest_after=$(podman inspect --format '{{.Digest}}' localhost/remora:latest)
if [ "$base_before" = "$base_after" ]; then
    test "$digest_before" = "$digest_after"
    # A base that moved before this block left a deployment staged at boot.
    if [ "$base_after" = "$base_before_reboot" ]; then
        bootc status --json | jq -e '.status.staged == null' >/dev/null
    fi
else
    echo "Upstream base moved mid-run ($base_before -> $base_after); skipping no-op digest equality check"
fi
EOF

    step "Verifying remora enable / disable timer lifecycle..."
    vm_check timer-lifecycle <<'EOF'
set -euo pipefail
remora enable
test "$(systemctl is-enabled remora-build.timer)" = "enabled"
remora disable
test "$(systemctl is-enabled remora-build.timer)" = "disabled"
EOF

    step "Powering off VM..."
    vm_ssh "systemctl poweroff" || true
    wait "$QEMU_PID" 2>/dev/null || true
    QEMU_PID=""
}

main() {
    preflight
    build_binary
    prepare_base_image
    create_disk
    start_vm
    run_vm_tests
    step "All remora VM E2E assertions passed."
}

main "$@"
