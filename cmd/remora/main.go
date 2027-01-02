// remora — user-friendly local layering for bootc systems.
//
// remora keeps a small manifest of packages and customizations, generates a
// Containerfile from it, and maintains a podman quadlet + timer that rebuild
// the layered image on top of the newest base and rebase to it — the
// container-native answer to "rpm-ostree install" on any dnf, zypper,
// pacman, apt, portage, or apk based bootc image.
package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tuna-os/remora/internal/bootc"
	"github.com/tuna-os/remora/internal/buildplan"
	"github.com/tuna-os/remora/internal/factory"
	"github.com/tuna-os/remora/internal/generate"
	"github.com/tuna-os/remora/internal/host"
	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/registry"
	"github.com/tuna-os/remora/internal/shim"
)

const usage = `remora — local layering for bootc systems, the container-native way

Usage: remora <command> [args]

Commands:
  init                 Set up /etc/remora, the build quadlet, and the timer
  install PKG...       Add packages to the manifest and rebuild
  remove PKG...        Remove packages from the manifest and rebuild
                       (--nix: Nix attribute paths in the nix: section)
  list                 Show layered packages
  build                Rebuild the image now (and rebase via bootc switch)
  apply                Rebase to the built image if its digest changed
  upgrade              Refresh the pinned base digest, then rebuild
  rebase IMAGE         Point the manifest at a new base image, then rebuild
  rebase --previous    Point the manifest back at the base pinned before the last change
  rollback             Roll back to the previous deployment and hold the bad build
  rollback --clear     Clear an active rollback hold without changing deployments
  rollback --status    Show any active rollback hold
  enable               Enable the automatic rebuild timer (and uupd hook, if uupd is present)
  disable              Disable the automatic rebuild timer and remove the uupd hook
  status               Show booted image, manifest, and timer state
  generate             Reconcile the Containerfile and runtime units (no build)
  shims                Install package-manager shims that redirect
                       'dnf install' etc. to remora (--remove to uninstall)
  layered              Succeed only if the next boot is remora's local image
  reset                Switch back to the base image and disable rebuilds

Flags:
  --dir DIR            State directory (default /etc/remora)
  --no-build           With install/remove/upgrade/rebase: update state only
  --nix                With install/remove: edit nix.packages instead of packages
  --remove             With shims: uninstall the shims
  --bootc              With shims: install the bootc wrapper instead
                       ('bootc customize', and 'bootc upgrade' when layered)
  --clear              With rollback: remove an active rollback hold
  --status             With rollback: show any active rollback hold
  --apply              With apply: reboot immediately after switching
  --soft-reboot MODE   With apply: soft reboot, MODE is auto or required
  --verbose            Emit structured diagnostic logs to stderr (or REMORA_DIAGNOSTICS=1)

The base image remora builds FROM is pinned to a digest in /etc/remora/base,
so rebuilds are reproducible; 'remora upgrade' is what moves the pin.

Note: once remora has rebased the system to its local image, 'bootc upgrade'
no longer knows how to update you — it does not recognize the base underneath
the local layer. Use 'remora upgrade' instead. To go back to a system managed
by bootc alone, run 'remora reset'.

The manifest is /etc/remora/remora.yaml. Custom scripts go in
/etc/remora/build_files/*.sh, file overlays in /etc/remora/system_files/.
For extra repositories or exotic builders (e.g. BuildStream), use the
manifest's extra_run list or a build_files script.`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "remora:", err)
		os.Exit(1)
	}
}

func diagnosticsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REMORA_DIAGNOSTICS"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func configureLogging(verbose bool) {
	level := slog.LevelWarn
	if verbose || diagnosticsEnabled() {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
}

// commands lists every subcommand run dispatches on.
var commands = []string{
	"init", "install", "remove", "list", "build", "apply", "upgrade", "rebase",
	"rollback", "generate", "enable", "disable", "status", "shims",
	"layered", "reset",
}

