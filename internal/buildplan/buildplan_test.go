package buildplan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		{"package manager has no resolver", &manifest.Manifest{Packages: []string{"htop"}}, "apt"},
		// dnf with no reachable podman/base: Available() fails, so this
		// falls back too rather than failing the build.
		{"resolver unavailable", &manifest.Manifest{Packages: []string{"htop"}}, "dnf"},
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
	reloads := 0
	installUnits := true
	reconcile := func() {
		t.Helper()
		if err := Reconcile(dir, m, false, installUnits, root, "/usr/bin/remora", func() error {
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
	if plan.Held || plan.Noop || !plan.ClearHold {
		t.Errorf("expected switch with ClearHold=true, got %+v", plan)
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
	if !res.ExecutedBootcRollback || res.Record.DerivedDigest != "sha256:badderived" {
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
	if plan.Held || plan.Noop || !plan.ClearHold {
		t.Fatalf("expected switch with ClearHold=true, got %+v", plan)
	}
}
