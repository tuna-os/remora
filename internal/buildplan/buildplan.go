// Package buildplan reconciles a manifest into remora's generated state.
//
// It owns the policy that connects a manifest to a pinned base image, the
// package manager of that image, an optional resolved package lockfile, and
// the runtime units that build the desired local image on its desired
// schedule. Keeping that policy here prevents the CLI transport from becoming
// the build state machine.
package buildplan

import (
	"fmt"
	"os"

	"github.com/tuna-os/remora/internal/bootc"
	"github.com/tuna-os/remora/internal/factory"
	"github.com/tuna-os/remora/internal/host"
	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/registry"
	"github.com/tuna-os/remora/internal/resolve"
)

// ResolveBase returns the digest-pinned base that remora should build from.
func ResolveBase(dir string, m *manifest.Manifest) (string, error) {
	want := m.Base
	if pinned := manifest.LoadBase(dir); pinned != "" {
		name, _, _ := registry.SplitDigest(pinned)
		if want == "" || name == want || pinned == want {
			return pinned, nil
		}
	}
	if want == "" {
		ref, digest, err := bootc.BootedImageDigest()
		if err != nil {
			return "", err
		}
		if digest != "" {
			ref += "@" + digest
		}
		if err := manifest.SaveBase(dir, ref); err != nil {
			return "", err
		}
		return ref, nil
	}
	pinned, err := registry.PinBase(want)
	if err != nil {
		fmt.Fprintf(os.Stderr, "remora: could not pin %s to a digest (%v); building from the unpinned ref\n", want, err)
		return want, nil
	}
	if err := manifest.SaveBase(dir, pinned); err != nil {
		return "", err
	}
	return pinned, nil
}

// UpgradeBase moves the base pin to the digest the registry currently serves
// for the pinned image name. It returns the previous pin and the new one; the
// pin file is rewritten only when they differ, so an up-to-date base leaves
// base.previous naming the last distinct base. If a rollback hold is active, an
// unreadable hold fails closed and a held base digest is not re-entered.
func UpgradeBase(dir string, m *manifest.Manifest) (old, updated string, err error) {
	hold, err := manifest.LoadHold(dir)
	if err != nil {
		return "", "", fmt.Errorf("reading rollback hold: %w (run `remora rollback --clear` to clear malformed hold state)", err)
	}
	old, err = ResolveBase(dir, m)
	if err != nil {
		return "", "", err
	}
	name, _, _ := registry.SplitDigest(old)
	digest, err := registry.LatestDigest(name)
	if err != nil {
		return "", "", err
	}
	updated = name + "@" + digest
	if updated != old {
		if hold != nil && hold.Base != "" && updated == hold.Base {
			return "", "", fmt.Errorf("base %s is held by an active rollback (run `remora rollback --clear` to lift)", updated)
		}
		if err := manifest.SaveBase(dir, updated); err != nil {
			return "", "", err
		}
	}
	return old, updated, nil
}

// RebaseBase points the manifest at imageRef and pins it. A ref without a
// digest is resolved from the registry first, and nothing is written when
// that fails. The manifest records the image name, never the digest, so a
// later upgrade can move the pin; the pin file records the digest.
func RebaseBase(dir string, m *manifest.Manifest, imageRef string) (string, error) {
	pinned, err := registry.PinBase(imageRef)
	if err != nil {
		return "", err
	}
	m.Base, _, _ = registry.SplitDigest(pinned)
	if err := m.Save(dir); err != nil {
		return "", err
	}
	if err := manifest.SaveBase(dir, pinned); err != nil {
		return "", err
	}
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

// ApplyPlan decides what `remora apply` switches to. ref is the locally built
// image pinned to its digest (tag@sha256:...), never a bare tag: bootc must
// see a distinct target when new content lands under an unchanged tag.
//
// It skips switching when that digest is already the staged or booted
// deployment (Noop), or when an active rollback hold or queued bootc rollback
// rejects the build (Held). Unreadable or malformed hold state fails closed.
func ApplyPlan(dir string, m *manifest.Manifest) (ApplyDecision, error) {
	tag := m.ImageTag()
	digest, err := registry.LocalDigest(tag)
	if err != nil {
		return ApplyDecision{}, err
	}
	if digest == "" {
		return ApplyDecision{}, fmt.Errorf("no local image %s — run `remora build` first", tag)
	}
	ref := tag + "@" + digest

	hold, err := manifest.LoadHold(dir)
	if err != nil {
		return ApplyDecision{}, fmt.Errorf("reading rollback hold: %w (run `remora rollback --clear` to clear malformed hold state)", err)
	}

	status, err := bootc.GetStatus()
	if err != nil {
		return ApplyDecision{}, err
	}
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
		if matched, reason := hold.Matches(digest, currentBase, currentInputs); matched {
			return ApplyDecision{
				Ref:        ref,
				Held:       true,
				HoldReason: reason,
			}, nil
		}
	}

	current := status.StagedOrBootedDigest()
	noop := current != "" && current == digest
	clearHold := false
	if hold != nil {
		if !noop {
			// Switching to a distinct, non-rejected build overtakes the hold.
			clearHold = true
		} else if hold.Base != "" && currentBase == hold.Base && hold.ManifestDigest != "" && currentInputs != hold.ManifestDigest {
			// Manifest inputs changed on the same base and matched the already-booted deployment.
			clearHold = true
		}
	}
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

	rejectedDigest, runBootcRollback, err := planRollbackTarget(status, localDigest)
	if err != nil {
		return RollbackResult{}, err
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
			restoreHold(dir, existing != nil, prevBytes)
			return RollbackResult{}, err
		}
	}

	return RollbackResult{
		Record:                rec,
		ExecutedBootcRollback: runBootcRollback,
		RollbackQueued:        status.RollbackQueued || runBootcRollback,
	}, nil
}

