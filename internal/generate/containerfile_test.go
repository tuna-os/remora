package generate

import (
	"strings"
	"testing"

	"github.com/tuna-os/remora/internal/manifest"
)

func TestContainerfilePerPM(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop", "vim"}}
	cases := map[string][]string{
		"dnf":     {"dnf -y install", "/var/cache/libdnf5"},
		"zypper":  {"zypper --non-interactive install", "/var/cache/zypp"},
		"pacman":  {"pacman -Syu --noconfirm --needed", "--cachedir=/var/cache/pacman/pkg", "/var/cache/pacman/pkg"},
		"apt":     {"apt-get install -y", "/var/cache/apt"},
		"portage": {"emerge --verbose", "/var/cache/distfiles"},
		"apk":     {"apk add --no-interactive"},
	}
	for pm, wants := range cases {
		out, err := Containerfile(m, "ghcr.io/tuna-os/yellowfin:gnome", pm, "")
		if err != nil {
			t.Fatalf("%s: %v", pm, err)
		}
		for _, w := range append(wants,
			"FROM ghcr.io/tuna-os/yellowfin:gnome",
			"htop",
			"vim",
			"bootc container lint",
			"cp -avf /ctx/system_files/. /",
			"/ctx/build_files/*.sh",
		) {
			if !strings.Contains(out, w) {
				t.Errorf("%s: generated Containerfile missing %q", pm, w)
			}
		}
	}
}

// Arch does not support `pacman -Sy pkg`, and the kernel has to stay at the
// base's version because nothing rebuilds the initramfs.
func TestContainerfilePacmanFullUpgradeHoldsKernel(t *testing.T) {
	cf, err := Containerfile(&manifest.Manifest{Packages: []string{"htop"}}, "base@sha256:abc", "pacman", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cf, "pacman -Sy ") {
		t.Error("partial upgrade: pacman -Sy without -u")
	}
	for _, w := range []string{
		`${held:+--ignore="$held"}`,
		`^/usr/lib/modules/.`,
		"these packages would change the kernel",
		"/usr/lib/sysimage/log/pacman.log",
	} {
		if !strings.Contains(cf, w) {
			t.Errorf("generated Containerfile missing %q:\n%s", w, cf)
		}
	}
}

func TestContainerfileRemoveAndLockBase(t *testing.T) {
	const base = "quay.io/fedora/fedora-bootc:latest@sha256:abc"
	for name, tc := range map[string]struct {
		pm   string
		m    manifest.Manifest
		want []string
	}{
		"dnf remove":    {"dnf", manifest.Manifest{Remove: []string{"toolbox"}}, []string{"dnf -y remove $unwanted", "for p in toolbox;"}},
		"apt remove":    {"apt", manifest.Manifest{Remove: []string{"less"}}, []string{"apt-get remove -y $unwanted"}},
		"pacman remove": {"pacman", manifest.Manifest{Remove: []string{"fastfetch"}}, []string{"pacman -R --noconfirm $unwanted"}},
		"dnf locked": {"dnf", manifest.Manifest{LockBase: true, Packages: []string{"htop"}}, []string{
			`--setopt="*.excludepkgs=$excludes"`, `! { [ ! -f "$p" ] && rpm -q`, "comm -23 /tmp/base-pkgs -", "rm -rf /var/lib/dnf/history*",
		}},
		"apt locked": {"apt", manifest.Manifest{LockBase: true, Packages: []string{"htop"}}, []string{
			"apt-mark hold $locks", "--no-upgrade --no-remove", "apt-mark unhold $locks", "comm -23 /tmp/base-pkgs -",
		}},
	} {
		cf, err := Containerfile(&tc.m, base, tc.pm, "remora.lock.yaml")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, w := range tc.want {
			if !strings.Contains(cf, w) {
				t.Errorf("%s: missing %q:\n%s", name, w, cf)
			}
		}
		if strings.Contains(cf, "remora.lock.yaml") {
			t.Errorf("%s: used a lockfile resolved against the untouched base", name)
		}
	}
	for _, pmName := range []string{"zypper", "portage", "apk"} {
		if _, err := Containerfile(&manifest.Manifest{Remove: []string{"x"}}, base, pmName, ""); err == nil {
			t.Errorf("%s: remove: should be refused", pmName)
		}
	}
	for _, pmName := range []string{"zypper", "pacman", "portage", "apk"} {
		if _, err := Containerfile(&manifest.Manifest{LockBase: true}, base, pmName, ""); err == nil {
			t.Errorf("%s: lock_base: should be refused", pmName)
		}
	}
}

