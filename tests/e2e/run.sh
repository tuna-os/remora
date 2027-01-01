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

set -Eeuo pipefail

BASE_IMAGE="${BASE_IMAGE:-quay.io/fedora/fedora-bootc:latest}"
TEST_PKG="${TEST_PKG:-htop}"
DISK_SIZE="${DISK_SIZE:-24G}"
FILESYSTEM="${FILESYSTEM:-xfs}"
SSH_PORT="${SSH_PORT:-2222}"
SSH_TIMEOUT_SEC="${SSH_TIMEOUT_SEC:-240}"
KEEP_WORK_DIR="${KEEP_WORK_DIR:-0}"
# In the VM: remora's build context, and where its first-boot state is recorded.
CONTEXT_DIR="${CONTEXT_DIR:-/etc/remora}"
CONTEXT_STATE="${CONTEXT_STATE:-/var/lib/remora-e2e/context-state}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK_DIR="${WORK_DIR:-$(mktemp -d /var/tmp/remora-e2e.XXXXXX)}"
INSTALL_IMAGE="localhost/remora-e2e-base:latest"
SSH_KEY="$WORK_DIR/test_key"

LOOP_DEV=""
MNT_DIR=""
BOOT_MNT=""
QEMU_PID=""
TAIL_PID=""
CURRENT_STEP="startup"
# Lines that look like key material. They are never reported.
KEY_MATERIAL='PRIVATE KEY|ssh-(ed25519|rsa|dss) |ecdsa-sha2-|SHA256:[A-Za-z0-9+/]{43}|^[A-Za-z0-9+/=]{40,}$'
FAILED_CMD=""
# One annotation per run, and the reason from die. Files, so that subshells
# share them.
rm -f "$WORK_DIR/annotated" "$WORK_DIR/reason"

step() {
    CURRENT_STEP="$*"
    printf '[e2e %s] %s\n' "$(date -u +%H:%M:%S)" "$*"
}

die() {
    printf '[e2e ERROR] %s\n' "$*" >&2
    annotate "$*"
    printf '%s' "$*" >"$WORK_DIR/reason" || true
    exit 1
}

