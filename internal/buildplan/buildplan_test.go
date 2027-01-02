package buildplan

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/remora/internal/bootc"
	"github.com/tuna-os/remora/internal/factory"
	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/resolve"
)

// putOnPath writes an executable stub to a temp dir and prepends it to PATH.
func putOnPath(t *testing.T, name, script string) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
}

// ResolveBase must reuse an existing pin rather than re-resolving, which is
// what makes two rebuilds a week apart produce the same image. Only
// `remora upgrade` (or a changed base: in the manifest) moves it.
func TestResolveBaseReusesPin(t *testing.T) {
	dir := t.TempDir()
	const pin = "quay.io/fedora/fedora-bootc@sha256:abc"
	if err := manifest.SaveBase(dir, pin); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		m    *manifest.Manifest
	}{
		// "" means follow the booted image; the pin records what that
		// resolved to, so it is reused rather than re-read from bootc.
		{"follow booted", &manifest.Manifest{}},
		// An explicit base naming the same image keeps the pin.
		{"same image", &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc"}},
		// A base given with its digest already is the pin.
		{"same pinned ref", &manifest.Manifest{Base: pin}},
	}
	for _, c := range cases {
		got, err := ResolveBase(dir, c.m)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != pin {
			t.Errorf("%s: got %q, want the existing pin %q", c.name, got, pin)
		}
	}
}