func run(args []string) error {
	dir := manifest.DefaultDir
	noBuild := false
	removeFlag := false
	clearFlag := false
	statusFlag := false
	nixFlag := false
	bootcFlag := false
	applyFlag := false
	softReboot := ""
	verbose := false
	var rest []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dir":
			if i+1 >= len(args) {
				return fmt.Errorf("--dir needs a value")
			}
			i++
			var err error
			if dir, err = resolveDir(args[i]); err != nil {
				return err
			}
		case "--no-build":
			noBuild = true
		case "--remove":
			removeFlag = true
		case "--clear":
			clearFlag = true
		case "--status":
			statusFlag = true
		case "--nix":
			nixFlag = true
		case "--bootc":
			bootcFlag = true
		case "--apply":
			applyFlag = true
		case "--soft-reboot":
			if i+1 >= len(args) {
				return fmt.Errorf("--soft-reboot needs a value (auto or required)")
			}
			i++
			softReboot = args[i]
			if softReboot != "auto" && softReboot != "required" {
				return fmt.Errorf("--soft-reboot must be auto or required, got %q", softReboot)
			}
		case "--verbose":
			verbose = true
		case "-h", "--help", "help":
			// Only treat help/-h/--help as a help request before a subcommand
			// is known; after that, e.g. `install help`, pass it through as an arg.
			if len(rest) == 0 {
				fmt.Println(usage)
				return nil
			}
			rest = append(rest, args[i])
		default:
			rest = append(rest, args[i])
		}
	}
	configureLogging(verbose)
	if len(rest) == 0 {
		fmt.Println(usage)
		return nil
	}
	cmd, cmdArgs := rest[0], rest[1:]
	// An unknown command is the more useful error than a misplaced flag.
	if !slices.Contains(commands, cmd) {
		return fmt.Errorf("unknown command %q (see remora --help)", cmd)
	}
	for _, fc := range []struct {
		set  bool
		msg  string
		cmds []string
	}{
		{noBuild, "--no-build only applies to install, remove, upgrade and rebase", []string{"install", "remove", "upgrade", "rebase"}},
		{nixFlag, "--nix only applies to install and remove", []string{"install", "remove"}},
		{removeFlag, "--remove only applies to shims", []string{"shims"}},
		{bootcFlag, "--bootc only applies to shims", []string{"shims"}},
		{clearFlag, "--clear only applies to rollback", []string{"rollback"}},
		{statusFlag, "--status only applies to rollback", []string{"rollback"}},
		{applyFlag, "--apply only applies to apply", []string{"apply"}},
		{softReboot != "", "--soft-reboot only applies to apply", []string{"apply"}},
	} {
		if fc.set && !slices.Contains(fc.cmds, cmd) {
			return errors.New(fc.msg)
		}
	}

	switch cmd {
	case "init", "list", "build", "apply", "upgrade", "generate", "enable", "disable", "status", "shims", "layered", "reset":
		if len(cmdArgs) > 0 {
			return fmt.Errorf("%s takes no arguments", cmd)
		}
	}

	switch cmd {
	case "init":
		return cmdInit(dir)
	case "install":
		return cmdModify(dir, cmdArgs, nil, noBuild, nixFlag)
	case "remove":
		return cmdModify(dir, nil, cmdArgs, noBuild, nixFlag)
	case "list":
		return cmdList(dir)
	case "build":
		return cmdBuild(dir, true)
	case "apply":
		return cmdApply(dir, applyFlag, softReboot)
	case "upgrade":
		return cmdUpgrade(dir, noBuild)
	case "rebase":
		return cmdRebase(dir, cmdArgs, noBuild)
	case "rollback":
		return cmdRollback(dir, cmdArgs, clearFlag, statusFlag)
	case "generate":
		return cmdBuild(dir, false)
	case "enable":
		// Re-arms the uupd hook that `disable` removed, as `init` does.
		return factory.EnableTriggers("/", host.UupdPresent(), host.Systemctl)
	case "disable":
		return factory.DisableTriggers("/", host.Systemctl)
	case "status":
		return cmdStatus(dir)
	case "shims":
		// --remove takes out every shim, the bootc wrapper included.
		if bootcFlag && !removeFlag {
			return cmdShimBootc(dir, shim.Dir)
		}
		return cmdShims(dir, removeFlag)
	case "layered":
		return cmdLayered(dir)
	case "reset":
		return cmdReset(dir)
	default:
		// Unreachable: commands lists every case above.
		return fmt.Errorf("unknown command %q (see remora --help)", cmd)
	}
}