func TestContainerfileBaseLabels(t *testing.T) {
	for base, want := range map[string]string{
		"quay.io/fedora/fedora-bootc:latest@sha256:abc": "quay.io/fedora/fedora-bootc:latest",
		"localhost:5000/os@sha256:abc":                  "localhost:5000/os@sha256:abc",
		"ghcr.io/tuna-os/yellowfin:gnome":               "ghcr.io/tuna-os/yellowfin:gnome",
	} {
		cf, err := Containerfile(&manifest.Manifest{}, base, "dnf", "")
		if err != nil {
			t.Fatal(err)
		}
		if w := `io.github.bootc-dev.local.remote-base-ref="` + want + `"`; !strings.Contains(cf, w) {
			t.Errorf("%s: missing %s", base, w)
		}
	}
}

func TestContainerfileTrialLockfileInstall(t *testing.T) {
	cf, err := Containerfile(&manifest.Manifest{Packages: []string{"htop"}}, "base@sha256:abc", "dnf", "remora.lock.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"COPY remora.lock.txt /run/remora/remora.lock.txt",
		`lock_pkgs="$(cat /run/remora/remora.lock.txt)"`,
		"dnf -y --refresh install $lock_pkgs",
	} {
		if !strings.Contains(cf, w) {
			t.Errorf("missing %q:\n%s", w, cf)
		}
	}
	if strings.Contains(cf, "dnf5 manifest") {
		t.Error("a trial lockfile does not need the manifest plugin")
	}
}

func TestContainerfileUnsupportedPM(t *testing.T) {
	if _, err := Containerfile(&manifest.Manifest{}, "x", "nix", ""); err == nil {
		t.Fatal("expected error for unsupported package manager")
	}
}

func TestContainerfileExtraRunOrdering(t *testing.T) {
	m := &manifest.Manifest{
		Packages: []string{"tailscale"},
		ExtraRun: []string{"dnf config-manager addrepo --from-repofile=https://pkgs.tailscale.com/stable/fedora/tailscale.repo"},
	}
	out, err := Containerfile(m, "quay.io/fedora/fedora-bootc:latest", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	repoIdx := strings.Index(out, "addrepo")
	pkgIdx := strings.Index(out, "dnf -y install")
	if repoIdx < 0 || pkgIdx < 0 || repoIdx > pkgIdx {
		t.Fatal("extra_run must render before package installation")
	}
}

func TestContainerfileNoPackages(t *testing.T) {
	out, err := Containerfile(&manifest.Manifest{}, "base:latest", "apt", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "apt-get install") {
		t.Fatal("no install command expected when the manifest has no packages")
	}
	if !strings.Contains(out, "bootc container lint") {
		t.Fatal("lint step must always be present")
	}
}

// The package transaction must sit in its own RUN layer, separate from the
// overlay and the build scripts, so that editing a build script does not
// invalidate the cached package install.
func TestContainerfileLayerSplit(t *testing.T) {
	m := &manifest.Manifest{
		Packages: []string{"htop"},
		ExtraRun: []string{"echo repo-setup"},
	}
	cf, err := Containerfile(m, "base@sha256:abc", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(cf, "<<'REMORA_EOF'"); got != 3 {
		t.Fatalf("want 3 heredoc RUN layers (overlay, packages, scripts), got %d:\n%s", got, cf)
	}
	overlay := strings.Index(cf, "cp -avf /ctx/system_files/. /")
	pkgs := strings.Index(cf, "dnf -y install")
	scripts := strings.Index(cf, "for script in /ctx/build_files/*.sh")
	if overlay >= pkgs || pkgs >= scripts {
		t.Fatalf("layer order must be overlay < packages < scripts, got %d/%d/%d", overlay, pkgs, scripts)
	}
	// extra_run sets up repositories, so it must precede the install.
	if er := strings.Index(cf, "echo repo-setup"); er > pkgs {
		t.Error("extra_run must run before the package transaction")
	}
}

// dnf's rpmdb lives in a lower overlayfs layer in the base image; rpm's
// sqlite backend can't complete an atomic write there ("database disk image
// is malformed"). The package layer must copy the rpmdb up before dnf runs,
// and only for dnf — other package managers don't have this problem.
// https://github.com/tuna-os/remora/issues/44
func TestContainerfileDNFCopiesUpRPMDB(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"fish"}}
	cf, err := Containerfile(m, "ghcr.io/tuna-os/bonito:cosmic", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`rpmdb_dir="$(readlink -f "$(rpm --eval '%_dbpath')")"`,
		`cp -a "$rpmdb_dir" "$rpmdb_dir.copyup"`,
		`rm -rf "$rpmdb_dir"`,
		`mv "$rpmdb_dir.copyup" "$rpmdb_dir"`,
		"rpm --rebuilddb",
	} {
		if !strings.Contains(cf, want) {
			t.Errorf("missing rpmdb copy-up step %q", want)
		}
	}
	copyUp := strings.Index(cf, "rpm --rebuilddb")
	install := strings.Index(cf, "dnf -y install")
	if copyUp < 0 || install < 0 || copyUp > install {
		t.Fatal("rpmdb copy-up must run before dnf install")
	}

	other, err := Containerfile(m, "base:latest", "apt", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(other, "rpm --rebuilddb") {
		t.Error("rpmdb copy-up is dnf-specific and must not appear for other package managers")
	}
}

// dnf5 leaves /run/dnf, /var/log/dnf5.log, and /var/log/dnf/ in the image.
// bootc container lint rejects content baked into /run (tmpfs at boot), and
// the scrub step must remove all of it so identical inputs stay a no-op
// rebuild. https://github.com/tuna-os/remora/issues/44
func TestContainerfileDNFScrubsDNF5Leftovers(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"fish"}}
	cf, err := Containerfile(m, "ghcr.io/tuna-os/bonito:cosmic", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/run/dnf", "/var/log/dnf5.log", "/var/log/dnf/"} {
		if !strings.Contains(cf, want) {
			t.Errorf("scrub step missing %q", want)
		}
	}
}

