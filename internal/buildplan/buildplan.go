// Package buildplan reconciles a manifest into remora's generated state.
//
// It owns the policy that connects a manifest to a pinned base image, the
// package manager of that image, an optional resolved package lockfile, and
// the runtime units that build the desired local image on its desired
// schedule. Keeping that policy here prevents the CLI transport from becoming
// the build state machine.
package buildplan

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tuna-os/remora/internal/bootc"
	"github.com/tuna-os/remora/internal/factory"
	"github.com/tuna-os/remora/internal/host"
	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/registry"
	"github.com/tuna-os/remora/internal/resolve"
)

func logPhaseError(phase, category string, start time.Time, err error, attrs ...any) {
	args := []any{
		"phase", phase,
		"error_category", category,
		"duration_ms", time.Since(start).Milliseconds(),
		"err", err,
	}
	args = append(args, attrs...)
	slog.Debug("buildplan phase failed", args...)
}

// ResolveBase returns the digest-pinned base that remora should build from.
func ResolveBase(dir string, m *manifest.Manifest) (string, error) {
	start := time.Now()
	want := m.Base
	if pinned := manifest.LoadBase(dir); pinned != "" {
		name, _, _ := registry.SplitDigest(pinned)
		if want == "" || name == want || pinned == want {
			slog.Debug("resolved base image",
				"phase", "base.resolve",
				"source", "pin",
				"base", pinned,
				"duration_ms", time.Since(start).Milliseconds(),
			)
			return pinned, nil
		}
	}
	if want == "" {
		ref, digest, err := bootc.BootedImageDigest()
		if err != nil {
			logPhaseError("base.resolve", "base_resolve_error", start, err)
			return "", fmt.Errorf("resolving booted base image: %w", err)
		}
		if digest != "" {
			ref += "@" + digest
		}
		if err := manifest.SaveBase(dir, ref); err != nil {
			logPhaseError("base.resolve", "state_write_error", start, err)
			return "", err
		}
		slog.Debug("resolved base image",
			"phase", "base.resolve",
			"source", "booted",
			"base", ref,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return ref, nil
	}
	pinned, err := registry.PinBase(want)
	if err != nil {
		fmt.Fprintf(os.Stderr, "remora: could not pin %s to a digest (%v); building from the unpinned ref\n", want, err)
		slog.Debug("base pinning failed; falling back to unpinned ref",
			"phase", "base.resolve",
			"base", want,
			"error_category", "registry_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return want, nil
	}
	if err := manifest.SaveBase(dir, pinned); err != nil {
		logPhaseError("base.resolve", "state_write_error", start, err)
		return "", err
	}
	slog.Debug("resolved base image",
		"phase", "base.resolve",
		"source", "registry",
		"base", pinned,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return pinned, nil
}

// UpgradeBase moves the base pin to the digest the registry currently serves
// for the pinned image name. It returns the previous pin and the new one; the
// pin file is rewritten only when they differ, so an up-to-date base leaves
// base.previous naming the last distinct base. A digest in base: is the user's
// own pin, so the registry is not asked for a newer one. If a rollback hold is
// active, an unreadable hold fails closed and a held base digest is not
// re-entered.
func UpgradeBase(dir string, m *manifest.Manifest) (old, updated string, err error) {
	start := time.Now()
	hold, err := manifest.LoadHold(dir)
	if err != nil {
		return "", "", fmt.Errorf("reading rollback hold: %w (run `remora rollback --clear` to clear malformed hold state)", err)
	}
	old, err = ResolveBase(dir, m)
	if err != nil {
		logPhaseError("base.upgrade", "base_resolve_error", start, err)
		return "", "", fmt.Errorf("resolving current base: %w", err)
	}
	updated = old
	if _, _, explicit := registry.SplitDigest(m.Base); !explicit {
		name, _, _ := registry.SplitDigest(old)
		digest, err := registry.LatestDigest(name)
		if err != nil {
			logPhaseError("base.upgrade", "registry_error", start, err, "image", name)
			return "", "", fmt.Errorf("checking latest base digest: %w", err)
		}
		updated = name + "@" + digest
	}
	if hold != nil && hold.Base != "" && updated != hold.Base {
		// The base has moved off the rejected one: lift the hold.
		if _, err := manifest.ClearHold(dir); err != nil {
			return "", "", fmt.Errorf("clearing rollback hold: %w", err)
		}
		hold = nil
	}
	if updated != old {
		if hold != nil && hold.Base != "" && updated == hold.Base {
			return "", "", fmt.Errorf("base %s is held by an active rollback (run `remora rollback --clear` to lift)", updated)
		}
		if err := manifest.SaveBase(dir, updated); err != nil {
			logPhaseError("base.upgrade", "state_write_error", start, err)
			return "", "", fmt.Errorf("updating base pin: %w", err)
		}
	}
	slog.Debug("checked base upgrade",
		"phase", "base.upgrade",
		"changed", updated != old,
		"old", old,
		"updated", updated,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return old, updated, nil
}

// RebaseBase points the manifest at imageRef and pins it. A ref without a
// digest is resolved from the registry first, and nothing is written when
// that fails. The manifest records the image name, never the digest, so a
// later upgrade can move the pin; the pin file records the digest.
func RebaseBase(dir string, m *manifest.Manifest, imageRef string) (string, error) {
	start := time.Now()
	pinned, err := registry.PinBase(imageRef)
	if err != nil {
		logPhaseError("base.rebase", "registry_error", start, err, "image", imageRef)
		return "", fmt.Errorf("pinning rebase target %s: %w", imageRef, err)
	}
	m.Base, _, _ = registry.SplitDigest(pinned)
	if err := m.Save(dir); err != nil {
		logPhaseError("base.rebase", "manifest_write_error", start, err)
		return "", fmt.Errorf("saving manifest for rebase: %w", err)
	}
	if err := manifest.SaveBase(dir, pinned); err != nil {
		logPhaseError("base.rebase", "state_write_error", start, err)
		return "", fmt.Errorf("saving base pin for rebase: %w", err)
	}
	slog.Debug("rebased base image",
		"phase", "base.rebase",
		"base", m.Base,
		"pinned", pinned,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return pinned, nil
}

// ApplyDecision describes what `remora apply` should do with the locally built
// image.
type ApplyDecision struct {
	Ref        string
	Noop       bool
	Held       bool
	HoldReason string
	ClearHold  bool
}

// localDigests returns the digests that name the local image tag, whose
// .Digest is digest. digest comes first, and is all there is when podman's list
// cannot be read.
func localDigests(tag, digest string) []string {
	all, err := registry.LocalDigests(tag)
	if err != nil {
		slog.Debug("could not list local image digests",
			"phase", "registry.local",
			"tag", tag,
			"err", err,
		)
	}
	return append([]string{digest}, all...)
}

// ApplyPlan decides what `remora apply` switches to. ref is the locally built
// image pinned to its digest (tag@sha256:...), never a bare tag: bootc must
// see a distinct target when new content lands under an unchanged tag.
//
// It skips switching when the staged or booted deployment has any digest of the
// local image (Noop, and ref then carries that digest), or when an active rollback hold or queued bootc rollback
// rejects the build (Held). Unreadable or malformed hold state fails closed.
func ApplyPlan(dir string, m *manifest.Manifest) (ApplyDecision, error) {
	start := time.Now()
	tag := m.ImageTag()
	digest, err := registry.LocalDigest(tag)
	if err != nil {
		logPhaseError("apply.plan", "registry_error", start, err, "tag", tag)
		return ApplyDecision{}, fmt.Errorf("checking local image %s: %w", tag, err)
	}
	if digest == "" {
		err = fmt.Errorf("no local image %s — run `remora build` first", tag)
		logPhaseError("apply.plan", "image_missing", start, err, "tag", tag)
		return ApplyDecision{}, err
	}
	digests := localDigests(tag, digest)

	hold, err := manifest.LoadHold(dir)
	if err != nil {
		logPhaseError("apply.plan", "hold_error", start, err, "tag", tag)
		return ApplyDecision{}, fmt.Errorf("reading rollback hold: %w (run `remora rollback --clear` to clear malformed hold state)", err)
	}

	status, err := bootc.GetStatus()
	if err != nil {
		logPhaseError("apply.plan", "bootc_error", start, err, "tag", tag)
		return ApplyDecision{}, fmt.Errorf("inspecting bootc deployment: %w", err)
	}
	current := status.StagedOrBootedDigest()
	if current != "" && slices.Contains(digests, current) {
		digest = current
	}
	ref := tag + "@" + digest
	if status.RollbackQueued {
		return ApplyDecision{
			Ref:        ref,
			Held:       true,
			HoldReason: "a bootc rollback is already queued for the next boot",
		}, nil
	}

	var currentBase, currentInputs string
	if hold != nil {
		currentBase = manifest.LoadBase(dir)
		currentInputs, err = manifest.InputsDigest(dir, m)
		if err != nil {
			return ApplyDecision{}, fmt.Errorf("hashing build inputs: %w", err)
		}
		candidate := digest
		if slices.Contains(digests, hold.DerivedDigest) {
			candidate = hold.DerivedDigest
		}
		if matched, reason := hold.Matches(candidate, currentBase, currentInputs); matched {
			return ApplyDecision{
				Ref:        ref,
				Held:       true,
				HoldReason: reason,
			}, nil
		}
	}

	noop := current != "" && current == digest
	clearHold := false
	if hold != nil {
		if !noop && hold.Base == "" {
			// Switching to a distinct, non-rejected build overtakes a hold
			// that protects no base pin. A hold with a base stays until the
			// registry serves a different base (see UpgradeBase), so a
			// switch alone cannot let `upgrade` re-pin the rejected base.
			clearHold = true
		} else if noop && hold.Base != "" && currentBase == hold.Base && hold.ManifestDigest != "" && currentInputs != hold.ManifestDigest {
			// Manifest inputs changed on the same base and matched the already-booted deployment.
			clearHold = true
		}
	}
	slog.Debug("evaluated apply plan",
		"phase", "apply.plan",
		"tag", tag,
		"noop", noop,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return ApplyDecision{
		Ref:       ref,
		Noop:      noop,
		ClearHold: clearHold,
	}, nil
}

// RollbackResult describes the hold recorded and bootc action taken by Rollback.
type RollbackResult struct {
	Record                manifest.HoldRecord
	ExecutedBootcRollback bool
	RollbackQueued        bool
}

// Rollback records a persistent hold against the rejected build identity and
// invokes `bootc rollback` when needed. The hold is written before mutating
// bootc state and restored if `bootc rollback` fails.
func Rollback(dir string, m *manifest.Manifest) (RollbackResult, error) {
	existing, err := manifest.LoadHold(dir)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("existing rollback hold is malformed: %w (run `remora rollback --clear` to clear it first)", err)
	}

	status, err := bootc.GetStatus()
	if err != nil {
		return RollbackResult{}, err
	}
	localDigest, _ := registry.LocalDigest(m.ImageTag())

	rejectedDigest, runBootcRollback, err := planRollbackTarget(status, localDigests(m.ImageTag(), localDigest)...)
	if err != nil {
		return RollbackResult{}, err
	}
	if existing != nil && runBootcRollback {
		return RollbackResult{}, fmt.Errorf("a rollback hold already exists for %s and no rollback is queued; refusing to roll back onto it (run `remora rollback --clear` to lift the hold first)", existing.DerivedDigest)
	}

	inputsDigest, err := manifest.InputsDigest(dir, m)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("hashing build inputs: %w", err)
	}

	prevBytes, err := manifest.ReadHoldBytes(dir)
	if err != nil {
		return RollbackResult{}, err
	}

	rec := manifest.HoldRecord{
		Format:         manifest.HoldFormat,
		DerivedDigest:  rejectedDigest,
		Base:           manifest.LoadBase(dir),
		ManifestDigest: inputsDigest,
	}
	if err := manifest.SaveHold(dir, rec); err != nil {
		return RollbackResult{}, err
	}
	// Reload so Created matches what was written.
	if saved, err := manifest.LoadHold(dir); err == nil && saved != nil {
		rec = *saved
	}

	if runBootcRollback {
		if err := bootc.BootcRollback(); err != nil {
			err = fmt.Errorf("bootc rollback: %w", err)
			if restoreErr := restoreHold(dir, existing != nil, prevBytes); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("restoring rollback hold (check %s): %w", manifest.HoldPath(dir), restoreErr))
			}
			return RollbackResult{}, err
		}
	}

	return RollbackResult{
		Record:                rec,
		ExecutedBootcRollback: runBootcRollback,
		RollbackQueued:        status.RollbackQueued || runBootcRollback,
	}, nil
}

// planRollbackTarget picks the digest to reject. local holds the digests of the
// local build, its primary one first; a deployment with any of them is that
// build.
func planRollbackTarget(status bootc.Status, local ...string) (rejectedDigest string, runBootcRollback bool, err error) {
	isLocal := func(d *bootc.Deployment) bool {
		return d != nil && d.ImageDigest != "" && slices.Contains(local, d.ImageDigest)
	}
	hasLocal := len(local) > 0 && local[0] != ""
	switch {
	case status.RollbackQueued:
		if status.Booted != nil && status.Booted.ImageDigest != "" {
			return status.Booted.ImageDigest, false, nil
		}
		if hasLocal {
			return local[0], false, nil
		}
		return "", false, fmt.Errorf("bootc rollback is queued, but no rejected image digest could be determined")
	case status.Staged == nil && status.Booted != nil && status.Rollback != nil &&
		!isLocal(status.Booted) && isLocal(status.Rollback):
		// Already rolled back and rebooted onto the good deployment; the
		// rejected local build now sits in bootc's rollback slot.
		return status.Rollback.ImageDigest, false, nil
	case status.Rollback == nil:
		return "", false, fmt.Errorf("no rollback deployment available in bootc status")
	case isLocal(status.Staged) && !isLocal(status.Booted):
		return status.Staged.ImageDigest, true, nil
	case status.Booted != nil && status.Booted.ImageDigest != "":
		return status.Booted.ImageDigest, true, nil
	default:
		return "", false, fmt.Errorf("could not determine rejected image digest from bootc status")
	}
}

func restoreHold(dir string, hadPrevious bool, prevBytes []byte) error {
	if hadPrevious {
		return manifest.WriteHoldBytes(dir, prevBytes)
	}
	_, err := manifest.ClearHold(dir)
	return err
}

// ResolvePM selects the package manager belonging to the selected base image.
func ResolvePM(m *manifest.Manifest, base string) (string, error) {
	start := time.Now()
	if m.PackageManager != "" {
		slog.Debug("resolved package manager",
			"phase", "pm.resolve",
			"pm", m.PackageManager,
			"source", "manifest",
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return m.PackageManager, nil
	}
	if m.Base == "" {
		pm, err := host.DetectPM()
		if err != nil {
			logPhaseError("pm.resolve", "pm_detect_error", start, err, "source", "host")
			return "", fmt.Errorf("detecting host package manager: %w", err)
		}
		slog.Debug("resolved package manager",
			"phase", "pm.resolve",
			"pm", pm,
			"source", "host",
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return pm, nil
	}
	pm, err := host.DetectPMInImage(base)
	if err != nil {
		logPhaseError("pm.resolve", "pm_detect_error", start, err, "source", "image")
		return "", fmt.Errorf("%w; set package_manager in remora.yaml", err)
	}
	slog.Debug("resolved package manager",
		"phase", "pm.resolve",
		"pm", pm,
		"source", "image",
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return pm, nil
}

// Reconcile resolves the build inputs and rewrites the complete generated
// state: build context, quadlet, and timer. installUnits creates runtime units
// during initialization; later reconciliations update installed units that
// build from dir, and leave the units of another state directory alone. The
// default state directory always restores missing units on a managed host.
// checkExe validates the executable path recorded in the quadlet before any
// unit is written (nil uses factory.CheckExecutable).
func Reconcile(dir string, m *manifest.Manifest, wantLock, installUnits bool, root, exe string, checkExe func(string) error, reload func() error) error {
	start := time.Now()
	base, err := ResolveBase(dir, m)
	if err != nil {
		logPhaseError("reconcile", "base_resolve_error", start, err, "dir", dir)
		return fmt.Errorf("resolving base image: %w", err)
	}
	pm, err := ResolvePM(m, base)
	if err != nil {
		logPhaseError("reconcile", "pm_detect_error", start, err, "dir", dir)
		return fmt.Errorf("detecting package manager: %w", err)
	}
	lock := ""
	if wantLock {
		lock = ResolveLock(dir, m, base, pm)
	} else if err := resolve.Clear(dir); err != nil {
		fmt.Fprintf(os.Stderr, "remora: could not remove a stale %s: %v\n", resolve.LockFile, err)
	}
	if err := factory.WriteContext(dir, m, base, pm, lock); err != nil {
		logPhaseError("reconcile", "context_generate_error", start, err, "dir", dir, "pm", pm)
		return fmt.Errorf("generating build context: %w", err)
	}
	how := "spec list"
	if lock != "" {
		how = "lockfile"
	}
	fmt.Printf("generated %s/Containerfile (base=%s, pm=%s, %d packages, %s)\n",
		dir, base, pm, len(m.Packages), how)
	if installUnits || dir == manifest.DefaultDir {
		err = factory.InstallUnits(m, dir, root, exe, checkExe, reload)
	} else {
		err = factory.UpdateUnits(m, dir, root, exe, checkExe, reload)
	}
	if err != nil {
		logPhaseError("reconcile", "systemd_error", start, err, "dir", dir, "pm", pm)
		return fmt.Errorf("reconciling systemd units: %w", err)
	}
	slog.Debug("reconciled build state",
		"phase", "reconcile",
		"dir", dir,
		"pm", pm,
		"lockfile", lock != "",
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return nil
}

// ResolveLock creates a fresh lockfile or clears stale lock state on fallback.
func ResolveLock(dir string, m *manifest.Manifest, base, pm string) string {
	start := time.Now()
	fallback := func(status, category string, err error, format string, args ...any) string {
		if format != "" {
			fmt.Fprintf(os.Stderr, "remora: "+format+"\n", args...)
		}
		if clearErr := resolve.Clear(dir); clearErr != nil {
			fmt.Fprintf(os.Stderr, "remora: could not remove a stale %s: %v\n", resolve.LockFile, clearErr)
		}
		attrs := []any{
			"phase", "lock.resolve",
			"pm", pm,
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if category != "" {
			attrs = append(attrs, "error_category", category)
		}
		if err != nil {
			attrs = append(attrs, "err", err)
		}
		slog.Debug("skipped lockfile resolution", attrs...)
		return ""
	}

	if len(m.Packages) == 0 || (m.Lockfile != nil && !*m.Lockfile) || m.LockBase || len(m.Remove) > 0 {
		return fallback("disabled", "", nil, "")
	}
	r, ok := resolve.For(pm)
	if !ok {
		return fallback("unsupported", "", nil, "")
	}
	file := resolve.LockFile
	if !r.Available(base) {
		// `lockfile: true` asks for one even where it costs a trial install.
		if pm != "dnf" || m.Lockfile == nil {
			return fallback("unavailable", "", nil, "%s is unavailable in %s; installing from the package list instead", r.Name(), base)
		}
		if why := hiddenRepos(dir, m); why != "" {
			return fallback("unsupported", "", nil, "%s can add repositories that a trial install would not see; installing from the package list instead", why)
		}
		r, file = resolve.DNFTrial{}, resolve.TrialLockFile
		if !r.Available(base) {
			return fallback("unavailable", "", nil, "%s is unavailable in %s; installing from the package list instead", r.Name(), base)
		}
		// The other resolver's lockfile must not sit next to this one.
		if err := resolve.Clear(dir); err != nil {
			return fallback("error", "lock_resolve_error", err, "could not remove a stale lockfile: %v", err)
		}
	}
	if err := r.Resolve(base, dir, m.Packages); err != nil {
		return fallback("error", "lock_resolve_error", err, "%s failed (%v); installing from the package list instead", r.Name(), err)
	}
	slog.Debug("resolved lockfile",
		"phase", "lock.resolve",
		"pm", pm,
		"status", "ok",
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return file
}

// hiddenRepos names the part of the build that may configure repositories
// which a container started from the bare base image does not have, or "".
func hiddenRepos(dir string, m *manifest.Manifest) string {
	if len(m.ExtraRun) > 0 {
		return "extra_run"
	}
	for _, sub := range []string{"etc/yum.repos.d", "etc/dnf"} {
		if _, err := os.Stat(filepath.Join(dir, "system_files", sub)); err == nil {
			return "system_files/" + sub
		}
	}
	return ""
}

// ResolveNixpkgs returns the current nixpkgs rev and the head of nix.branch.
// It writes nothing.
func ResolveNixpkgs(m *manifest.Manifest) (old, updated string, err error) {
	_, _, old, err = resolve.ParseNixpkgsPin(m.Nix.Nixpkgs)
	if err != nil {
		return "", "", err
	}
	updated, err = resolve.LatestNixpkgsRev(m.Nix.Nixpkgs, m.Nix.BranchOrDefault())
	return old, updated, err
}

// SaveNixpkgs rewrites nix.nixpkgs to the same repo at rev and saves the manifest.
func SaveNixpkgs(dir string, m *manifest.Manifest, rev string) error {
	owner, repo, _, err := resolve.ParseNixpkgsPin(m.Nix.Nixpkgs)
	if err != nil {
		return err
	}
	m.Nix.Nixpkgs = "github:" + owner + "/" + repo + "/" + rev
	return m.Save(dir)
}

// NixInputUpdate is one extra flake input that moved (or not) on upgrade.
type NixInputUpdate struct {
	Name, Old, New string
}

// ResolveNixInputs resolves the branch head of every input that names a
// branch, in name order. Inputs without a branch are left alone. It writes nothing.
func ResolveNixInputs(m *manifest.Manifest) ([]NixInputUpdate, error) {
	names := make([]string, 0, len(m.Nix.Inputs))
	for name, in := range m.Nix.Inputs {
		if in.Branch != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var out []NixInputUpdate
	for _, name := range names {
		in := m.Nix.Inputs[name]
		_, _, old, err := resolve.ParseNixpkgsPin(in.URL)
		if err != nil {
			return nil, fmt.Errorf("nix input %s: %w", name, err)
		}
		updated, err := resolve.LatestNixpkgsRev(in.URL, in.Branch)
		if err != nil {
			return nil, fmt.Errorf("nix input %s: %w", name, err)
		}
		out = append(out, NixInputUpdate{name, old, updated})
	}
	return out, nil
}

// SaveNixInputs rewrites each changed input's pin to the same repo at its new
// rev and saves the manifest once.
func SaveNixInputs(dir string, m *manifest.Manifest, ups []NixInputUpdate) error {
	for _, u := range ups {
		in := m.Nix.Inputs[u.Name]
		owner, repo, _, err := resolve.ParseNixpkgsPin(in.URL)
		if err != nil {
			return err
		}
		in.URL = "github:" + owner + "/" + repo + "/" + u.New
		m.Nix.Inputs[u.Name] = in
	}
	return m.Save(dir)
}

// Layered reports whether the next boot is remora's local image: the staged
// deployment if there is one, otherwise the booted one. The bootc wrapper
// asks this before it turns `bootc upgrade` into `remora upgrade`.
func Layered(status bootc.Status, tag string) bool {
	d := status.Staged
	if d == nil {
		d = status.Booted
	}
	if d == nil || d.Transport != "containers-storage" {
		return false
	}
	ref, _, _ := strings.Cut(d.Image, "@")
	return ref == tag
}