// resolveDir makes a --dir value absolute and clean. The value is written
// into the systemd units, which do not run from the caller's directory, and
// is compared with manifest.DefaultDir.
func resolveDir(dir string) (string, error) {
	// filepath.Abs("") would silently select the current directory.
	if dir == "" {
		return "", errors.New("--dir must not be empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolving --dir %q: %w", dir, err)
	}
	return abs, nil
}

// exePath is the absolute path of the running remora binary, for the units
// to call back into. It falls back to a PATH lookup if the executable path
// cannot be determined.
func exePath() string {
	if p, err := os.Executable(); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	return "remora"
}

// reconcile materializes every generated artifact from the same loaded
// manifest before a command starts a build or returns updated state.
func reconcile(dir string, m *manifest.Manifest, wantLock, installUnits bool) error {
	return buildplan.Reconcile(dir, m, wantLock, installUnits, "/", exePath(), factory.CheckExecutable, func() error {
		return host.Systemctl("daemon-reload")
	})
}

func cmdInit(dir string) error {
	m, err := manifest.Load(dir)
	if errors.Is(err, os.ErrNotExist) {
		m = &manifest.Manifest{Packages: []string{}}
		if err := m.Save(dir); err != nil {
			return err
		}
		fmt.Printf("created %s\n", manifest.Path(dir))
	} else if err != nil {
		return err
	}
	if err := reconcile(dir, m, false, true); err != nil {
		return err
	}
	fmt.Printf("installed %s and %s\n", factory.QuadletPath, factory.TimerPath)
	if host.UupdPresent() {
		if err := factory.ArmUupdHook("/", host.Systemctl); err != nil {
			return fmt.Errorf("arming uupd hook: %w", err)
		}
		fmt.Printf("uupd detected — hooked rebuilds into it (%s);\n"+
			"uupd's schedule and reboot handling now drive updates, no separate timer needed\n",
			factory.UupdDropinPath)
	}
	fmt.Printf(`
Next steps:
  remora install <pkg>...   layer packages and rebuild
  remora enable             rebuild on remora's own timer (%s)
`, m.OnCalendar())
	return nil
}

func cmdModify(dir string, add, remove []string, noBuild, nix bool) error {
	load := manifest.Load
	if len(remove) > 0 {
		load = manifest.LoadForRemoval
	}
	m, err := load(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no manifest at %s — run `remora init` first", manifest.Path(dir))
		}
		return err
	}
	if len(add) == 0 && len(remove) == 0 {
		return fmt.Errorf("no packages given")
	}
	// The package list is written onto the package manager's command line in
	// every later build, so an option recorded here would silently apply to
	// all of them. remove is not checked: it is how an entry that is already
	// in the manifest gets deleted.
	for _, p := range add {
		if strings.HasPrefix(p, "-") {
			return fmt.Errorf("%q is an option, not a package: remora install takes package names only and passes no options to the package manager", p)
		}
	}
	if nix {
		if len(add) > 0 {
			added, err := m.AddNixPackages(add)
			if err != nil {
				return err
			}
			if len(added) > 0 {
				fmt.Println("added (nix):", strings.Join(added, " "))
			}
		}
		hadNix := m.Nix != nil
		if removed := m.RemoveNixPackages(remove); len(removed) > 0 {
			fmt.Println("removed (nix):", strings.Join(removed, " "))
		}
		if hadNix && m.Nix == nil {
			fmt.Println("no nix packages left: the nix: section was removed and the Nix layer goes away")
		}
	} else {
		if added := m.AddPackages(add); len(added) > 0 {
			fmt.Println("added:", strings.Join(added, " "))
		}
		if removed := m.RemovePackages(remove); len(removed) > 0 {
			fmt.Println("removed:", strings.Join(removed, " "))
		}
	}
	if err := m.Save(dir); err != nil {
		return err
	}
	if err := reconcile(dir, m, !noBuild, false); err != nil {
		return err
	}
	if noBuild {
		fmt.Println("manifest updated; run `remora build` to apply")
		return nil
	}
	return startBuild()
}