// Identical inputs must render an identical Containerfile — the first half
// of "identical inputs produce an identical image digest".
func TestContainerfileDeterministic(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop", "vim"}}
	for _, pm := range SupportedPMs() {
		a, err := Containerfile(m, "base@sha256:abc", pm, "")
		if err != nil {
			t.Fatal(err)
		}
		b, err := Containerfile(m, "base@sha256:abc", pm, "")
		if err != nil {
			t.Fatal(err)
		}
		if a != b {
			t.Errorf("%s: Containerfile not deterministic", pm)
		}
	}
}

// Logs vary between otherwise-identical builds, so every package manager
// must scrub them; the rpmdb (the installed-package record) must survive.
func TestContainerfileScrubsVaryingState(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop"}}
	for _, pm := range SupportedPMs() {
		cf, err := Containerfile(m, "base@sha256:abc", pm, "")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(cf, "/var/log/*") {
			t.Errorf("%s: does not scrub /var/log", pm)
		}
		if strings.Contains(cf, "/usr/lib/sysimage/rpm") {
			t.Errorf("%s: must not scrub the rpmdb", pm)
		}
	}
}

// With no packages the transaction layer is omitted entirely.
func TestContainerfileNoPackagesOmitsLayer(t *testing.T) {
	cf, err := Containerfile(&manifest.Manifest{}, "base@sha256:abc", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cf, "dnf -y install") {
		t.Error("empty manifest must not emit an install command")
	}
	if got := strings.Count(cf, "<<'REMORA_EOF'"); got != 2 {
		t.Errorf("want 2 layers without packages, got %d", got)
	}
}

// With a lockfile the package layer installs from it and never from the spec
// list — installing both would double-resolve and defeat the cache key.
func TestContainerfileLockfileInstall(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop", "vim"}}
	cf, err := Containerfile(m, "base@sha256:abc", "dnf", "remora.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cf, "COPY remora.lock.yaml /run/remora/remora.lock.yaml") {
		t.Error("lockfile must be COPYied into the build so podman keys the layer on it")
	}
	if !strings.Contains(cf, "dnf5 manifest install --assumeyes --manifest /run/remora/remora.lock.yaml") {
		t.Error("missing lockfile install command")
	}
	if strings.Contains(cf, "dnf -y install") {
		t.Error("must not also install from the spec list when a lockfile is used")
	}
	// The COPY must precede the RUN that consumes it.
	if strings.Index(cf, "COPY remora.lock.yaml") > strings.Index(cf, "manifest install") {
		t.Error("COPY must come before the install that reads it")
	}
	// The lockfile is build input, not image content.
	if !strings.Contains(cf, "rm -rf /run/remora ") {
		t.Error("lockfile must be scrubbed from the image")
	}
}

// A package manager with no resolver must ignore the lockfile argument
// entirely rather than emitting a COPY for a file that will not exist.
func TestContainerfileLockfileIgnoredWithoutResolver(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop"}}
	for _, pmName := range []string{"zypper", "pacman", "portage", "apk"} {
		cf, err := Containerfile(m, "base@sha256:abc", pmName, "remora.lock.yaml")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cf, "remora.lock.yaml") {
			t.Errorf("%s has no resolver but referenced a lockfile", pmName)
		}
		if !strings.Contains(cf, "htop") {
			t.Errorf("%s must fall back to installing from the spec list", pmName)
		}
	}
}