# In GitHub Actions, reports a failure on the check run itself, which can be
# read without the job log. Only the first call reports. Goes to stderr because
# verify_staged's stdout is captured.
annotate() {
    [ "${GITHUB_ACTIONS:-}" = true ] || return 0
    [ ! -e "$WORK_DIR/annotated" ] || return 0
    : >"$WORK_DIR/annotated" || true
    local LC_ALL=C msg
    # Drop anything that looks like key material.
    msg=$(grep -vE "$KEY_MATERIAL" <<<"$1") || true
    msg=${msg//'%'/%25}
    msg=${msg//$'\r'/%0D}
    msg=${msg//$'\n'/%0A}
    msg=${msg:0:3500}
    # Do not end in half an escape.
    msg=${msg%'%'}
    msg=${msg%'%'?}
    printf '::error title=e2e::%s\n' "$msg" >&2
}

cleanup() {
    local status=$? reason=""
    # A command that failed under set -e did not go through die.
    if [ "$status" -ne 0 ]; then
        annotate "exit status $status in step: $CURRENT_STEP
$FAILED_CMD"
        # Read before the work directory goes.
        reason=$(cat "$WORK_DIR/reason" 2>/dev/null) ||
            reason="exit status $status in step: $CURRENT_STEP $FAILED_CMD"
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
        printf '[e2e FAILED] %s\n' "${reason//$'\n'/ }" >&2
    fi
}
trap cleanup EXIT
trap 'FAILED_CMD="line $LINENO: $BASH_COMMAND"' ERR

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
    # boot.automount: the installed disk has no separate /boot partition, so
    # systemd-gpt-auto-generator automounts the ESP over /boot, and ostree before
    # 2026.7 can then fail to finalize the staged deployment at reboot
    # (https://github.com/bootc-dev/bootc/issues/2402). Remove the mask once
    # the base image ships ostree 2026.7.
    cat > "$cf" <<EOF
FROM $BASE_IMAGE
COPY remora /tmp/remora
# The documented install path. It is part of the image, so the init step also
# puts the binary in the overlay of the layered image.
RUN mkdir -p "\$(readlink -m /usr/local/bin)" && \\
    install -m 0755 /tmp/remora /usr/local/bin/remora && rm /tmp/remora
RUN systemctl enable sshd && \\
    mkdir -p /etc/ssh/sshd_config.d && \\
    printf 'PermitRootLogin prohibit-password\n' > /etc/ssh/sshd_config.d/90-e2e.conf && \\
    systemctl mask bootc-fetch-apply-updates.timer boot.automount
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
            annotate "QEMU exited unexpectedly while waiting for $label
$(qemu_log_tail)"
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
    # A VM that did not reboot still answers, so report its state too.
    local build_error=""
    if vm_ssh true 2>/dev/null; then
        vm_diagnostics >&2 || echo "could not collect VM diagnostics" >&2
        vm_summary >&2 || true
        build_error=$(build_error_block)
        annotate "timed out waiting for $label after ${SSH_TIMEOUT_SEC}s
${build_error:+$build_error
}$(vm_annotation_state)"
        [ -z "$build_error" ] || printf '%s\n' "$build_error" >&2
    else
        annotate "timed out waiting for $label after ${SSH_TIMEOUT_SEC}s; SSH does not answer
$(qemu_log_tail)"
    fi
    die "timed out waiting for $label after ${SSH_TIMEOUT_SEC}s"
}

# Prints the VM's state after a failed check. Only the log tail is reported back,
# so every part is capped. No set -e: each command may fail on its own.
vm_diagnostics() {
    vm_ssh bash -s -- "$@" <<'EOF'
export SYSTEMD_COLORS=0
{
    echo '--- rpm -q ostree bootc'
    rpm -q ostree bootc | head -n 2
    echo '--- remora list'
    remora list | head -n 5
    echo '--- remora status'
    remora status | head -n 10
    echo '--- bootc status: staged and booted'
    bootc status --json | jq -c '.status | {staged}, {booted}, {rollback}'
    echo '--- localhost/remora:latest digest'
    podman inspect --format '{{.Digest}}' localhost/remora:latest | head -n 2
    echo '--- findmnt /boot'
    findmnt -R /boot | head -n 4
    echo '--- systemctl status boot.mount boot.automount ostree-finalize-staged.service'
    systemctl status --no-pager -n 5 boot.mount boot.automount ostree-finalize-staged.service | head -n 30
    echo '--- journalctl: remora-build.service'
    journalctl --no-pager -n 40 -u remora-build.service | tail -n 41
    if [ "${1:-}" = previous-boot ]; then
        echo '--- journalctl: ostree-finalize-staged.service, previous boot'
        journalctl --no-pager -n 20 -b -1 -u ostree-finalize-staged.service | tail -n 21
    fi
} </dev/null 2>&1
EOF
}

# The last lines of a failed check's report: the staged and booted image, and
# what remora last decided. Kept short so that the reported tail holds it.
vm_summary() {
    vm_ssh bash -s <<'EOF'
for d in staged booted; do
    echo "$d: $(bootc status --json </dev/null 2>&1 | jq -c --arg d "$d" '.status[$d] | if . == null then . else
        {image: .image.image.image, transport: .image.image.transport, imageDigest: .image.imageDigest} end' 2>&1 | head -n 1)"
done
decisions=$(journalctl --no-pager -u remora-build.service </dev/null 2>&1 |
    grep -E 'switching to|nothing to do|held by rollback|[Ee]rror' | tail -n 6 | cut -c 1-300)
echo "${decisions:-no switching, no-op, hold or error line in remora-build.service}"
EOF
}

# The VM's state for an annotation. Each part is capped so that all of them fit.
vm_annotation_state() {
    local summary
    summary=$(vm_summary 2>/dev/null) || true
    head -n 2 <<<"$summary" | cut -c 1-250
    tail -n +3 <<<"$summary" | tail -n 3 | cut -c 1-150
    vm_ssh bash -s <<'EOF' 2>/dev/null || echo "could not collect VM state"
rpm -q ostree bootc </dev/null 2>&1 | head -n 2 | cut -c 1-80
for boot in -1 0; do
    echo "--- ostree-finalize-staged.service, boot $boot"
    journalctl --no-pager -o cat -b "$boot" -u ostree-finalize-staged.service </dev/null 2>&1 |
        tail -n 3 | cut -c 1-150
done
EOF
}

# Why the image build failed in this boot: the output before podman's first
# error, then the end of that error, which spans lines because the RUN heredoc
# is part of it. Prints nothing without such an error. Keeps the end within
# 2900 bytes as annotate escapes them, so that the cause is not cut off.
vm_build_error() {
    vm_ssh journalctl --no-pager -a -o cat -b 0 -u remora-build.service </dev/null 2>/dev/null |
        grep -avE "$KEY_MATERIAL" |
        LC_ALL=C awk '
            { sub(/\r$/, ""); gsub(/\r/, " "); gsub(/\033\[[0-9;?]*[a-zA-Z]/, "") }
            found && /^(remora-build\.service: |Failed to start )/ { done = 1 }
            done { next }
            !found && /Error: building at STEP/ { found = 1; err = $0; next }
            found {
                err = err " " $0
                if (length(err) > 200) { cut = 1; err = substr(err, length(err) - 199) }
                next
            }
            NF { before[++n % 15] = substr($0, 1, 200) }
            END {
                if (!found) exit
                for (i = (n > 15 ? n - 14 : 1); i <= n; i++) out[++m] = before[i % 15]
                if (cut || length(err) > 200) err = "Error: building at STEP [...] " substr(err, length(err) - 199)
                out[++m] = err
                for (first = m + 1; first > 1; first--) {
                    line = out[first - 1]
                    size += length(line) + 2 * gsub(/%/, "%", line) + 3
                    if (size > 2900) break
                }
                for (i = first; i <= m; i++) print out[i]
            }' || true
}

# vm_build_error under its heading, or nothing.
build_error_block() {
    local found
    found=$(vm_build_error) || true
    [ -z "$found" ] || printf -- '--- remora-build.service error\n%s' "$found"
}

# The end of the serial console, without terminal escape codes.
qemu_log_tail() {
    sed 's/\x1b\[[0-9;?]*[a-zA-Z]//g; s/\x1b[()][A-Z0-9]//g; s/\x1b.\?//g; s/\r//g' "$WORK_DIR/qemu.log" 2>/dev/null |
        grep -v '^[[:space:]]*$' | tail -n 15 | cut -c 1-180 || true
}

# Prints the state of the build context and of the built image, one tab
# separated line per item, or writes it to the file given as $1.
context_state() {
    vm_ssh bash -s -- "$CONTEXT_DIR" "$@" <<'EOF'
export LC_ALL=C
if [ -n "${2:-}" ]; then
    mkdir -p "$(dirname "$2")" && exec >"$2" || exit 1
fi
find "$1" -print0 | sort -z | while IFS= read -r -d '' path; do
    xattrs=unavailable
    if command -v getfattr >/dev/null; then
        xattrs=$(getfattr -h -d -m - -e hex --absolute-names "$path" 2>/dev/null |
            grep -v -e '^#' -e '^security\.selinux=' -e '^$' | tr '\n' ' ')
    fi
    sum=-
    if [ -f "$path" ] && [ ! -L "$path" ]; then
        sum=$(sha256sum <"$path" | cut -c 1-64)
    fi
    stat --printf 'entry\t%n\ttype=%F\tmode=%a\towner=%u:%g\tsize=%s\tmtime=%.9Y\tlabel=%C' "$path" 2>/dev/null
    printf '\txattrs=%s\tsha256=%s\n' "${xattrs:-none}" "$sum"
done
printf 'podman\t%s\n' "$(podman --version 2>&1 | head -n 1)"
# Every value of the image's manifest and config. The digest is the manifest's.
flatten() {
    jq -r --arg from "$1" 'paths(type != "object" and type != "array") as $p |
        ($p | map(if type == "number" then "[\(.)]" else ".\(.)" end) | join("")) as $key |
        "image\t\($from)\($key)\t\(getpath($p) | tostring | gsub("[\t\r\n]+"; " "))"'
}
skopeo inspect --raw containers-storage:localhost/remora:latest | flatten manifest
podman image inspect localhost/remora:latest | jq '.[0] | del(.GraphDriver)' | flatten inspect
podman image inspect localhost/remora:latest | jq -r '.[0] |
    ([.History[]? | select(.empty_layer != true) | .created_by // ""]) as $by |
    .RootFS.Layers | to_entries[] |
    "layer\t\(.key + 1)\t\(.value | ltrimstr("sha256:") | .[0:12])\t\($by[.key] // "" |
        gsub("\\s+"; " ") | gsub("--mount=[^ ]+ "; "") | .[0:60])"'
EOF
}

# Kept in the VM from the first boot, for a failed no-op check to compare with.
record_context_state() {
    context_state "$CONTEXT_STATE" || step "Could not record the build context's state."
}

# What differs in the build context between the states in files $1 and $2.
# Changes beyond the mtime come first.
context_differences() {
    LC_ALL=C awk -F '\t' -v dir="$CONTEXT_DIR/" '
        function name(p) { return p "/" == dir ? "." : index(p, dir) == 1 ? substr(p, length(dir) + 1) : p }
        function brief(f) { return f ~ /^sha256=/ ? substr(f, 1, 19) : f }
        FILENAME == ARGV[1] {
            if ($1 == "entry") { old[$2] = $0; order[++olds] = $2 }
            if ($1 == "podman") version = $2
            next
        }
        $1 == "podman" && $2 != version { first[++a] = "~ " version " -> " $2 }
        $1 != "entry" { next }
        { news++ }
        !($2 in old) { first[++a] = "+ " name($2) " " $3 " " $4 " " $6; next }
        {
            seen[$2] = 1
            if (old[$2] == $0) next
            split(old[$2], was, "\t")
            line = "~ " name($2); content = 0
            for (i = 3; i <= NF; i++) if ($i != was[i]) {
                line = line " " brief(was[i]) " -> " brief($i)
                if ($i !~ /^mtime=/) content = 1
            }
            if (content) first[++a] = line; else last[++b] = line
        }
        END {
            if (!olds || !news) { print "context: could not compare, a state is missing"; exit }
            for (i = 1; i <= olds; i++) if (!(order[i] in seen)) first[++a] = "- " name(order[i])
            if (!a && !b) print "context unchanged"
            for (i = 1; i <= a; i++) print first[i]
            for (i = 1; i <= b; i++) print last[i]
        }' "$1" "$2"
}

# The image layers that differ between the states in files $1 and $2.
layer_differences() {
    LC_ALL=C awk -F '\t' '
        $1 != "layer" { next }
        FILENAME == ARGV[1] { old[$2] = $3; olds++; next }
        { news++; seen[$2] = 1 }
        old[$2] != $3 { out[++n] = "layer " $2 ": " ($2 in old ? old[$2] : "none") " -> " $3 " " $4 }
        END {
            if (!olds || !news) { print "layers: could not compare, a state is missing"; exit }
            for (i = 1; i <= olds; i++) if (!(i in seen)) out[++n] = "layer " i ": " old[i] " -> none"
            if (!n) print "layers unchanged"
            for (i = 1; i <= n; i++) print out[i]
        }' "$1" "$2"
}

# The values of the image's manifest and config that differ between the states
# in files $1 and $2, each shown from just before the first difference.
image_differences() {
    LC_ALL=C awk -F '\t' '
        $1 != "image" { next }
        FILENAME == ARGV[1] { old[$2] = $3; order[++olds] = $2; next }
        { news++; seen[$2] = 1 }
        !($2 in old) { out[++n] = "+ " $2 ": " substr($3, 1, 60); next }
        old[$2] != $3 {
            was = old[$2]
            for (i = 1; substr(was, i, 1) == substr($3, i, 1); i++) {}
            from = i > 60 ? i - 20 : 1
            out[++n] = $2 ": " substr(was, from, 72) " -> " substr($3, from, 72)
        }
        END {
            if (!olds || !news) { print "image: could not compare, a state is missing"; exit }
            for (i = 1; i <= olds; i++) if (!(order[i] in seen)) out[++n] = "- " order[i] ": " substr(old[order[i]], 1, 60)
            if (!n) print "image manifest and config unchanged"
            for (i = 1; i <= n; i++) print out[i]
        }' "$1" "$2"
}

# Each build step of this boot, and whether podman took it from its cache.
build_cache_steps() {
    vm_ssh journalctl --no-pager -a -o cat -b 0 -u remora-build.service </dev/null 2>/dev/null |
        grep -avE "$KEY_MATERIAL" |
        LC_ALL=C awk '
            function flush() { if (step != "") print step ": " (cached == "" ? "no cache" : "Using cache" cached); step = "" }
            { sub(/\r$/, "") }
            /^(\[[0-9]+\/[0-9]+\] )?STEP [0-9]+(\/[0-9]+)?: / {
                flush()
                if (steps++ && $0 ~ /^(\[1\/[0-9]+\] )?STEP 1[\/:]/) print "--- next build"
                sub(/STEP /, ""); gsub(/--mount=[^ ]+ +/, "")
                step = substr($0, 1, 48); cached = ""
                next
            }
            /^--> Using cache/ { cached = " " substr($4, 1, 12) }
            END { flush(); if (!steps) print "no STEP lines in remora-build.service" }'
}

# Prints the lines on stdin that fit in $1 bytes as annotate escapes them.
capped() {
    LC_ALL=C awk -v max="$1" '
        { line = $0; size += length($0) + 2 * gsub(/%/, "%", line) + 3 }
        size > max { more++; next }
        { print }
        END { if (more) print "(" more " more lines)" }'
}

# What an unchanged rebuild changed, after a failed no-op check. $1 and $2 are
# the manifest digests. The caps leave room for every part in the annotation.
noop_block() {
    local was="$WORK_DIR/context.recorded" now="$WORK_DIR/context.now"
    vm_ssh cat "$CONTEXT_STATE" </dev/null >"$was" 2>/dev/null
    context_state </dev/null >"$now" 2>/dev/null
    printf -- '--- no-op rebuild diagnostics\ndigest before: %s\ndigest after:  %s\n' "$1" "$2"
    image_differences "$was" "$now" | capped 900
    context_differences "$was" "$now" | capped 600
    build_cache_steps | capped 1100
    layer_differences "$was" "$now" | capped 300
}

# Reports a failed check: the failed command, the VM's state, then the command
# again and a short summary.
check_failed() {
    local label="$1"
    shift
    tail -n 20 "$WORK_DIR/check.err" >&2
    vm_diagnostics "$@" >&2 || echo "could not collect VM diagnostics" >&2
    echo "--- $label: failed command" >&2
    tail -n 8 "$WORK_DIR/check.err" >&2
    vm_summary >&2 || true
    local build_error noop="" digests
    build_error=$(build_error_block)
    # A check prints this when a successful rebuild led to the failure.
    if grep -q '^no-op digests: ' "$WORK_DIR/check.err"; then
        digests=$(sed -n 's/^no-op digests: //p' "$WORK_DIR/check.err")
        noop=$(noop_block "${digests% *}" "${digests#* }" | grep -avE "$KEY_MATERIAL") || true
    fi
    # The failed command, the no-op diagnostics and the build error come first,
    # so that truncation cannot drop them.
    annotate "$label failed
$(sed -n '/^check failed: line /,$p' "$WORK_DIR/check.err" | head -c 300)
${noop:+$noop
}${build_error:+$build_error
}--- check.err
$(tail -n 4 "$WORK_DIR/check.err" | cut -c 1-150)
--- VM state
$(vm_annotation_state)"
    [ -z "$build_error" ] || printf '%s\n' "$build_error" >&2
    [ -z "$noop" ] || printf '%s\n' "$noop" >&2
    local detail
    detail=$(grep '^check failed: line ' "$WORK_DIR/check.err" | tail -n 1) || true
    detail=${detail:-$(tail -n 1 "$WORK_DIR/check.err")}
    detail=${detail#check failed: }
    # Not "failed: line", which would read as a second "check failed: line".
    die "$label failed${detail:+ (${detail:0:200})}"
}

# Runs the script on stdin in the VM. The arguments after the label and the
# diagnostics mode ("previous-boot" or "") are the script's. Its stderr is held
# back until it ends; a failure reports the failed command and the VM's state.
# Command substitutions inherit the trap, where a non-zero status can be
# expected, so only the script's own shell reports. A real failure in one still
# fails the command around it.
vm_check() {
    local label="$1" mode="$2"
    shift 2
    {
        cat <<'EOF'
set -Eeuo pipefail
trap '[ "$BASH_SUBSHELL" -ne 0 ] || echo "check failed: line $((LINENO - 2)): $BASH_COMMAND" >&2' ERR
EOF
        cat
    } | vm_ssh bash -s -- "$@" 2>"$WORK_DIR/check.err" || check_failed "$label" "$mode"
    cat "$WORK_DIR/check.err" >&2
}

# SSH is back before boot has finished, and remora-build.service runs at boot.
wait_for_boot_build() {
    vm_check "boot wait" previous-boot <<'EOF'
# A degraded system also exits non-zero; only 124 means boot did not finish.
status=0
timeout 900 systemctl is-system-running --wait || status=$?
if [ "$status" -eq 124 ]; then
    echo "boot did not finish within 900s" >&2
    exit 1
fi
state=$(systemctl is-active remora-build.service || true)
case "$state" in
    failed | activating)
        echo "remora-build.service is $state after boot" >&2
        exit 1
        ;;
esac
EOF
}

# Prints the staged image digest on stdout; diagnostics go to stderr.
verify_staged() {
    vm_check "staged deployment verification" "" "$1" <<'EOF'
pkg="$1"
# Capture first: under pipefail, grep -q exiting early can kill remora with SIGPIPE.
list_out=$(remora list)
grep -qx "$pkg" <<<"$list_out"
status_out=$(remora status)
grep -q 'localhost/remora:latest' <<<"$status_out"
bootc status --json | jq -e '
    .status.staged != null and
    (.status.staged.image as $i | $i.image.image |
        . == "localhost/remora:latest" or . == "localhost/remora:latest@" + $i.imageDigest) and
    .status.staged.image.image.transport == "containers-storage"
' >/dev/null
local_digest=$(podman inspect --format '{{.Digest}}' localhost/remora:latest)
staged_digest=$(bootc status --json | jq -r '.status.staged.image.imageDigest')
test -n "$local_digest"
test "$local_digest" = "$staged_digest"
printf '%s' "$staged_digest"
EOF
}

verify_booted() {
    vm_check "booted deployment verification" previous-boot "$1" "$2" "${3:-}" <<'EOF'
pkg="$1"
expected_digest="$2"
base_before_reboot="$3"

bootc status --json | jq -e --arg d "$expected_digest" '
    (.status.booted.image as $i | $i.image.image |
        . == "localhost/remora:latest" or . == "localhost/remora:latest@" + $i.imageDigest) and
    .status.booted.image.image.transport == "containers-storage" and
    .status.booted.image.imageDigest == $d
' >/dev/null

# The boot-time rebuild stages a new image if the upstream base moved.
if [ -z "$base_before_reboot" ] || [ "$(cat /etc/remora/base)" = "$base_before_reboot" ]; then
    staged=$(bootc status --json | jq -r '.status.staged.image.imageDigest // empty')
    # Has the report compare the two images and list the build's cache misses.
    [ -z "$staged" ] || echo "no-op digests: $expected_digest $staged" >&2
    bootc status --json | jq -e '.status.staged == null' >/dev/null
else
    echo "Upstream base moved since install; skipping the staged check" >&2
fi

rpm -q "$pkg"
command -v "$pkg" >/dev/null
test "$(cat /etc/remora-e2e-marker)" = "remora-e2e-overlay-ok"
test "$(cat /usr/share/remora-e2e-buildfile)" = "remora-e2e-buildfile-ok"
status_out=$(remora status)
grep -q 'localhost/remora:latest' <<<"$status_out"
EOF
}

verify_noop() {
    vm_check "no-op rebuild check" previous-boot "$CONTEXT_DIR" "${1:-}" <<'EOF'
context="$1"
base_before_reboot="$2"
base_before=$(cat "$context/base")
digest_before=$(podman inspect --format '{{.Digest}}' localhost/remora:latest)
id_before=$(podman image inspect --format '{{.Id}}' localhost/remora:latest)
booted_digest=$(bootc status --json | jq -r '.status.booted.image.imageDigest')

remora build

base_after=$(cat "$context/base")
digest_after=$(podman inspect --format '{{.Digest}}' localhost/remora:latest)
id_after=$(podman image inspect --format '{{.Id}}' localhost/remora:latest)
echo "no-op digests: $digest_before $digest_after" >&2
if [ "$base_before" = "$base_after" ]; then
    # The same image, not the same manifest digest: podman can rewrite only the
    # manifest, and then records the booted digest next to the new one.
    test "$id_before" = "$id_after"
    # A base that moved before this check left another image booted, and the
    # boot-time rebuild's deployment staged.
    if [ -z "$base_before_reboot" ] || [ "$base_after" = "$base_before_reboot" ]; then
        podman image inspect localhost/remora:latest | jq -e --arg booted "$booted_digest" '.[0] | [.Digest, (.RepoDigests[]? | split("@")[1])] | index($booted) != null' >/dev/null
        bootc status --json | jq -e '.status.staged == null' >/dev/null
    fi
else
    echo "Upstream base moved mid-run ($base_before -> $base_after); skipping the no-op check"
fi
EOF
}

run_vm_tests() {
    local boot_id_1 boot_id_2

    wait_for_ssh "initial VM boot"
    boot_id_1=$(cat "$WORK_DIR/last_boot_id")

    step "Checking remora binary baked into the image..."
    vm_check "remora binary check" "" <<<"remora --help >/dev/null"

    step "Pre-pulling base image inside VM (with retries)..."
    vm_check "base image pre-pull" "" "$BASE_IMAGE" <<'EOF'
base="$1"
for i in 1 2 3; do
    podman pull "$base" && exit 0
    [ "$i" -lt 3 ] || false
    sleep $((i * 10))
done
EOF

    step "Initializing /etc/remora and staging overlay + build script..."
    vm_check "remora setup" "" "$BASE_IMAGE" <<'EOF'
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
    vm_check "remora install $TEST_PKG" "" <<<"remora install $TEST_PKG"

    step "Verifying staged deployment before reboot..."
    local staged_digest
    staged_digest=$(verify_staged "$TEST_PKG")
    step "Staged deployment digest: $staged_digest"
    record_context_state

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
    verify_booted "$TEST_PKG" "$staged_digest" "$base_before_reboot"

    step "Verifying no-op rebuild invariant on booted host..."
    verify_noop "$base_before_reboot"

    step "Verifying the bootc wrapper on the booted layered host..."
    vm_check "bootc wrapper" previous-boot <<'EOF'
remora shims --bootc
# /usr/local is writable on some bases. Where it is part of the image, as on
# fedora-bootc, the wrapper lands in the overlay for the next build.
wrapper=/usr/local/bin/bootc
[ -e "$wrapper" ] || wrapper=/etc/remora/system_files/usr/local/bin/bootc
test -x "$wrapper"
remora layered
"$wrapper" customize list
"$wrapper" status --json >/dev/null
# Informational: whether sudo's search path includes the wrapper's directory.
echo "sudo PATH: $(sudo sh -c 'echo "$PATH"')"
remora shims --remove
test ! -e "$wrapper"
EOF

    step "Verifying remora enable / disable timer lifecycle..."
    vm_check "timer lifecycle check" previous-boot <<'EOF'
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
