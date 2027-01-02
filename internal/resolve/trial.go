package resolve

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/tuna-os/remora/internal/pkgmgr"
)

// TrialLockFile is the lockfile a trial install writes: one exact NEVRA a
// line, which any dnf can install.
const TrialLockFile = "remora.lock.txt"

// DNFTrial resolves on a dnf base that has no manifest plugin, as stock
// fedora-bootc does not, by installing the packages in a throwaway container
// and listing what the install added or upgraded. It downloads the packages on
// every run, so it is only used when the manifest asks for a lockfile with
// `lockfile: true`.
type DNFTrial struct{}

// trialScript runs in the base image with the package specs as arguments.
const trialScript = "set -eu\n" + pkgmgr.RPMDBCopyUp + `
list() { rpm -qa --qf '%{NAME}-%{EPOCHNUM}:%{VERSION}-%{RELEASE}.%{ARCH}\n' | sort; }
list > /tmp/before
dnf -y --refresh install "$@" >&2
list | comm -13 /tmp/before - | sed '/^gpg-pubkey-/d' > /out/` + TrialLockFile + "\n"

// Name identifies the resolver in user-facing messages.
func (DNFTrial) Name() string { return "dnf trial install" }

// Available reports whether base has dnf and podman can run it.
func (DNFTrial) Available(base string) bool {
	if _, err := exec.LookPath("podman"); err != nil {
		return false
	}
	return exec.Command("podman", "run", "--rm", "--entrypoint", "", base,
		"sh", "-c", "command -v dnf >/dev/null 2>&1 && command -v rpm >/dev/null 2>&1").Run() == nil
}

// Resolve writes TrialLockFile into dir.
func (DNFTrial) Resolve(base, dir string, pkgs []string) error {
	return resolveTrial(base, dir, CacheDir, pkgs)
}

func resolveTrial(base, dir, cacheDir string, pkgs []string) error {
	if len(pkgs) == 0 {
		return fmt.Errorf("no packages to resolve")
	}
	cache := filepath.Join(cacheDir, "libdnf5")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", cache, err)
	}
	// As with dnf5 manifest, only a scratch directory is mounted: :Z would
	// relabel the state dir.
	out, err := os.MkdirTemp("", "remora-resolve-")
	if err != nil {
		return fmt.Errorf("creating resolver scratch dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(out) }()

	args := []string{
		"run", "--rm", "--entrypoint", "",
		"--volume", out + ":/out:Z",
		"--volume", cache + ":/var/cache/libdnf5:Z",
		base, "sh", "-c", trialScript, "sh",
	}
	cmd := exec.Command("podman", append(args, pkgs...)...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("trial install: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(out, TrialLockFile))
	if err != nil {
		return fmt.Errorf("trial install reported success but wrote no %s: %w", TrialLockFile, err)
	}
	return writeAtomic(filepath.Join(dir, TrialLockFile), data)
}