func TestContainerfileAptLockfileInstall(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop", "vim"}}
	cf, err := Containerfile(m, "base@sha256:abc", "apt", "remora.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cf, "COPY remora.lock.yaml /run/remora/remora.lock.yaml") {
		t.Error("lockfile must be COPYied into the build so podman keys the layer on it")
	}
	if !strings.Contains(cf, "apt-get install -y --no-install-recommends $lock_pkgs") {
		t.Error("missing apt lockfile install command")
	}
	if strings.Contains(cf, "DEBIAN_FRONTEND=noninteractive apt-get install -y \\\n    htop") {
		t.Error("must not also install from the spec list when a lockfile is used")
	}
	if strings.Index(cf, "COPY remora.lock.yaml") > strings.Index(cf, "lock_pkgs") {
		t.Error("COPY must come before the install that reads it")
	}
	if !strings.Contains(cf, "rm -rf /run/remora ") {
		t.Error("lockfile must be scrubbed from the image")
	}
	// Determinism has to hold for apt lockfile rendering too.
	cf2, err := Containerfile(m, "base@sha256:abc", "apt", "remora.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cf != cf2 {
		t.Error("apt lockfile rendering is not deterministic")
	}
}

// Debian and Alpine use dash/ash for /bin/sh, which reject `set -euo pipefail`.
func TestContainerfilePortableShellPreamble(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop"}}
	for _, pm := range SupportedPMs() {
		cf, err := Containerfile(m, "base@sha256:abc", pm, "")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cf, "set -euo pipefail") {
			t.Errorf("%s: Containerfile must not emit bare `set -euo pipefail` (fails under dash/ash)", pm)
		}
		if !strings.Contains(cf, "set -eu\n") {
			t.Errorf("%s: Containerfile missing `set -eu`", pm)
		}
	}
}

// An empty package list emits no transaction layer at all, lockfile or not.
func TestContainerfileLockfileNoPackages(t *testing.T) {
	cf, err := Containerfile(&manifest.Manifest{}, "base@sha256:abc", "dnf", "remora.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cf, "remora.lock.yaml") {
		t.Error("no packages means no lockfile COPY")
	}
}

// Determinism has to hold on the lockfile path too — it is the whole point.
func TestContainerfileLockfileDeterministic(t *testing.T) {
	m := &manifest.Manifest{Packages: []string{"htop", "vim"}}
	a, _ := Containerfile(m, "base@sha256:abc", "dnf", "remora.lock.yaml")
	b, _ := Containerfile(m, "base@sha256:abc", "dnf", "remora.lock.yaml")
	if a != b {
		t.Error("lockfile rendering is not deterministic")
	}
}

func nixManifest() *manifest.Manifest {
	return &manifest.Manifest{
		Packages: []string{"htop"},
		Nix: &manifest.Nix{
			Nixpkgs:  "github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567",
			Packages: []string{"ripgrep", "python3Packages.requests"},
		},
	}
}

func TestContainerfileNixLayer(t *testing.T) {
	out, err := Containerfile(nixManifest(), "quay.io/fedora/fedora-bootc:latest", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"AS nix-build",
		"@sha256:",
		"github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567",
		`"ripgrep" "python3Packages.requests"`,
		"COPY --from=nix-build /out/ /",
		"/nix/var/nix/profiles/remora/bin",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q", w)
		}
	}
	// Nix stage and its COPY must not disturb the invariant: nix stage first,
	// packages, then Nix COPY, then user scripts.
	order := []string{"AS nix-build", "FROM quay.io/fedora", "dnf -y install", "COPY --from=nix-build", "/ctx/build_files/*.sh"}
	last := -1
	for _, o := range order {
		i := strings.Index(out, o)
		if i <= last {
			t.Fatalf("%q out of order", o)
		}
		last = i
	}
	// Three base layers plus exactly one for the Nix stage.
	if n := strings.Count(out, "<<'REMORA_EOF'"); n != 4 {
		t.Errorf("heredocs = %d, want 4", n)
	}
}

func TestContainerfileNoNixByDefault(t *testing.T) {
	out, err := Containerfile(&manifest.Manifest{Packages: []string{"htop"}}, "b@sha256:aa", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "nix") {
		t.Error("Containerfile mentions nix without a nix: section")
	}
	if n := strings.Count(out, "<<'REMORA_EOF'"); n != 3 {
		t.Errorf("heredocs = %d, want 3", n)
	}
}

func TestContainerfileNixInputs(t *testing.T) {
	m := nixManifest()
	pin := "github:owner/repo/" + strings.Repeat("c", 40)
	m.Nix.Packages = append(m.Nix.Packages, "extra#mytool")
	m.Nix.Inputs = map[string]manifest.NixInput{"extra": {URL: pin}}
	out, err := Containerfile(m, "quay.io/fedora/fedora-bootc:latest", "dnf", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"extra#mytool"`, `extra = let f = builtins.getFlake "` + pin + `"`, "COPY --from=nix-build /out/ /"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q", w)
		}
	}
}