func cmdList(dir string) error {
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	var nixPkgs []string
	if m.Nix != nil {
		nixPkgs = m.Nix.Packages
	}
	if len(m.Packages) == 0 && len(nixPkgs) == 0 {
		fmt.Println("no layered packages")
		return nil
	}
	for _, p := range m.Packages {
		fmt.Println(p)
	}
	for _, p := range nixPkgs {
		fmt.Println(p, "(nix)")
	}
	return nil
}

func cmdBuild(dir string, build bool) error {
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	if err := reconcile(dir, m, build, false); err != nil {
		return err
	}
	if !build {
		return nil
	}
	return startBuild()
}

func startBuild() error {
	start := time.Now()
	fmt.Println("starting", factory.ServiceName, "(follow with: journalctl -fu "+factory.ServiceName+")")
	slog.Debug("starting build service", "phase", "build.start", "service", factory.ServiceName)
	if err := host.Systemctl("start", factory.ServiceName); err != nil {
		slog.Debug("failed to start build service",
			"phase", "build.start",
			"service", factory.ServiceName,
			"error_category", "systemd_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return fmt.Errorf("starting build service %s: %w", factory.ServiceName, err)
	}
	slog.Debug("started build service",
		"phase", "build.start",
		"service", factory.ServiceName,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return nil
}

// overlayShimDir is shimDir inside the manifest's file overlay, which every
// build copies into the local image.
func overlayShimDir(dir, shimDir string) string {
	return filepath.Join(dir, "system_files", shimDir)
}

// installShims runs install on shimDir and prints what it wrote. On images
// such as fedora-bootc, /usr/local is part of the read-only image, so there it
// installs into the file overlay instead and the next build ships the files.
func installShims(dir, shimDir string, install func(string) ([]string, error)) error {
	installed, err := install(shimDir)
	readOnly := errors.Is(err, syscall.EROFS)
	if readOnly {
		installed, err = install(overlayShimDir(dir, shimDir))
	}
	for _, p := range installed {
		fmt.Println("installed", p)
	}
	if err == nil && readOnly {
		fmt.Printf("%s is read-only here, so this went into the image overlay: run 'sudo remora build', then reboot\n", shimDir)
	}
	return err
}

// removeShims takes the shims out of both the file overlay and shimDir.
func removeShims(dir, shimDir string, remove func(string) ([]string, error)) (int, error) {
	count := 0
	for _, d := range []string{overlayShimDir(dir, shimDir), shimDir} {
		removed, err := remove(d)
		for _, p := range removed {
			fmt.Println("removed", p)
		}
		count += len(removed)
		if errors.Is(err, syscall.EROFS) && d == shimDir {
			fmt.Printf("%s is read-only here: shims that remora added to the image go away after 'sudo remora build' and a reboot\n", shimDir)
			continue
		}
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

func cmdShimBootc(dir, shimDir string) error {
	err := installShims(dir, shimDir, func(d string) ([]string, error) {
		path, err := shim.InstallBootc(d)
		if err != nil {
			return nil, err
		}
		return []string{path}, nil
	})
	if err != nil {
		return fmt.Errorf("installing the bootc wrapper: %w", err)
	}
	fmt.Println("'bootc customize' runs remora, and a bare 'bootc upgrade' on a layered system runs 'remora upgrade'")
	return nil
}

// cmdReset switches the system back to the base image, without remora's layer,
// and turns remora's rebuild triggers off. The manifest is left alone.
func cmdReset(dir string) error {
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	ref := resetRef(dir, m)
	if ref == "" {
		return fmt.Errorf("no base image recorded in %s: run `bootc switch <image>` yourself, then `remora disable`", dir)
	}
	if err := bootc.BootcSwitch(ref, false, ""); err != nil {
		return err
	}
	if err := factory.DisableTriggers("/", host.Systemctl); err != nil {
		return fmt.Errorf("switched to %s, but rebuilds are still enabled and would switch back: %w", ref, err)
	}
	fmt.Printf("reboot to return to %s without the local layer\n", ref)
	fmt.Println("your manifest is kept: 'remora enable' and 'remora build' bring the layer back")
	return nil
}

// resetRef is the image to go back to: the manifest's base: when the user set
// one, otherwise the name the pinned base follows.
func resetRef(dir string, m *manifest.Manifest) string {
	if m.Base != "" {
		return m.Base
	}
	return generate.TrackedRef(manifest.LoadBase(dir))
}

// cmdLayered fails unless the next boot is remora's local image.
func cmdLayered(dir string) error {
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	status, err := bootc.GetStatus()
	if err != nil {
		return err
	}
	if !buildplan.Layered(status, m.ImageTag()) {
		return fmt.Errorf("the next boot is not %s", m.ImageTag())
	}
	fmt.Println("the next boot is", m.ImageTag())
	return nil
}

func cmdShims(dir string, remove bool) error {
	return cmdShimsIn(dir, shim.Dir, remove)
}

func cmdShimsIn(dir, shimDir string, remove bool) error {
	start := time.Now()
	if remove {
		count, err := removeShims(dir, shimDir, shim.Remove)
		if err != nil {
			slog.Debug("failed to remove shims",
				"phase", "shims.remove",
				"error_category", "shim_error",
				"duration_ms", time.Since(start).Milliseconds(),
				"err", err,
			)
			return fmt.Errorf("removing shims: %w", err)
		}
		slog.Debug("removed shims",
			"phase", "shims.remove",
			"count", count,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return nil
	}
	m, err := manifest.Load(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	pm := ""
	if m != nil {
		pm = m.PackageManager
	}
	if pm == "" {
		p, err := host.DetectPM()
		if err != nil {
			slog.Debug("failed to detect package manager for shims",
				"phase", "shims.install",
				"error_category", "pm_detect_error",
				"duration_ms", time.Since(start).Milliseconds(),
				"err", err,
			)
			return fmt.Errorf("detecting package manager: %w", err)
		}
		pm = p
	}
	installed := 0
	err = installShims(dir, shimDir, func(d string) ([]string, error) {
		paths, err := shim.Install(d, pm)
		installed = len(paths)
		return paths, err
	})
	if err != nil {
		slog.Debug("failed to install shims",
			"phase", "shims.install",
			"pm", pm,
			"error_category", "shim_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return fmt.Errorf("installing shims: %w", err)
	}
	slog.Debug("installed shims",
		"phase", "shims.install",
		"pm", pm,
		"count", installed,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	fmt.Println("mutating package commands now redirect to remora; read-only ones pass through")
	return nil
}

func cmdStatus(dir string) error {
	if booted, err := bootc.BootedImage(); err == nil {
		fmt.Println("booted image: ", booted)
	} else {
		fmt.Println("booted image:  (not a bootc system?)")
	}
	hold, holdErr := manifest.LoadHold(dir)
	m, err := manifest.Load(dir)
	if err != nil {
		fmt.Printf("manifest:      none (%v)\n", err)
		printHoldStatus(hold, holdErr)
		return holdErr
	}
	fmt.Println("local image:  ", m.ImageTag())
	fmt.Printf("packages:      %d layered", len(m.Packages))
	if m.Nix != nil {
		fmt.Printf(", %d nix", len(m.Nix.Packages))
	}
	fmt.Println()
	fmt.Println("schedule:     ", m.OnCalendar())
	printHoldStatus(hold, holdErr)
	_ = host.Systemctl("--no-pager", "status", factory.TimerName)
	return holdErr
}

func printHoldStatus(hold *manifest.HoldRecord, holdErr error) {
	if holdErr != nil {
		fmt.Printf("rollback hold: ERROR (%v)\n", holdErr)
		return
	}
	if hold == nil {
		return
	}
	fmt.Println("rollback hold: active")
	fmt.Println("  rejected derived:", hold.DerivedDigest)
	if hold.Base != "" {
		fmt.Println("  rejected base:   ", hold.Base)
	}
	if hold.ManifestDigest != "" {
		fmt.Println("  manifest digest: ", hold.ManifestDigest)
	}
	fmt.Println("  recorded at:     ", hold.Created)
}

func cmdRollback(dir string, args []string, clearFlag, statusFlag bool) error {
	if len(args) > 0 {
		return fmt.Errorf("rollback takes no positional arguments (use --clear or --status)")
	}
	if clearFlag && statusFlag {
		return fmt.Errorf("cannot combine --clear with --status")
	}
	if clearFlag {
		cleared, err := manifest.ClearHold(dir)
		if err != nil {
			return err
		}
		if !cleared {
			fmt.Println("no active rollback hold")
			return nil
		}
		fmt.Println("cleared rollback hold; future rebuilds may apply again")
		return nil
	}
	if statusFlag {
		hold, err := manifest.LoadHold(dir)
		if err != nil {
			return fmt.Errorf("rollback hold is unreadable: %w (run `remora rollback --clear` to remove it)", err)
		}
		if hold == nil {
			fmt.Println("no active rollback hold")
			return nil
		}
		printHoldStatus(hold, nil)
		return nil
	}

	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	res, err := buildplan.Rollback(dir, m)
	if err != nil {
		return err
	}
	fmt.Printf("recorded rollback hold for %s\n", res.Record.DerivedDigest)
	if res.Record.Base != "" {
		fmt.Printf("held base pin: %s\n", res.Record.Base)
	}
	switch {
	case res.ExecutedBootcRollback:
		fmt.Println("queued bootc rollback; reboot to enter the previous deployment")
	case res.RollbackQueued:
		fmt.Println("bootc rollback is already queued; reboot to enter the previous deployment")
	default:
		fmt.Println("booted deployment is already rolled back; future rebuilds will hold the rejected image")
	}
	fmt.Println("run `remora rollback --clear` to lift the hold manually")
	return nil
}

// cmdApply rebases onto the locally built image — but only when doing so
// would actually change anything and no rollback hold blocks it.
//
// Two things are going on here. First, the switch target carries a digest
// (tag@sha256:...) rather than a bare tag: handing bootc the same image
// specification on every run risks a rebuild that produced new content under
// an unchanged tag never being staged. Second, because the generated
// Containerfile is layered deterministically and podman builds it with
// --timestamp 0, a rebuild whose inputs did not change reproduces the same
// digest — so comparing against the staged/booted deployment turns the daily
// timer into a genuine no-op instead of a fresh deployment every night.
func cmdApply(dir string, apply bool, softReboot string) error {
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	plan, err := buildplan.ApplyPlan(dir, m)
	if err != nil {
		return err
	}
	if plan.Held {
		tag, digest, _ := registry.SplitDigest(plan.Ref)
		fmt.Printf("%s (%s) is held by rollback (%s) — skipping switch (run `remora rollback --clear` to lift)\n",
			tag, digest, plan.HoldReason)
		return nil
	}
	if plan.Noop {
		if plan.ClearHold {
			if _, err := manifest.ClearHold(dir); err != nil {
				return err
			}
			fmt.Println("cleared rollback hold")
		}
		tag, digest, _ := registry.SplitDigest(plan.Ref)
		fmt.Printf("%s is already staged or booted (%s) — nothing to do\n", tag, digest)
		return nil
	}
	fmt.Println("switching to", plan.Ref)
	if err := bootc.BootcSwitch(plan.Ref, apply, softReboot); err != nil {
		return err
	}
	if plan.ClearHold {
		if _, err := manifest.ClearHold(dir); err != nil {
			return err
		}
		fmt.Println("cleared rollback hold after switching to", plan.Ref)
	}
	return nil
}

// cmdUpgrade refreshes the pinned base digest from the registry and, unless
// --no-build was given, rebuilds on top of it. This is the replacement for
// `bootc upgrade` on a remora-managed system: bootc cannot see past the
// local layer to the base image underneath, but remora tracks it explicitly.
func cmdUpgrade(dir string, noBuild bool) error {
	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	// Resolve the nixpkgs rev first so a failure leaves the base pin alone.
	var nixOld, nixNew string
	if m.Nix != nil {
		nixOld, nixNew, err = buildplan.ResolveNixpkgs(m)
		if err != nil {
			return err
		}
	}
	var inputUps []buildplan.NixInputUpdate
	if m.Nix != nil {
		inputUps, err = buildplan.ResolveNixInputs(m)
		if err != nil {
			return err
		}
	}
	old, updated, err := buildplan.UpgradeBase(dir, m)
	if err != nil {
		return err
	}
	if m.Nix != nil {
		if nixOld == nixNew {
			fmt.Println("nixpkgs is up to date:", nixNew)
		} else {
			if err := buildplan.SaveNixpkgs(dir, m, nixNew); err != nil {
				return err
			}
			fmt.Printf("nixpkgs updated: from %s to %s\n", nixOld, nixNew)
		}
		var moved []buildplan.NixInputUpdate
		for _, u := range inputUps {
			if u.Old == u.New {
				fmt.Printf("nix input %s is up to date: %s\n", u.Name, u.New)
			} else {
				moved = append(moved, u)
				fmt.Printf("nix input %s updated: from %s to %s\n", u.Name, u.Old, u.New)
			}
		}
		if len(moved) > 0 {
			if err := buildplan.SaveNixInputs(dir, m, moved); err != nil {
				return err
			}
		}
	}
	if updated == old {
		fmt.Println("base image is up to date:", old)
	} else {
		fmt.Printf("base image updated:\n  from %s\n  to   %s\n", old, updated)
	}
	// Reconcile even with --no-build. The pin just moved, so the
	// Containerfile's FROM is now stale, and the quadlet's ExecStartPre runs
	// exactly this command immediately before building — leaving generated
	// state stale would rebuild the old base forever. --no-build means "do not
	// start the build service", not "leave generated state inconsistent".
	if err := reconcile(dir, m, true, false); err != nil {
		return err
	}
	if noBuild {
		return nil
	}
	return startBuild()
}

// cmdRebase points the manifest at a different base image and rebuilds. The
// ref is pinned to a digest, resolving it from the registry when the caller
// did not supply one. "--previous" selects the pin recorded in base.previous.
func cmdRebase(dir string, args []string, noBuild bool) error {
	if len(args) != 1 {
		return fmt.Errorf("rebase takes exactly one image ref, or --previous")
	}
	imageRef := args[0]
	if imageRef == "--previous" {
		imageRef = manifest.LoadBasePrevious(dir)
		if imageRef == "" {
			return fmt.Errorf("no previous base pin recorded (%s does not exist)", manifest.BasePreviousPath(dir))
		}
		fmt.Println("rebasing to previous base:", imageRef)
	}

	m, err := manifest.Load(dir)
	if err != nil {
		return err
	}
	pinned, err := buildplan.RebaseBase(dir, m, imageRef)
	if err != nil {
		return err
	}
	fmt.Println("base image set to", pinned)
	// As in cmdUpgrade: the base changed, so generated state must be
	// reconciled whether or not a build follows.
	if err := reconcile(dir, m, true, false); err != nil {
		return err
	}
	if noBuild {
		fmt.Println("run `remora build` to apply")
		return nil
	}
	return startBuild()
}