func planRollbackTarget(status bootc.Status, localDigest string) (rejectedDigest string, runBootcRollback bool, err error) {
	switch {
	case status.RollbackQueued:
		if status.Booted != nil && status.Booted.ImageDigest != "" {
			return status.Booted.ImageDigest, false, nil
		}
		if localDigest != "" {
			return localDigest, false, nil
		}
		return "", false, fmt.Errorf("bootc rollback is queued, but no rejected image digest could be determined")
	case status.Staged == nil && status.Booted != nil && status.Rollback != nil &&
		localDigest != "" && status.Booted.ImageDigest != localDigest && status.Rollback.ImageDigest == localDigest:
		// Already rolled back and rebooted onto the good deployment; the
		// rejected local build now sits in bootc's rollback slot.
		return status.Rollback.ImageDigest, false, nil
	case status.Rollback == nil:
		return "", false, fmt.Errorf("no rollback deployment available in bootc status")
	case status.Staged != nil && localDigest != "" && status.Staged.ImageDigest == localDigest &&
		(status.Booted == nil || status.Booted.ImageDigest != localDigest):
		return status.Staged.ImageDigest, true, nil
	case status.Booted != nil && status.Booted.ImageDigest != "":
		return status.Booted.ImageDigest, true, nil
	default:
		return "", false, fmt.Errorf("could not determine rejected image digest from bootc status")
	}
}

func restoreHold(dir string, hadPrevious bool, prevBytes []byte) {
	if hadPrevious {
		_ = manifest.WriteHoldBytes(dir, prevBytes)
		return
	}
	_, _ = manifest.ClearHold(dir)
}

// ResolvePM selects the package manager belonging to the selected base image.
func ResolvePM(m *manifest.Manifest, base string) (string, error) {
	if m.PackageManager != "" {
		return m.PackageManager, nil
	}
	if m.Base == "" {
		return host.DetectPM()
	}
	pm, err := host.DetectPMInImage(base)
	if err != nil {
		return "", fmt.Errorf("%w; set package_manager in remora.yaml", err)
	}
	return pm, nil
}

// Reconcile resolves the build inputs and rewrites the complete generated
// state: build context, quadlet, and timer. installUnits creates runtime units
// during initialization; later reconciliations update installed units. The
// default state directory always restores missing units on a managed host.
func Reconcile(dir string, m *manifest.Manifest, wantLock, installUnits bool, root, exe string, reload func() error) error {
	base, err := ResolveBase(dir, m)
	if err != nil {
		return err
	}
	pm, err := ResolvePM(m, base)
	if err != nil {
		return err
	}
	lock := ""
	if wantLock {
		lock = ResolveLock(dir, m, base, pm)
	} else if err := resolve.Clear(dir); err != nil {
		fmt.Fprintf(os.Stderr, "remora: could not remove a stale %s: %v\n", resolve.LockFile, err)
	}
	if err := factory.WriteContext(dir, m, base, pm, lock); err != nil {
		return err
	}
	how := "spec list"
	if lock != "" {
		how = "lockfile"
	}
	fmt.Printf("generated %s/Containerfile (base=%s, pm=%s, %d packages, %s)\n",
		dir, base, pm, len(m.Packages), how)
	if installUnits || dir == manifest.DefaultDir {
		return factory.InstallUnits(m, dir, root, exe, reload)
	}
	return factory.UpdateUnits(m, dir, root, exe, reload)
}

// ResolveLock creates a fresh lockfile or clears stale lock state on fallback.
func ResolveLock(dir string, m *manifest.Manifest, base, pm string) string {
	fallback := func(format string, args ...any) string {
		if format != "" {
			fmt.Fprintf(os.Stderr, "remora: "+format+"\n", args...)
		}
		if err := resolve.Clear(dir); err != nil {
			fmt.Fprintf(os.Stderr, "remora: could not remove a stale %s: %v\n", resolve.LockFile, err)
		}
		return ""
	}

	if len(m.Packages) == 0 || (m.Lockfile != nil && !*m.Lockfile) {
		return fallback("")
	}
	r, ok := resolve.For(pm)
	if !ok {
		return fallback("")
	}
	if !r.Available(base) {
		return fallback("%s is unavailable in %s; installing from the package list instead", r.Name(), base)
	}
	if err := r.Resolve(base, dir, m.Packages); err != nil {
		return fallback("%s failed (%v); installing from the package list instead", r.Name(), err)
	}
	return resolve.LockFile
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