// Pointing base: at a different image must not silently keep building the
// old one: the stale pin is dropped, the new ref is pinned from the registry,
// and the old pin is kept as base.previous for rollback.
func TestResolveBaseRepinsChangedBase(t *testing.T) {
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:new\n")
	dir := t.TempDir()
	const stale = "quay.io/fedora/fedora-bootc@sha256:abc"
	if err := manifest.SaveBase(dir, stale); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{Base: "docker.io/library/debian"}
	got, err := ResolveBase(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	const want = "docker.io/library/debian@sha256:new"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if pin := manifest.LoadBase(dir); pin != want {
		t.Errorf("saved pin = %q, want %q", pin, want)
	}
	if prev := manifest.LoadBasePrevious(dir); prev != stale {
		t.Errorf("base.previous = %q, want the replaced pin %q", prev, stale)
	}
}

// An unreachable registry degrades to building from the unpinned ref, but
// that ref must never be recorded as the pin: a later run with the registry
// back must still pin it to a digest.
func TestResolveBaseUnpinnedWhenRegistryUnreachable(t *testing.T) {
	putOnPath(t, "skopeo", "#!/bin/sh\nexit 1\n")
	dir := t.TempDir()
	m := &manifest.Manifest{Base: "docker.io/library/debian"}
	got, err := ResolveBase(dir, m)
	if err != nil {
		t.Fatalf("registry failure must fall back, not fail: %v", err)
	}
	if got != m.Base {
		t.Errorf("got %q, want the unpinned ref %q", got, m.Base)
	}
	if pin := manifest.LoadBase(dir); pin != "" {
		t.Errorf("unpinned ref recorded as the pin: %q", pin)
	}
}

// A base given with its digest is already a pin; it is saved without asking
// the registry.
func TestResolveBaseExplicitDigestSkipsRegistry(t *testing.T) {
	t.Setenv("PATH", "/nonexistent-dir")
	dir := t.TempDir()
	const ref = "docker.io/library/debian@sha256:abc"
	got, err := ResolveBase(dir, &manifest.Manifest{Base: ref})
	if err != nil {
		t.Fatal(err)
	}
	if got != ref {
		t.Errorf("got %q, want %q", got, ref)
	}
	if pin := manifest.LoadBase(dir); pin != ref {
		t.Errorf("saved pin = %q, want %q", pin, ref)
	}
}

// A base: carrying a digest has nothing to upgrade to: reporting the registry's
// newer digest would be undone by the next ResolveBase, leaving base.previous
// naming a digest that was never built from.
func TestUpgradeBaseKeepsExplicitDigest(t *testing.T) {
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:new\n")
	dir := t.TempDir()
	const ref = "quay.io/x/y@sha256:old"
	m := &manifest.Manifest{Base: ref}
	old, updated, err := UpgradeBase(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if old != ref || updated != ref {
		t.Errorf("UpgradeBase = %q, %q; want both %q", old, updated, ref)
	}
	if _, err := ResolveBase(dir, m); err != nil {
		t.Fatal(err)
	}
	if pin := manifest.LoadBase(dir); pin != ref {
		t.Errorf("saved pin = %q, want %q", pin, ref)
	}
	if prev := manifest.LoadBasePrevious(dir); prev != "" {
		t.Errorf("base.previous = %q, want empty", prev)
	}
}

// Moving a digest-pinned base: off the rejected base lifts the rollback hold;
// staying on it keeps the hold.
func TestUpgradeBaseExplicitDigestHold(t *testing.T) {
	t.Setenv("PATH", "/nonexistent-dir")
	const held = "quay.io/x/y@sha256:bad"
	for _, c := range []struct {
		base     string
		wantHold bool
	}{
		{held, true},
		{"quay.io/x/y@sha256:fixed", false},
	} {
		dir := t.TempDir()
		if err := manifest.SaveHold(dir, manifest.HoldRecord{DerivedDigest: "sha256:derived", Base: held}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := UpgradeBase(dir, &manifest.Manifest{Base: c.base}); err != nil {
			t.Fatalf("%s: %v", c.base, err)
		}
		hold, err := manifest.LoadHold(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := hold != nil; got != c.wantHold {
			t.Errorf("%s: hold present = %v, want %v", c.base, got, c.wantHold)
		}
	}
}

// With no base: and no pin, the booted image is followed and pinned to the
// digest bootc reports, so the next rebuild does not chase a moving tag.
func TestResolveBaseFollowsBootedImageDigest(t *testing.T) {
	cases := []struct {
		name, status, want string
	}{
		{
			"digest reported",
			`{"status":{"booted":{"image":{"image":{"image":"quay.io/fedora/fedora-bootc:42"},"imageDigest":"sha256:abc"}}}}`,
			"quay.io/fedora/fedora-bootc:42@sha256:abc",
		},
		{
			"no digest reported",
			`{"status":{"booted":{"image":{"image":{"image":"quay.io/fedora/fedora-bootc:42"}}}}}`,
			"quay.io/fedora/fedora-bootc:42",
		},
	}
	for _, c := range cases {
		putOnPath(t, "bootc", "#!/bin/sh\ncat <<'EOF'\n"+c.status+"\nEOF\n")
		dir := t.TempDir()
		got, err := ResolveBase(dir, &manifest.Manifest{})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if pin := manifest.LoadBase(dir); pin != c.want {
			t.Errorf("%s: saved pin = %q, want %q", c.name, pin, c.want)
		}
	}
}

// Following the booted image off a bootc system is an error, and nothing is
// pinned.
func TestResolveBaseNotABootcSystem(t *testing.T) {
	t.Setenv("PATH", "/nonexistent-dir")
	dir := t.TempDir()
	if _, err := ResolveBase(dir, &manifest.Manifest{}); err == nil {
		t.Fatal("expected an error without bootc")
	}
	if pin := manifest.LoadBase(dir); pin != "" {
		t.Errorf("pin written on failure: %q", pin)
	}
}

// An explicit base: can be any distribution, so the package manager must not
// be inferred from the host. An explicit package_manager always wins.
func TestResolvePMExplicitWins(t *testing.T) {
	m := &manifest.Manifest{Base: "docker.io/library/debian", PackageManager: "apt"}
	got, err := ResolvePM(m, "docker.io/library/debian@sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	if got != "apt" {
		t.Errorf("got %q, want apt", got)
	}
}

// An explicit base: is probed for its own package manager instead of
// inheriting the host's.
func TestResolvePMProbesExplicitBase(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\necho bin=apt-get\necho id=debian\n")
	m := &manifest.Manifest{Base: "docker.io/library/debian"}
	got, err := ResolvePM(m, "docker.io/library/debian@sha256:abc")
	if err != nil {
		t.Fatal(err)
	}
	if got != "apt" {
		t.Errorf("got %q, want apt", got)
	}
}

// When the base cannot be probed, the error names the manifest override.
func TestResolvePMProbeFailureNamesOverride(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\nexit 1\n")
	m := &manifest.Manifest{Base: "docker.io/library/debian"}
	_, err := ResolvePM(m, "docker.io/library/debian@sha256:abc")
	if err == nil {
		t.Fatal("expected an error when the probe fails")
	}
	if !strings.Contains(err.Error(), "set package_manager") {
		t.Errorf("error = %v, want it to name the package_manager override", err)
	}
}

// ResolveLock must never leave a lockfile behind on any path that returns "".
// A surviving lockfile would keep pinning an old package set forever once the
// resolver stopped being available — the Containerfile would stop COPYing it,
// but a later run that regained the resolver would silently reuse it.
func TestResolveLockClearsStaleLockfileOnEveryFallback(t *testing.T) {
	cases := []struct {
		name string
		m    *manifest.Manifest
		pm   string
	}{
		{"no packages", &manifest.Manifest{}, "dnf"},
		{"explicitly disabled", &manifest.Manifest{Packages: []string{"htop"}, Lockfile: boolPtr(false)}, "dnf"},
		{"package manager has no resolver", &manifest.Manifest{Packages: []string{"htop"}}, "zypper"},
		// dnf/apt with no reachable podman/base: Available() fails, so this
		// falls back too rather than failing the build.
		{"dnf resolver unavailable", &manifest.Manifest{Packages: []string{"htop"}}, "dnf"},
		{"apt resolver unavailable", &manifest.Manifest{Packages: []string{"htop"}}, "apt"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		stale := resolve.Path(dir)
		if err := os.WriteFile(stale, []byte("stale lockfile"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := ResolveLock(dir, c.m, "localhost/definitely-not-a-real-image:missing", c.pm)
		if got != "" {
			t.Errorf("%s: expected a fallback to the spec list, got lock %q", c.name, got)
		}
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Errorf("%s: stale lockfile survived the fallback", c.name)
		}
	}
}

// An explicit `lockfile: false` is the documented escape hatch, so it must
// win even where the resolver would otherwise be used.
func TestResolveLockRespectsOptOut(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Packages: []string{"htop"}, Lockfile: boolPtr(false)}
	if got := ResolveLock(dir, m, "base@sha256:abc", "dnf"); got != "" {
		t.Errorf("lockfile: false must force the spec-list path, got %q", got)
	}
}

// The resolver runs only when there are packages and lockfile is not opted
// out, and a resolver that fails must not be reported as having produced a
// lockfile: the Containerfile would COPY a file that does not exist.
func TestResolveLockRunsResolverOnlyWhenWanted(t *testing.T) {
	cases := []struct {
		name string
		m    *manifest.Manifest
		runs bool
	}{
		{"no packages", &manifest.Manifest{}, false},
		{"no packages, lockfile: true", &manifest.Manifest{Lockfile: boolPtr(true)}, false},
		{"lockfile: false", &manifest.Manifest{Packages: []string{"htop"}, Lockfile: boolPtr(false)}, false},
		{"lockfile unset", &manifest.Manifest{Packages: []string{"htop"}}, true},
		{"lockfile: true", &manifest.Manifest{Packages: []string{"htop"}, Lockfile: boolPtr(true)}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The availability probe succeeds; the resolution itself fails.
			called := filepath.Join(t.TempDir(), "called")
			putOnPath(t, "podman", "#!/bin/sh\n: > "+called+"\ncase \"$*\" in *--assumeyes*) exit 1;; esac\nexit 0\n")
			dir := t.TempDir()
			if err := os.WriteFile(resolve.Path(dir), []byte("stale"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := ResolveLock(dir, c.m, "base@sha256:abc", "dnf"); got != "" {
				t.Errorf("ResolveLock = %q, want the spec-list fallback", got)
			}
			if _, err := os.Stat(resolve.Path(dir)); !os.IsNotExist(err) {
				t.Errorf("stale lockfile survived: %v", err)
			}
			if _, err := os.Stat(called); (err == nil) != c.runs {
				t.Errorf("resolver ran = %v, want %v", err == nil, c.runs)
			}
		})
	}
}

func boolPtr(b bool) *bool { return &b }

func TestReconcileUpdatesRuntimeUnitsFromManifest(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:abc"); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{
		PackageManager: "dnf",
		Image:          "localhost/remora:first",
		Schedule:       "daily",
	}
	checkRootExe := func(exe string) error {
		return factory.CheckExecutableWith(exe, func(string) (uint32, os.FileMode, error) {
			return 0, 0o755, nil
		})
	}
	reloads := 0
	installUnits := true
	reconcile := func() {
		t.Helper()
		if err := Reconcile(dir, m, false, installUnits, root, "/usr/bin/remora", checkRootExe, func() error {
			reloads++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		installUnits = false
	}
	readUnit := func(path string) string {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}

	reconcile()
	if reloads != 1 {
		t.Fatalf("initial reconciliation reloaded systemd %d times, want 1", reloads)
	}
	reconcile()
	if reloads != 1 {
		t.Fatalf("unchanged reconciliation reloaded systemd; got %d reloads, want 1", reloads)
	}

	m.Image = "localhost/remora:second"
	m.Schedule = "weekly"
	reconcile()
	if reloads != 2 {
		t.Fatalf("changed reconciliation produced %d reloads, want 2", reloads)
	}
	if got, want := readUnit(factory.QuadletPath), factory.Quadlet(m, dir, "/usr/bin/remora"); got != want {
		t.Errorf("quadlet not reconciled from changed image:\n got %q\nwant %q", got, want)
	}
	if got, want := readUnit(factory.TimerPath), factory.Timer(m); got != want {
		t.Errorf("timer not reconciled from changed schedule:\n got %q\nwant %q", got, want)
	}
}

// A command run with another --dir (a test, a CI smoke step, a trial build
// context) must not take over the units of the state directory the host was
// initialized with: the scheduled root build would follow it from then on.
// It gets its build context and a warning that names the directory the units
// belong to.
func TestReconcileLeavesUnitsOfAnotherStateDirAlone(t *testing.T) {
	root := t.TempDir()
	hostDir := t.TempDir()
	otherDir := t.TempDir()
	for _, dir := range []string{hostDir, otherDir} {
		if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:abc"); err != nil {
			t.Fatal(err)
		}
	}
	reloads := 0
	reload := func() error {
		reloads++
		return nil
	}
	host := &manifest.Manifest{PackageManager: "dnf", Schedule: "daily"}
	if err := Reconcile(hostDir, host, false, true, root, "/usr/bin/remora", func(string) error { return nil }, reload); err != nil {
		t.Fatal(err)
	}
	wantQuadlet := factory.Quadlet(host, hostDir, "/usr/bin/remora")
	wantTimer := factory.Timer(host)

	stderr := os.Stderr
	t.Cleanup(func() { os.Stderr = stderr })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	other := &manifest.Manifest{PackageManager: "dnf", Image: "localhost/remora:other", Schedule: "weekly"}
	err = Reconcile(otherDir, other, false, false, root, "/usr/bin/remora", func(string) error { return nil }, reload)
	os.Stderr = stderr
	_ = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	warning, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]string{factory.QuadletPath: wantQuadlet, factory.TimerPath: wantTimer} {
		got, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s was rewritten for another state directory:\n got %q\nwant %q", path, got, want)
		}
	}
	if reloads != 1 {
		t.Errorf("systemd reloaded %d times, want 1 (the initial install only)", reloads)
	}
	if !strings.Contains(string(warning), hostDir) {
		t.Errorf("no warning names the directory the units belong to (%s): %q", hostDir, warning)
	}
	if _, err := os.Stat(filepath.Join(otherDir, "Containerfile")); err != nil {
		t.Errorf("the other state directory must still get its build context: %v", err)
	}
}

// bootcStatus stubs `bootc status --json` with the given staged and booted
// image digests; "" omits that deployment.
func bootcStatus(t *testing.T, staged, booted string) {
	t.Helper()
	deployment := func(digest string) string {
		return `{"image":{"image":{"image":"localhost/remora:latest"},"imageDigest":"` + digest + `"}}`
	}
	var parts []string
	if staged != "" {
		parts = append(parts, `"staged":`+deployment(staged))
	}
	if booted != "" {
		parts = append(parts, `"booted":`+deployment(booted))
	}
	putOnPath(t, "bootc", "#!/bin/sh\ncat <<'EOF'\n{\"status\":{"+strings.Join(parts, ",")+"}}\nEOF\n")
}

// The no-op rebuild: a rebuild that reproduced the digest already staged (or
// booted, when nothing is staged) must not switch again, and every switch
// target carries the digest, never the bare tag.
func TestApplyPlanSkipsSwitchWhenDigestUnchanged(t *testing.T) {
	cases := []struct {
		name, staged, booted string
		noop                 bool
	}{
		{"booted matches, nothing staged", "", "sha256:built", true},
		{"staged matches", "sha256:built", "sha256:old", true},
		// The staged deployment is what boots next, so it decides even when
		// the booted one already matches.
		{"staged differs, booted matches", "sha256:other", "sha256:built", false},
		{"booted differs, nothing staged", "", "sha256:old", false},
		// bootc reporting no digest is not a match.
		{"no digest reported", "", "", false},
	}
	for _, c := range cases {
		putOnPath(t, "podman", "#!/bin/sh\necho sha256:built\n")
		bootcStatus(t, c.staged, c.booted)
		plan, err := ApplyPlan(t.TempDir(), &manifest.Manifest{})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if plan.Noop != c.noop {
			t.Errorf("%s: noop = %v, want %v", c.name, plan.Noop, c.noop)
		}
		if want := "localhost/remora:latest@sha256:built"; plan.Ref != want {
			t.Errorf("%s: ref = %q, want the digest-pinned %q", c.name, plan.Ref, want)
		}
	}
}

// Without a locally built image there is nothing to switch to, and the
// deployment is never consulted.
func TestApplyPlanRequiresBuiltImage(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\nexit 125\n")
	putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
	_, err := ApplyPlan(t.TempDir(), &manifest.Manifest{Image: "localhost/remora:test"})
	if err == nil || !strings.Contains(err.Error(), "run `remora build` first") {
		t.Fatalf("err = %v, want the build-first error", err)
	}
}

// When bootc cannot report the deployment, apply must fail rather than switch
// blind.
func TestApplyPlanBootcFailureIsAnError(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:built\n")
	putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
	if _, err := ApplyPlan(t.TempDir(), &manifest.Manifest{}); err == nil {
		t.Fatal("expected an error when bootc status fails")
	}
}

// upgrade moves the pin to the registry's current digest for the same image
// and keeps the old pin for rollback; an unchanged digest rewrites nothing.
func TestUpgradeBaseMovesPin(t *testing.T) {
	const name = "quay.io/fedora/fedora-bootc"
	cases := []struct {
		name, latest, wantPrevious string
	}{
		{"new digest", "sha256:new", name + "@sha256:old"},
		{"up to date", "sha256:old", name + "@sha256:older"},
	}
	for _, c := range cases {
		putOnPath(t, "skopeo", "#!/bin/sh\necho "+c.latest+"\n")
		dir := t.TempDir()
		for _, pin := range []string{name + "@sha256:older", name + "@sha256:old"} {
			if err := manifest.SaveBase(dir, pin); err != nil {
				t.Fatal(err)
			}
		}
		old, updated, err := UpgradeBase(dir, &manifest.Manifest{Base: name})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if old != name+"@sha256:old" {
			t.Errorf("%s: old = %q", c.name, old)
		}
		if want := name + "@" + c.latest; updated != want || manifest.LoadBase(dir) != want {
			t.Errorf("%s: updated = %q, pin = %q, want %q", c.name, updated, manifest.LoadBase(dir), want)
		}
		if prev := manifest.LoadBasePrevious(dir); prev != c.wantPrevious {
			t.Errorf("%s: base.previous = %q, want %q", c.name, prev, c.wantPrevious)
		}
	}
}

// An unreachable registry fails the upgrade and leaves the pin alone.
func TestUpgradeBaseRegistryFailureKeepsPin(t *testing.T) {
	putOnPath(t, "skopeo", "#!/bin/sh\nexit 1\n")
	dir := t.TempDir()
	const pin = "quay.io/fedora/fedora-bootc@sha256:old"
	if err := manifest.SaveBase(dir, pin); err != nil {
		t.Fatal(err)
	}
	if _, _, err := UpgradeBase(dir, &manifest.Manifest{}); err == nil {
		t.Fatal("expected an error when the registry is unreachable")
	}
	if got := manifest.LoadBase(dir); got != pin {
		t.Errorf("pin = %q, want it unchanged %q", got, pin)
	}
}

// rebase records the image name in the manifest and the digest in the pin
// file. A ref given with a digest is used as is, without the registry.
func TestRebaseBasePinsAndRecordsName(t *testing.T) {
	cases := []struct {
		name, ref, skopeo, wantPin string
	}{
		{"tag resolved from registry", "docker.io/library/debian:13", "#!/bin/sh\necho sha256:new\n", "docker.io/library/debian:13@sha256:new"},
		{"digest given", "docker.io/library/debian@sha256:abc", "#!/bin/sh\nexit 1\n", "docker.io/library/debian@sha256:abc"},
	}
	for _, c := range cases {
		putOnPath(t, "skopeo", c.skopeo)
		dir := t.TempDir()
		const old = "quay.io/fedora/fedora-bootc@sha256:old"
		if err := manifest.SaveBase(dir, old); err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{Packages: []string{"htop"}}
		pinned, err := RebaseBase(dir, m, c.ref)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if pinned != c.wantPin || manifest.LoadBase(dir) != c.wantPin {
			t.Errorf("%s: pinned = %q, pin = %q, want %q", c.name, pinned, manifest.LoadBase(dir), c.wantPin)
		}
		wantName, _, _ := strings.Cut(c.wantPin, "@")
		saved, err := manifest.Load(dir)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if saved.Base != wantName {
			t.Errorf("%s: manifest base = %q, want the undigested %q", c.name, saved.Base, wantName)
		}
		if prev := manifest.LoadBasePrevious(dir); prev != old {
			t.Errorf("%s: base.previous = %q, want %q", c.name, prev, old)
		}
	}
}

// When the new base cannot be pinned, neither the manifest nor the pin moves.
func TestRebaseBaseRegistryFailureWritesNothing(t *testing.T) {
	putOnPath(t, "skopeo", "#!/bin/sh\nexit 1\n")
	dir := t.TempDir()
	const old = "quay.io/fedora/fedora-bootc@sha256:old"
	if err := manifest.SaveBase(dir, old); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc"}
	if _, err := RebaseBase(dir, m, "docker.io/library/debian:13"); err == nil {
		t.Fatal("expected an error when the registry is unreachable")
	}
	if m.Base != "quay.io/fedora/fedora-bootc" {
		t.Errorf("manifest base changed to %q", m.Base)
	}
	if _, err := os.Stat(manifest.Path(dir)); !os.IsNotExist(err) {
		t.Errorf("manifest written on failure")
	}
	if got := manifest.LoadBase(dir); got != old {
		t.Errorf("pin = %q, want it unchanged %q", got, old)
	}
}

func bootcStatusFull(t *testing.T, staged, booted, rollback string, queued bool, argsLog string) {
	t.Helper()
	deployment := func(digest string) string {
		return `{"image":{"image":{"image":"localhost/remora:latest","transport":"containers-storage"},"imageDigest":"` + digest + `"}}`
	}
	var parts []string
	if staged != "" {
		parts = append(parts, `"staged":`+deployment(staged))
	}
	if booted != "" {
		parts = append(parts, `"booted":`+deployment(booted))
	}
	if rollback != "" {
		parts = append(parts, `"rollback":`+deployment(rollback))
	}
	if queued {
		parts = append(parts, `"rollbackQueued":true`)
	}
	logCmd := ""
	if argsLog != "" {
		logCmd = "echo \"$*\" >> " + argsLog + "\n"
	}
	script := "#!/bin/sh\n" + logCmd +
		"if [ \"$1\" = \"status\" ]; then\n" +
		"  cat <<'EOF'\n{\"status\":{" + strings.Join(parts, ",") + "}}\nEOF\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 0\n"
	putOnPath(t, "bootc", script)
}

func TestApplyPlanHoldsRejectedDerivedAndBaseIdentity(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc", Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	const badBase = "quay.io/fedora/fedora-bootc@sha256:badbase"
	if err := manifest.SaveBase(dir, badBase); err != nil {
		t.Fatal(err)
	}
	inputs, err := manifest.InputsDigest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveHold(dir, manifest.HoldRecord{
		DerivedDigest:  "sha256:badderived",
		Base:           badBase,
		ManifestDigest: inputs,
	}); err != nil {
		t.Fatal(err)
	}

	bootcStatus(t, "", "sha256:good")

	// Exact rejected derived digest is held.
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	plan, err := ApplyPlan(dir, m)
	if err != nil {
		t.Fatalf("ApplyPlan: %v", err)
	}
	if !plan.Held {
		t.Errorf("expected Held=true for rejected derived digest, got %+v", plan)
	}

	// Same base + unchanged manifest inputs are held even if derived digest differs.
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:rebuiltdifferent\n")
	plan, err = ApplyPlan(dir, m)
	if err != nil {
		t.Fatalf("ApplyPlan: %v", err)
	}
	if !plan.Held {
		t.Errorf("expected Held=true for unchanged base+manifest, got %+v", plan)
	}

	// Moving base to a new digest and building a new derived image lifts the hold on apply.
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:newbase"); err != nil {
		t.Fatal(err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:newderived\n")
	plan, err = ApplyPlan(dir, m)
	if err != nil {
		t.Fatalf("ApplyPlan: %v", err)
	}
	if plan.Held || plan.Noop || plan.ClearHold {
		t.Errorf("expected switch that keeps the base-protecting hold, got %+v", plan)
	}
}

func TestApplyPlanSwitchKeepsBaseHold(t *testing.T) {
	dir := t.TempDir()
	const baseName = "quay.io/fedora/fedora-bootc"
	const goodBase = baseName + "@sha256:goodbase"
	const badBase = baseName + "@sha256:badbase"
	m := &manifest.Manifest{Base: baseName, Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, goodBase); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, badBase); err != nil {
		t.Fatal(err)
	}
	bootcStatusFull(t, "", "sha256:baddrived", "sha256:goodderived", false, "")
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:baddrived\n")
	if _, err := Rollback(dir, m); err != nil {
		t.Fatal(err)
	}
	if _, err := RebaseBase(dir, m, goodBase); err != nil {
		t.Fatal(err)
	}

	// Rebuild on the good base is not byte-identical to the booted digest.
	bootcStatusFull(t, "", "sha256:goodderived", "sha256:baddrived", false, "")
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:rebuiltgood\n")
	plan, err := ApplyPlan(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Held || plan.Noop || plan.ClearHold {
		t.Fatalf("expected switch without ClearHold, got %+v", plan)
	}

	// The registry still serves the bad base: upgrade must refuse it.
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:badbase\n")
	if _, _, err := UpgradeBase(dir, m); err == nil {
		t.Fatal("UpgradeBase re-pinned the rejected base after a switch")
	}
	if h, _ := manifest.LoadHold(dir); h == nil {
		t.Fatal("hold was dropped while the registry still serves the rejected base")
	}
}

// When the built image is already booted, the hold is lifted only once the
// manifest inputs are known to differ from the rejected ones on the same base.
// A switch to a new build never lifts a hold that protects a base.
func TestApplyPlanNoopClearsHoldOnlyForChangedInputs(t *testing.T) {
	const pin = "quay.io/fedora/fedora-bootc@sha256:pinned"
	cases := []struct {
		name   string
		booted string
		hold   manifest.HoldRecord
		want   bool
	}{
		{"same base, changed inputs", "sha256:built", manifest.HoldRecord{Base: pin, ManifestDigest: "sha256:oldinputs"}, true},
		{"other base", "sha256:built", manifest.HoldRecord{Base: "quay.io/fedora/fedora-bootc@sha256:other", ManifestDigest: "sha256:oldinputs"}, false},
		{"rejected inputs unknown", "sha256:built", manifest.HoldRecord{Base: pin}, false},
		{"rejected base unknown", "sha256:built", manifest.HoldRecord{ManifestDigest: "sha256:oldinputs"}, false},
		{"same base, changed inputs, not booted", "sha256:old", manifest.HoldRecord{Base: pin, ManifestDigest: "sha256:oldinputs"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := manifest.SaveBase(dir, pin); err != nil {
				t.Fatal(err)
			}
			c.hold.DerivedDigest = "sha256:rejected"
			if err := manifest.SaveHold(dir, c.hold); err != nil {
				t.Fatal(err)
			}
			putOnPath(t, "podman", "#!/bin/sh\necho sha256:built\n")
			bootcStatus(t, "", c.booted)
			plan, err := ApplyPlan(dir, &manifest.Manifest{Packages: []string{"htop"}})
			if err != nil {
				t.Fatal(err)
			}
			noop := c.booted == "sha256:built"
			if plan.Noop != noop || plan.Held || plan.ClearHold != c.want {
				t.Errorf("plan = %+v, want Noop = %v, not Held, ClearHold = %v", plan, noop, c.want)
			}
		})
	}
}

// Picking the wrong digest here would hold the good image, or roll back onto
// the rejected one.
func TestPlanRollbackTarget(t *testing.T) {
	dep := func(digest string) *bootc.Deployment { return &bootc.Deployment{ImageDigest: digest} }
	cases := []struct {
		name   string
		status bootc.Status
		local  string
		want   string // "" means an error
		run    bool
	}{
		{"queued: booted is rejected", bootc.Status{RollbackQueued: true, Booted: dep("booted")}, "local", "booted", false},
		{"queued: booted digest unknown", bootc.Status{RollbackQueued: true, Booted: dep("")}, "local", "local", false},
		{"queued: nothing booted", bootc.Status{RollbackQueued: true}, "local", "local", false},
		{"queued: no digest at all", bootc.Status{RollbackQueued: true}, "", "", false},
		{"already rolled back", bootc.Status{Booted: dep("good"), Rollback: dep("local")}, "local", "local", false},
		{"rollback slot is not the local build", bootc.Status{Booted: dep("booted"), Rollback: dep("good")}, "local", "booted", true},
		{"booted and rollback both the local build", bootc.Status{Booted: dep("local"), Rollback: dep("local")}, "local", "local", true},
		{"no local build, digests unknown", bootc.Status{Booted: dep("booted"), Rollback: dep("")}, "", "booted", true},
		{"no rollback deployment", bootc.Status{Booted: dep("booted")}, "local", "", false},
		{"local build staged", bootc.Status{Staged: dep("local"), Booted: dep("booted"), Rollback: dep("good")}, "local", "local", true},
		{"local build staged, also in rollback slot", bootc.Status{Staged: dep("local"), Booted: dep("booted"), Rollback: dep("local")}, "local", "local", true},
		{"local build staged, nothing booted", bootc.Status{Staged: dep("local"), Rollback: dep("good")}, "local", "local", true},
		{"other image staged", bootc.Status{Staged: dep("staged"), Booted: dep("booted"), Rollback: dep("good")}, "local", "booted", true},
		{"staged digest unknown, no local build", bootc.Status{Staged: dep(""), Booted: dep("booted"), Rollback: dep("good")}, "", "booted", true},
		{"nothing booted or staged", bootc.Status{Rollback: dep("local")}, "local", "", false},
		{"booted digest unknown", bootc.Status{Booted: dep(""), Rollback: dep("good")}, "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, run, err := planRollbackTarget(c.status, c.local)
			if (err != nil) != (c.want == "") {
				t.Fatalf("err = %v, want digest %q", err, c.want)
			}
			if got != c.want || run != c.run {
				t.Errorf("got (%q, %v), want (%q, %v)", got, run, c.want, c.run)
			}
		})
	}
}

func TestRollbackRefusesWhenHoldExistsAndNoneQueued(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc", Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:badbase"); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveHold(dir, manifest.HoldRecord{DerivedDigest: "sha256:baddrived"}); err != nil {
		t.Fatal(err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:otherbuild\n")
	bootcStatusFull(t, "", "sha256:goodderived", "sha256:baddrived", false, "")
	if _, err := Rollback(dir, m); err == nil {
		t.Fatal("Rollback ran bootc rollback despite an existing hold")
	}
}

func TestApplyPlanHoldsWhenBootcRollbackQueued(t *testing.T) {
	dir := t.TempDir()
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	bootcStatusFull(t, "sha256:good", "sha256:badderived", "", true, "")
	plan, err := ApplyPlan(dir, &manifest.Manifest{})
	if err != nil {
		t.Fatalf("ApplyPlan: %v", err)
	}
	if !plan.Held {
		t.Errorf("expected Held=true when rollbackQueued=true, got %+v", plan)
	}
}

func TestApplyPlanFailsClosedOnMalformedHold(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(manifest.HoldPath(dir), []byte("{bad-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	bootcStatus(t, "", "sha256:good")

	plan, err := ApplyPlan(dir, &manifest.Manifest{})
	if err == nil {
		t.Fatalf("ApplyPlan succeeded on malformed hold (%+v), want fail-closed error", plan)
	}
}

func TestUpgradeBaseRespectsHoldAndFailsClosed(t *testing.T) {
	const name = "quay.io/fedora/fedora-bootc"
	const goodBase = name + "@sha256:good"
	const badBase = name + "@sha256:bad"
	const newerBase = name + "@sha256:newer"

	dir := t.TempDir()
	m := &manifest.Manifest{Base: name}
	if err := manifest.SaveBase(dir, goodBase); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveHold(dir, manifest.HoldRecord{
		DerivedDigest: "sha256:badderived",
		Base:          badBase,
	}); err != nil {
		t.Fatal(err)
	}

	// Registry still serves the held bad base: UpgradeBase must refuse to move onto it.
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:bad\n")
	if _, _, err := UpgradeBase(dir, m); err == nil {
		t.Fatal("UpgradeBase moved onto held base, want error")
	}
	if got := manifest.LoadBase(dir); got != goodBase {
		t.Errorf("base pin changed to %q, want %q", got, goodBase)
	}

	// Upstream publishes a newer base: UpgradeBase moves to it.
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:newer\n")
	old, updated, err := UpgradeBase(dir, m)
	if err != nil {
		t.Fatalf("UpgradeBase to newer base: %v", err)
	}
	if old != goodBase || updated != newerBase || manifest.LoadBase(dir) != newerBase {
		t.Errorf("got (%q, %q), pin=%q, want (%q, %q)", old, updated, manifest.LoadBase(dir), goodBase, newerBase)
	}

	// Malformed hold fails closed without touching base.
	if err := os.WriteFile(manifest.HoldPath(dir), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := UpgradeBase(dir, m); err == nil {
		t.Fatal("UpgradeBase succeeded on malformed hold, want error")
	}
}

func TestRollbackRecordsHoldAndRestoresOnBootcFailure(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc", Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:badbase"); err != nil {
		t.Fatal(err)
	}

	// Bootc rollback failing must not leave a dangling hold record.
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	putOnPath(t, "bootc", "#!/bin/sh\nif [ \"$1\" = \"status\" ]; then\n  echo '{\"status\":{\"booted\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:badderived\"}},\"rollback\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:good\"}}}}'\n  exit 0\nfi\nexit 1\n")
	if _, err := Rollback(dir, m); err == nil {
		t.Fatal("Rollback succeeded when bootc rollback failed")
	}
	if hold, err := manifest.LoadHold(dir); err != nil || hold != nil {
		t.Fatalf("hold after failed bootc rollback = (%+v, %v), want (nil, nil)", hold, err)
	}

	// Successful rollback writes hold and runs `bootc rollback`.
	argsLog := filepath.Join(t.TempDir(), "bootc.log")
	bootcStatusFull(t, "", "sha256:badderived", "sha256:good", false, argsLog)
	res, err := Rollback(dir, m)
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if !res.ExecutedBootcRollback || !res.RollbackQueued || res.Record.Created == "" || res.Record.DerivedDigest != "sha256:badderived" {
		t.Errorf("unexpected RollbackResult: %+v", res)
	}
	logBytes, err := os.ReadFile(argsLog)
	if err != nil || !strings.Contains(string(logBytes), "\nrollback\n") {
		t.Errorf("bootc rollback not invoked; log = %q, err = %v", string(logBytes), err)
	}

	// Repeating rollback when rollbackQueued=true does not toggle `bootc rollback` again.
	argsLog2 := filepath.Join(t.TempDir(), "bootc2.log")
	bootcStatusFull(t, "sha256:good", "sha256:badderived", "", true, argsLog2)
	res2, err := Rollback(dir, m)
	if err != nil {
		t.Fatalf("Rollback with queued rollback: %v", err)
	}
	if res2.ExecutedBootcRollback {
		t.Error("ExecutedBootcRollback = true when rollbackQueued was already true")
	}
	if logBytes2, _ := os.ReadFile(argsLog2); strings.Contains(string(logBytes2), "\nrollback\n") {
		t.Errorf("bootc rollback called redundantly: %q", string(logBytes2))
	}

	// Already rebooted into good deployment with rejected local image in rollback slot:
	// records hold without toggling bootc rollback back onto the bad image.
	if _, err := manifest.ClearHold(dir); err != nil {
		t.Fatal(err)
	}
	argsLog3 := filepath.Join(t.TempDir(), "bootc3.log")
	bootcStatusFull(t, "", "sha256:good", "sha256:badderived", false, argsLog3)
	res3, err := Rollback(dir, m)
	if err != nil {
		t.Fatalf("Rollback after reboot: %v", err)
	}
	if res3.ExecutedBootcRollback || res3.Record.DerivedDigest != "sha256:badderived" {
		t.Errorf("unexpected post-reboot RollbackResult: %+v", res3)
	}
	if logBytes3, _ := os.ReadFile(argsLog3); strings.Contains(string(logBytes3), "\nrollback\n") {
		t.Errorf("bootc rollback called after reboot (would revert to bad image): %q", string(logBytes3))
	}
}

// A hold that cannot be removed after a failed bootc rollback stays active, so
// the operator has to hear about both failures.
func TestRollbackReportsHoldRestoreFailure(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc"}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	// `bootc rollback` swaps the new hold for a symlink, which ClearHold refuses
	// to remove (this also works as root, unlike permission bits).
	putOnPath(t, "bootc", "#!/bin/sh\nif [ \"$1\" = \"status\" ]; then\n  echo '{\"status\":{\"booted\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:badderived\"}},\"rollback\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:good\"}}}}'\n  exit 0\nfi\nln -sf /dev/null '"+manifest.HoldPath(dir)+"'\nexit 1\n")

	_, err := Rollback(dir, m)
	if err == nil {
		t.Fatal("Rollback succeeded when bootc rollback failed")
	}
	for _, want := range []string{"bootc rollback", "exit status 1", "restoring rollback hold", manifest.HoldPath(dir), "is not a regular file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// Rollback does not run bootc over an existing hold, so the branch that rewrites
// the previous one is tested directly.
func TestRollbackRestoreHoldReportsRewriteFailure(t *testing.T) {
	dir := t.TempDir()
	path := manifest.HoldPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.DevNull, path); err != nil {
		t.Fatal(err)
	}

	err := restoreHold(dir, true, []byte("previous"))
	if err == nil || !strings.Contains(err.Error(), "is not a regular file") {
		t.Fatalf("restoreHold error = %v, want the failed rewrite", err)
	}
}

// Exercises the end-to-end state-machine lifecycle:
// rollback -> scheduled rebuild -> restart (fresh manifest/hold reload) ->
// rebase --previous -> scheduled upgrade blocked on bad base -> new upstream base clears hold.
func TestRollbackSurvivesScheduledRebuildAndRestart(t *testing.T) {
	dir := t.TempDir()
	const baseName = "quay.io/fedora/fedora-bootc"
	const goodBase = baseName + "@sha256:goodbase"
	const badBase = baseName + "@sha256:badbase"
	const fixedBase = baseName + "@sha256:fixedbase"

	m := &manifest.Manifest{Base: baseName, Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, goodBase); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, badBase); err != nil {
		t.Fatal(err)
	}

	// 1. Booted into bad build; user rolls back.
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	bootcStatusFull(t, "", "sha256:badderived", "sha256:goodderived", false, "")
	if _, err := Rollback(dir, m); err != nil {
		t.Fatalf("Rollback: %v", err)
	}

	// 2. Restart into good deployment; reload manifest from disk.
	reloaded, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	bootcStatusFull(t, "", "sha256:goodderived", "sha256:badderived", false, "")

	// 3. Scheduled rebuild runs (timer/uupd): upgrade sees badBase, apply must hold.
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:badbase\n")
	if _, _, err := UpgradeBase(dir, reloaded); err != nil {
		t.Fatalf("UpgradeBase on unchanged badBase: %v", err)
	}
	plan, err := ApplyPlan(dir, reloaded)
	if err != nil {
		t.Fatalf("ApplyPlan after scheduled rebuild: %v", err)
	}
	if !plan.Held {
		t.Fatalf("scheduled rebuild was not held: %+v", plan)
	}

	// 4. Operator pins back via `rebase --previous`; rebuild produces goodderived (noop),
	// and hold stays so next timer `upgrade` cannot walk back onto badBase.
	prev := manifest.LoadBasePrevious(dir)
	if prev != goodBase {
		t.Fatalf("base.previous = %q, want %q", prev, goodBase)
	}
	if _, err := RebaseBase(dir, reloaded, prev); err != nil {
		t.Fatalf("RebaseBase(--previous): %v", err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:goodderived\n")
	plan, err = ApplyPlan(dir, reloaded)
	if err != nil {
		t.Fatalf("ApplyPlan after rebase --previous: %v", err)
	}
	if !plan.Noop || plan.ClearHold {
		t.Fatalf("expected Noop=true and ClearHold=false while protecting against badBase, got %+v", plan)
	}
	if _, _, err := UpgradeBase(dir, reloaded); err == nil {
		t.Fatal("UpgradeBase walked back onto held badBase")
	}

	// 5. Upstream publishes fixedBase: upgrade moves pin, apply switches and clears hold.
	putOnPath(t, "skopeo", "#!/bin/sh\necho sha256:fixedbase\n")
	if _, updated, err := UpgradeBase(dir, reloaded); err != nil || updated != fixedBase {
		t.Fatalf("UpgradeBase to fixedBase: updated=%q, err=%v", updated, err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:fixedderived\n")
	plan, err = ApplyPlan(dir, reloaded)
	if err != nil {
		t.Fatalf("ApplyPlan on fixed build: %v", err)
	}
	if plan.Held || plan.Noop || plan.ClearHold {
		t.Fatalf("expected plain switch, got %+v", plan)
	}
	if h, _ := manifest.LoadHold(dir); h != nil {
		t.Fatalf("UpgradeBase to a different base should lift the hold, still have %+v", h)
	}
}

func TestReconcileExecutableOwnership(t *testing.T) {
	setupDir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:abc"); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	type meta struct {
		uid  uint32
		mode os.FileMode
	}
	makeCheck := func(entries map[string]meta) func(string) error {
		return func(exe string) error {
			return factory.CheckExecutableWith(exe, func(path string) (uint32, os.FileMode, error) {
				e, ok := entries[path]
				if !ok {
					return 0, 0, os.ErrNotExist
				}
				return e.uid, e.mode, nil
			})
		}
	}

	t.Run("refuses untrusted executable and leaves existing units unchanged", func(t *testing.T) {
		cases := []struct {
			name    string
			exe     string
			entries map[string]meta
		}{
			{
				name: "executable not owned by root",
				exe:  "/home/alice/Downloads/remora",
				entries: map[string]meta{
					"/":                            {0, os.ModeDir | 0o755},
					"/home":                        {0, os.ModeDir | 0o755},
					"/home/alice":                  {1000, os.ModeDir | 0o755},
					"/home/alice/Downloads":        {1000, os.ModeDir | 0o755},
					"/home/alice/Downloads/remora": {1000, 0o755},
				},
			},
			{
				name: "executable writable by others",
				exe:  "/usr/local/bin/remora",
				entries: map[string]meta{
					"/":                     {0, os.ModeDir | 0o755},
					"/usr":                  {0, os.ModeDir | 0o755},
					"/usr/local":            {0, os.ModeDir | 0o755},
					"/usr/local/bin":        {0, os.ModeDir | 0o755},
					"/usr/local/bin/remora": {0, 0o757},
				},
			},
			{
				name: "root-owned directory inside non-root home",
				exe:  "/home/alice/rootdir/remora",
				entries: map[string]meta{
					"/":                          {0, os.ModeDir | 0o755},
					"/home":                      {0, os.ModeDir | 0o755},
					"/home/alice":                {1000, os.ModeDir | 0o755},
					"/home/alice/rootdir":        {0, os.ModeDir | 0o755},
					"/home/alice/rootdir/remora": {0, 0o755},
				},
			},
			{
				name: "ancestor directory writable by others",
				exe:  "/tmp/remora-bin/remora",
				entries: map[string]meta{
					"/":                      {0, os.ModeDir | 0o755},
					"/tmp":                   {0, os.ModeDir | os.ModeSticky | 0o777},
					"/tmp/remora-bin":        {0, os.ModeDir | 0o755},
					"/tmp/remora-bin/remora": {0, 0o755},
				},
			},
		}

		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				dir := setupDir(t)
				root := t.TempDir()
				quadletPath := filepath.Join(root, factory.QuadletPath)
				timerPath := filepath.Join(root, factory.TimerPath)
				for p, content := range map[string]string{
					quadletPath: "original-quadlet\n",
					timerPath:   "original-timer\n",
				} {
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}

				reloaded := false
				m := &manifest.Manifest{PackageManager: "dnf", Image: "localhost/remora:updated"}
				err := Reconcile(dir, m, false, true, root, c.exe, makeCheck(c.entries), func() error {
					reloaded = true
					return nil
				})
				if err == nil {
					t.Fatalf("Reconcile(%q) = nil, want error", c.exe)
				}
				if !strings.Contains(err.Error(), c.exe) || !strings.Contains(err.Error(), "sudo install -m 0755 remora /usr/local/bin/remora") {
					t.Errorf("error %q missing executable path or install command", err.Error())
				}
				if reloaded {
					t.Error("reload must not run on refusal")
				}
				if got, err := os.ReadFile(quadletPath); err != nil || string(got) != "original-quadlet\n" {
					t.Errorf("quadlet changed on refusal: %q, err=%v", got, err)
				}
				if got, err := os.ReadFile(timerPath); err != nil || string(got) != "original-timer\n" {
					t.Errorf("timer changed on refusal: %q, err=%v", got, err)
				}
			})
		}
	})

	t.Run("accepts root:staff 2775 directory on path", func(t *testing.T) {
		dir := setupDir(t)
		root := t.TempDir()
		m := &manifest.Manifest{PackageManager: "dnf", Image: "localhost/remora:latest"}
		check := makeCheck(map[string]meta{
			"/":                     {0, os.ModeDir | 0o755},
			"/usr":                  {0, os.ModeDir | 0o755},
			"/usr/local":            {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin":        {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin/remora": {0, 0o755},
		})
		reloaded := false
		if err := Reconcile(dir, m, false, true, root, "/usr/local/bin/remora", check, func() error {
			reloaded = true
			return nil
		}); err != nil {
			t.Fatalf("Reconcile with root:staff 2775 dir failed: %v", err)
		}
		if !reloaded {
			t.Error("expected reload after writing units")
		}
		got, err := os.ReadFile(filepath.Join(root, factory.QuadletPath))
		if err != nil {
			t.Fatal(err)
		}
		if want := factory.Quadlet(m, dir, "/usr/local/bin/remora"); string(got) != want {
			t.Errorf("quadlet mismatch:\n got %q\nwant %q", got, want)
		}
	})

	t.Run("isolated dir without installed units leaves unprivileged generate working", func(t *testing.T) {
		dir := setupDir(t)
		root := t.TempDir()
		m := &manifest.Manifest{PackageManager: "dnf"}
		check := makeCheck(map[string]meta{
			"/":                  {0, os.ModeDir | 0o755},
			"/home":              {0, os.ModeDir | 0o755},
			"/home/alice":        {1000, os.ModeDir | 0o755},
			"/home/alice/remora": {1000, 0o755},
		})
		if err := Reconcile(dir, m, false, false, root, "/home/alice/remora", check, func() error {
			t.Fatal("reload must not run when no units are installed")
			return nil
		}); err != nil {
			t.Fatalf("Reconcile with isolated dir and no units = %v, want nil", err)
		}
		if _, err := os.Stat(filepath.Join(root, factory.QuadletPath)); !os.IsNotExist(err) {
			t.Errorf("quadlet should not be created: %v", err)
		}
	})
}

func TestReconcileErrorsNameFailingPhase(t *testing.T) {
	t.Run("resolving base image", func(t *testing.T) {
		t.Setenv("PATH", "/nonexistent-dir")
		err := Reconcile(t.TempDir(), &manifest.Manifest{}, false, false, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "resolving base image") {
			t.Fatalf("err = %v, want resolving base image phase", err)
		}
	})

	t.Run("detecting package manager", func(t *testing.T) {
		putOnPath(t, "podman", "#!/bin/sh\nexit 1\n")
		m := &manifest.Manifest{Base: "docker.io/library/debian@sha256:abc"}
		err := Reconcile(t.TempDir(), m, false, false, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "detecting package manager") {
			t.Fatalf("err = %v, want detecting package manager phase", err)
		}
	})

	t.Run("generating build context", func(t *testing.T) {
		dir := t.TempDir()
		// A pre-existing file at build_files prevents MkdirAll from creating the context dir.
		if err := os.WriteFile(filepath.Join(dir, "build_files"), []byte("not a dir"), 0o644); err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{
			Base:           "docker.io/library/debian@sha256:abc",
			PackageManager: "apt",
		}
		err := Reconcile(dir, m, false, false, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "generating build context") {
			t.Fatalf("err = %v, want generating build context phase", err)
		}
	})

	t.Run("reconciling systemd units", func(t *testing.T) {
		dir := t.TempDir()
		root := t.TempDir()
		m := &manifest.Manifest{
			Base:           "docker.io/library/debian@sha256:abc",
			PackageManager: "apt",
		}
		err := Reconcile(dir, m, false, true, root, "/usr/bin/remora", func(string) error { return nil }, func() error {
			return errors.New("boom")
		})
		if err == nil || !strings.Contains(err.Error(), "reconciling systemd units") {
			t.Fatalf("err = %v, want reconciling systemd units phase", err)
		}
	})
}

func TestUpgradeAndRebaseErrorsNameFailingPhase(t *testing.T) {
	putOnPath(t, "skopeo", "#!/bin/sh\nexit 1\n")
	dir := t.TempDir()
	const pin = "quay.io/fedora/fedora-bootc@sha256:old"
	if err := manifest.SaveBase(dir, pin); err != nil {
		t.Fatal(err)
	}
	if _, _, err := UpgradeBase(dir, &manifest.Manifest{}); err == nil || !strings.Contains(err.Error(), "checking latest base digest") {
		t.Fatalf("UpgradeBase err = %v, want checking latest base digest phase", err)
	}
	if _, err := RebaseBase(dir, &manifest.Manifest{}, "docker.io/library/debian:13"); err == nil || !strings.Contains(err.Error(), "pinning rebase target") {
		t.Fatalf("RebaseBase err = %v, want pinning rebase target phase", err)
	}
}

func TestApplyPlanErrorNamesFailingPhase(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:built\n")
	putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
	if _, err := ApplyPlan(t.TempDir(), &manifest.Manifest{}); err == nil || !strings.Contains(err.Error(), "inspecting bootc deployment") {
		t.Fatalf("ApplyPlan err = %v, want inspecting bootc deployment phase", err)
	}
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(orig) })
	return &buf
}

func TestBuildplanFailuresEmitSlogErrorCategories(t *testing.T) {
	t.Run("reconcile base resolve failure", func(t *testing.T) {
		t.Setenv("PATH", "/nonexistent-dir")
		buf := captureSlog(t)
		_ = Reconcile(t.TempDir(), &manifest.Manifest{}, false, false, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		out := buf.String()
		if !strings.Contains(out, "phase=reconcile") || !strings.Contains(out, "error_category=base_resolve_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("reconcile pm detect failure", func(t *testing.T) {
		putOnPath(t, "podman", "#!/bin/sh\nexit 1\n")
		buf := captureSlog(t)
		m := &manifest.Manifest{Base: "docker.io/library/debian@sha256:abc"}
		_ = Reconcile(t.TempDir(), m, false, false, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		out := buf.String()
		if !strings.Contains(out, "phase=pm.resolve") || !strings.Contains(out, "error_category=pm_detect_error") ||
			!strings.Contains(out, "phase=reconcile") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("reconcile context generate failure", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "build_files"), []byte("not a dir"), 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		m := &manifest.Manifest{Base: "docker.io/library/debian@sha256:abc", PackageManager: "apt"}
		_ = Reconcile(dir, m, false, false, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		out := buf.String()
		if !strings.Contains(out, "phase=reconcile") || !strings.Contains(out, "error_category=context_generate_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("reconcile units failure", func(t *testing.T) {
		buf := captureSlog(t)
		m := &manifest.Manifest{Base: "docker.io/library/debian@sha256:abc", PackageManager: "apt"}
		_ = Reconcile(t.TempDir(), m, false, true, t.TempDir(), "/usr/bin/remora", func(string) error { return nil }, func() error {
			return errors.New("boom")
		})
		out := buf.String()
		if !strings.Contains(out, "phase=reconcile") || !strings.Contains(out, "error_category=systemd_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("upgrade and rebase registry failure", func(t *testing.T) {
		putOnPath(t, "skopeo", "#!/bin/sh\nexit 1\n")
		dir := t.TempDir()
		if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:old"); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		_, _, _ = UpgradeBase(dir, &manifest.Manifest{})
		if !strings.Contains(buf.String(), "phase=base.upgrade") || !strings.Contains(buf.String(), "error_category=registry_error") {
			t.Errorf("UpgradeBase slog output = %q", buf.String())
		}
		buf.Reset()
		_, _ = RebaseBase(dir, &manifest.Manifest{}, "docker.io/library/debian:13")
		if !strings.Contains(buf.String(), "phase=base.rebase") || !strings.Contains(buf.String(), "error_category=registry_error") {
			t.Errorf("RebaseBase slog output = %q", buf.String())
		}
	})

	t.Run("apply plan image missing and bootc error", func(t *testing.T) {
		putOnPath(t, "podman", "#!/bin/sh\nexit 125\n")
		buf := captureSlog(t)
		_, _ = ApplyPlan(t.TempDir(), &manifest.Manifest{})
		if !strings.Contains(buf.String(), "phase=apply.plan") || !strings.Contains(buf.String(), "error_category=image_missing") {
			t.Errorf("ApplyPlan missing image slog output = %q", buf.String())
		}

		putOnPath(t, "podman", "#!/bin/sh\necho sha256:built\n")
		putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
		buf.Reset()
		_, _ = ApplyPlan(t.TempDir(), &manifest.Manifest{})
		if !strings.Contains(buf.String(), "phase=apply.plan") || !strings.Contains(buf.String(), "error_category=bootc_error") {
			t.Errorf("ApplyPlan bootc failure slog output = %q", buf.String())
		}
	})
}

// A rebuild can rewrite only the manifest of an image, so one image ID gets a
// second digest. This podman reports sha256:new and still records sha256:old.
const rewrittenManifest = "#!/bin/sh\ncase \"$*\" in\n" +
	"*RepoDigests*) echo sha256:new localhost/remora@sha256:new localhost/remora@sha256:old ;;\n" +
	"*) echo sha256:new ;;\nesac\n"

func TestApplyPlanRecognisesEveryDigestOfTheLocalImage(t *testing.T) {
	cases := []struct {
		name, staged, booted, ref string
		noop                      bool
	}{
		{"booted under an older digest", "", "sha256:old", "sha256:old", true},
		{"staged under an older digest", "sha256:old", "sha256:other", "sha256:old", true},
		{"different image booted", "", "sha256:other", "sha256:new", false},
		{"different image staged", "sha256:other", "sha256:old", "sha256:new", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			putOnPath(t, "podman", rewrittenManifest)
			bootcStatus(t, c.staged, c.booted)
			m := &manifest.Manifest{}
			plan, err := ApplyPlan(t.TempDir(), m)
			if err != nil {
				t.Fatal(err)
			}
			if want := m.ImageTag() + "@" + c.ref; plan.Noop != c.noop || plan.Ref != want {
				t.Errorf("plan = %+v, want Noop = %v, Ref = %s", plan, c.noop, want)
			}
		})
	}
}

// An unreadable digest list leaves the single digest to compare.
func TestApplyPlanWithoutDigestListComparesOneDigest(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\ncase \"$*\" in *RepoDigests*) exit 1 ;; *) echo sha256:new ;; esac\n")
	for booted, noop := range map[string]bool{"sha256:new": true, "sha256:old": false} {
		bootcStatus(t, "", booted)
		plan, err := ApplyPlan(t.TempDir(), &manifest.Manifest{})
		if err != nil {
			t.Fatal(err)
		}
		if plan.Noop != noop {
			t.Errorf("booted %s: Noop = %v, want %v", booted, plan.Noop, noop)
		}
	}
}

// A rejected image must not come back under a rewritten manifest.
func TestApplyPlanHoldsAlternateDigest(t *testing.T) {
	dir := t.TempDir()
	if err := manifest.SaveHold(dir, manifest.HoldRecord{DerivedDigest: "sha256:old"}); err != nil {
		t.Fatal(err)
	}
	putOnPath(t, "podman", rewrittenManifest)
	bootcStatus(t, "", "sha256:good")
	plan, err := ApplyPlan(dir, &manifest.Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Held {
		t.Errorf("expected Held=true for an alternate digest of the rejected image, got %+v", plan)
	}
}

func TestRollbackRecognisesEveryDigestOfTheLocalImage(t *testing.T) {
	cases := []struct {
		name, staged, booted, rollback, rejected string
		run                                      bool
	}{
		{"already rolled back", "", "sha256:good", "sha256:old", "sha256:old", false},
		{"local build staged", "sha256:old", "sha256:booted", "sha256:good", "sha256:old", true},
		{"booted and staged both the local image", "sha256:old", "sha256:new", "sha256:good", "sha256:new", true},
		{"other image in the rollback slot", "", "sha256:booted", "sha256:good", "sha256:booted", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			putOnPath(t, "podman", rewrittenManifest)
			bootcStatusFull(t, c.staged, c.booted, c.rollback, false, "")
			res, err := Rollback(dir, &manifest.Manifest{})
			if err != nil {
				t.Fatal(err)
			}
			if res.Record.DerivedDigest != c.rejected || res.ExecutedBootcRollback != c.run {
				t.Errorf("result = %+v, want rejected %s, bootc rollback = %v", res, c.rejected, c.run)
			}
		})
	}
}

func TestHiddenRepos(t *testing.T) {
	dir := t.TempDir()
	if got := hiddenRepos(dir, &manifest.Manifest{}); got != "" {
		t.Errorf("plain manifest: %q", got)
	}
	if got := hiddenRepos(dir, &manifest.Manifest{ExtraRun: []string{"true"}}); got != "extra_run" {
		t.Errorf("extra_run: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "system_files/etc/yum.repos.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := hiddenRepos(dir, &manifest.Manifest{}); got != "system_files/etc/yum.repos.d" {
		t.Errorf("repo file: %q", got)
	}
}
