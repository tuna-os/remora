// Package generate renders the build context remora maintains under its
// state dir: a Containerfile derived from the manifest, per package manager.
// The generated file is overwritten on every build — users customize via the
// manifest, build_files/ scripts, and system_files/ overlay, never by editing
// the Containerfile.
//
// The Containerfile is deliberately split into three RUN layers — overlay +
// extra_run, then packages, then build scripts — so that editing a build
// script does not invalidate the expensive package layer. Combined with a
// digest-pinned FROM and `podman build --timestamp 0`, identical inputs
// produce an identical image digest, which is what lets remora skip the
// bootc switch when a scheduled rebuild changed nothing.
package generate

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/pkgmgr"
)

// pm holds the per-package-manager fragments of the generated RUN script.
type pm struct {
	// cacheMounts are extra --mount flags on the package RUN line.
	cacheMounts []string
	// preInstall is shell run inside the "Packages" RUN layer before install
	// (or installLock). Empty for package managers that don't need it.
	preInstall string
	// install renders the package installation command.
	install func(pkgs []string) string
	// installLock renders installation from a lockfile at path, when this
	// package manager has a resolver. nil means no lockfile support, and
	// generation always uses install.
	installLock func(path string) string
	// remove uninstalls the named base packages, skipping any the base does
	// not have. nil means remove: is not supported.
	remove func(pkgs []string) string
	// locked installs without changing any package the base already has.
	// nil means lock_base: is not supported.
	locked *lockedPM
	// scrub lists paths to delete after the package transaction. Package
	// state that varies between otherwise-identical builds (logs, history
	// databases) would otherwise perturb the image digest and defeat the
	// no-op rebuild path. Cache directories mounted as type=cache are not
	// part of the layer; listing them here is harmless but redundant.
	scrub []string
}

// lockedPM is the lock_base: variant of a package transaction.
type lockedPM struct {
	// before records the base's packages and stops the package manager from
	// moving them; install then adds pkgs; after fails the build if a base
	// package changed or went away anyway.
	before  string
	install func(pkgs []string) string
	after   string
}

// ifInstalled renders shell that sets $name to those of pkgs for which test
// (a command using "$p") succeeds, or, with negate, fails.
func ifInstalled(name, test string, negate bool, pkgs []string) string {
	not := ""
	if negate {
		not = "! "
	}
	return name + "=\"$(for p in " + strings.Join(pkgs, " ") + "; do if " + not + test +
		"; then echo \"$p\"; fi; done)\"\n"
}

// removeInstalled renders removal of whichever of pkgs the base has.
func removeInstalled(test, command string) func([]string) string {
	return func(pkgs []string) string {
		return ifInstalled("unwanted", test, false, pkgs) +
			"if [ -n \"$unwanted\" ]; then\n    " + command + " $unwanted\nfi"
	}
}

// failIfChanged renders the check that every line of /tmp/base-pkgs is still in
// the output of list.
func failIfChanged(list string) string {
	return "changed=\"$(" + list + " | sort | comm -23 /tmp/base-pkgs -)\"\n" +
		"if [ -n \"$changed\" ]; then\n" +
		"    echo 'remora: lock_base is set, but these base packages would change:' >&2\n" +
		"    echo \"$changed\" >&2\n" +
		"    exit 1\n" +
		"fi\n"
}

const (
	rpmList  = `rpm -qa --qf '%{NAME}-%{EVR}.%{ARCH}\n'`
	dpkgList = `dpkg-query -W -f='${db:Status-Abbrev}\t${binary:Package}=${Version}\n' | sed -n 's/^.i[[:space:]]*//p'`
	dpkgHas  = `dpkg-query -W -f='${db:Status-Abbrev}' "$p" 2>/dev/null | grep -q '^.i'`
)

// commonScrub is deleted after the package transaction regardless of package
// manager. Logs record timestamps and hostnames, so they differ on every
// build even when the installed package set is byte-identical.
var commonScrub = []string{"/var/log/*", "/var/tmp/*"}

var pms = map[string]pm{
	"dnf": {
		cacheMounts: []string{
			"--mount=type=cache,dst=/var/cache/libdnf5",
			"--mount=type=cache,dst=/var/cache/dnf",
		},
		// The base image's rpmdb lives in a lower overlayfs layer. rpm's
		// sqlite backend needs an atomic rename to write, which fails there
		// ("database disk image is malformed"). Copy the rpmdb up into the
		// upper (writable) layer before dnf touches it. The location is
		// resolved from rpm itself (/usr/share/rpm on rpm-ostree/bootc,
		// /usr/lib/sysimage/rpm elsewhere) and symlinks are followed so the
		// real database directory is copied, not a link to the lower layer.
		// See https://github.com/tuna-os/remora/issues/44.
		preInstall: "rpmdb_dir=\"$(readlink -f \"$(rpm --eval '%_dbpath')\")\"\n" +
			"if [ -d \"$rpmdb_dir\" ]; then\n" +
			"    cp -a \"$rpmdb_dir\" \"$rpmdb_dir.copyup\"\n" +
			"    rm -rf \"$rpmdb_dir\"\n" +
			"    mv \"$rpmdb_dir.copyup\" \"$rpmdb_dir\"\n" +
			"    rpm --rebuilddb\n" +
			"fi\n",
		install: func(pkgs []string) string {
			return "dnf -y install \\\n    " + strings.Join(pkgs, " \\\n    ")
		},
		installLock: func(path string) string {
			return "dnf5 manifest install --assumeyes --manifest " + path
		},
		remove: removeInstalled(`rpm -q "$p" >/dev/null 2>&1`, "dnf -y remove"),
		// Excluding every installed name.arch from every repository leaves
		// the installed packages to satisfy dependencies, and nothing newer
		// or older to replace them with. It needs no plugin, on dnf4 or dnf5.
		locked: &lockedPM{
			before: rpmList + " | sort > /tmp/base-pkgs\n" +
				"excludes=\"$(rpm -qa --qf '%{NAME}.%{ARCH},')\"\n",
			install: func(pkgs []string) string {
				// An excluded name cannot be asked for, so leave out what
				// the base already has. A package file is kept: rpm -q
				// succeeds on the file itself.
				return ifInstalled("wanted", `{ [ ! -f "$p" ] && rpm -q "$p" >/dev/null 2>&1; }`, true, pkgs) +
					"if [ -n \"$wanted\" ]; then\n" +
					"    dnf -y --setopt=\"*.excludepkgs=$excludes\" --setopt=obsoletes=False install $wanted\n" +
					"fi"
			},
			after: failIfChanged(rpmList),
		},
		// dnf's history database records transaction timestamps. The rpmdb
		// under /usr/lib/sysimage/rpm is deliberately NOT scrubbed — it is
		// the installed-package record, not a cache. dnf5 also leaves state
		// under /run, which bootc container lint rejects outright since
		// /run is tmpfs at boot and anything baked in there is dead weight.
		scrub: []string{"/var/lib/dnf/history*", "/run/dnf", "/var/log/dnf5.log", "/var/log/dnf/"},
	},
	"zypper": {
		cacheMounts: []string{"--mount=type=cache,dst=/var/cache/zypp"},
		install: func(pkgs []string) string {
			return "zypper --non-interactive install --no-recommends \\\n    " + strings.Join(pkgs, " \\\n    ")
		},
	},
	// Arch supports only full upgrades: `pacman -Sy pkg` can install a
	// package built against newer libraries than the base has. So the base's
	// packages are upgraded in the same transaction. The exception is the
	// kernel and its modules: nothing here rebuilds the initramfs, so every
	// package with files under /usr/lib/modules is held at the base's
	// version, and the build fails if the kernel changes anyway.
	"pacman": {
		cacheMounts: []string{"--mount=type=cache,dst=/var/cache/pacman/pkg"},
		preInstall: "kernels=\"$(ls /usr/lib/modules 2>/dev/null || true)\"\n" +
			"held=\"$(pacman -Ql | awk '$2 ~ \"^/usr/lib/modules/.\" { print $1 }' | sort -u | paste -sd, -)\"\n",
		install: func(pkgs []string) string {
			// --cachedir: bootc images move pacman's cache under /usr, where
			// a full upgrade's downloads would stay in the image.
			return "pacman -Syu --noconfirm --needed --cachedir=/var/cache/pacman/pkg ${held:+--ignore=\"$held\"} \\\n    " +
				strings.Join(pkgs, " \\\n    ") + "\n" +
				"if [ \"$(ls /usr/lib/modules 2>/dev/null || true)\" != \"$kernels\" ]; then\n" +
				"    echo 'remora: these packages would change the kernel, which remora cannot do on pacman bases' >&2\n" +
				"    exit 1\n" +
				"fi"
		},
		remove: removeInstalled(`pacman -Qq "$p" >/dev/null 2>&1`, "pacman -R --noconfirm"),
		// Where bootc images keep pacman's log; it has timestamps.
		scrub: []string{"/usr/lib/sysimage/log/pacman.log"},
	},
	"apt": {
		cacheMounts: []string{
			"--mount=type=cache,dst=/var/cache/apt",
			"--mount=type=cache,dst=/var/lib/apt/lists",
		},
		// Ensure cache/log subdirs exist inside fresh cache mounts, and
		// initialize an empty dpkg status only on minimal images whose /var was
		// wiped without relocating dpkg.
		preInstall: "mkdir -p /var/cache/apt/archives/partial /var/lib/apt/lists/partial /var/log/apt\n" +
			"chown _apt /var/cache/apt/archives/partial /var/lib/apt/lists/partial 2>/dev/null || true\n" +
			"if [ ! -e /var/lib/dpkg/status ]; then\n" +
			"    mkdir -p /var/lib/dpkg/info /var/lib/dpkg/updates\n" +
			"    touch /var/lib/dpkg/status\n" +
			"fi\n",
		install: func(pkgs []string) string {
			return "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y \\\n    " + strings.Join(pkgs, " \\\n    ")
		},
		installLock: func(path string) string {
			return "lock_pkgs=\"$(sed -n 's/^[[:space:]]*- //p' " + path + ")\"\n" +
				"if [ -n \"$lock_pkgs\" ]; then\n" +
				"    apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends $lock_pkgs\n" +
				"fi"
		},
		remove: removeInstalled(dpkgHas, "DEBIAN_FRONTEND=noninteractive apt-get remove -y"),
		// Hold every installed package for the transaction, then release the
		// ones that were not already held.
		locked: &lockedPM{
			before: dpkgList + " | sort > /tmp/base-pkgs\n" +
				"apt-mark showhold > /tmp/held\n" +
				"locks=\"$(sed 's/=.*//' /tmp/base-pkgs | grep -vxFf /tmp/held || true)\"\n" +
				"if [ -n \"$locks\" ]; then apt-mark hold $locks >/dev/null; fi\n",
			install: func(pkgs []string) string {
				return "apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-upgrade --no-remove \\\n    " +
					strings.Join(pkgs, " \\\n    ")
			},
			after: "if [ -n \"$locks\" ]; then apt-mark unhold $locks >/dev/null; fi\n" + failIfChanged(dpkgList),
		},
		scrub: []string{
			"/var/cache/debconf/*-old",
			"/var/lib/dpkg/*-old",
		},
	},
	"portage": {
		// Distfiles + binpkgs survive across rebuilds; whether emerge
		// compiles or fetches binpkgs is the base image's binhost config.
		cacheMounts: []string{
			"--mount=type=cache,dst=/var/cache/distfiles",
			"--mount=type=cache,dst=/var/cache/binpkgs",
		},
		install: func(pkgs []string) string {
			return "emerge --verbose \\\n    " + strings.Join(pkgs, " \\\n    ")
		},
	},
	"apk": {
		cacheMounts: nil, // apk's fetch step is cheap; no cache dir by default
		install: func(pkgs []string) string {
			return "apk add --no-interactive \\\n    " + strings.Join(pkgs, " \\\n    ")
		},
	},
}

// nixImage is the digest-pinned stage that bootstraps Nix. The digest keeps
// the build reproducible; bump it together with the tag in this comment
// (nixos/nix 2.28.3, multi-arch index).
const nixImage = "docker.io/nixos/nix:2.28.3@sha256:e623d73af9cac82d1b50784c83e0cf2a4b83bfd2cfe8d5b67809a2fc94e043ac"

// nixProfile is the stable image path of the system Nix profile.
const nixProfile = "/nix/var/nix/profiles/remora"

// writeNixStage emits the build stage that realises the declared packages
// into one buildEnv profile and exports a /nix store (with its database)
// under /out. It is a separate stage so editing packages: never rebuilds the
// Nix closure and editing nix: never rebuilds the package layer.
func writeNixStage(b *strings.Builder, n *manifest.Nix) {
	fmt.Fprintf(b, "FROM %s AS nix-build\n", nixImage)
	b.WriteString("RUN <<'REMORA_EOF'\n")
	b.WriteString("set -euo pipefail\n\n")
	b.WriteString("nix_flags=(--extra-experimental-features 'nix-command flakes' --option sandbox false)\n")
	attrs := make([]string, len(n.Packages))
	for i, p := range n.Packages {
		attrs[i] = strconv.Quote(p)
	}
	fmt.Fprintf(b, "profile=\"$(nix \"${nix_flags[@]}\" build --no-link --print-out-paths --impure --expr '\n")
	fmt.Fprintf(b, "  let\n")
	if len(n.Inputs) == 0 {
		fmt.Fprintf(b, "    pkgs = (builtins.getFlake %q).legacyPackages.${builtins.currentSystem};\n", n.Nixpkgs)
		fmt.Fprintf(b, "  in pkgs.buildEnv {\n")
		fmt.Fprintf(b, "    name = \"remora-system\";\n")
		fmt.Fprintf(b, "    paths = map (a: pkgs.lib.attrByPath (pkgs.lib.splitString \".\" a) (throw \"nix: no attribute ${a}\") pkgs)\n")
	} else {
		// Extra inputs: packages are "<input>#<attr>" or a bare nixpkgs attr.
		names := make([]string, 0, len(n.Inputs))
		for name := range n.Inputs {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(b, "    sys = builtins.currentSystem;\n")
		fmt.Fprintf(b, "    pkgs = (builtins.getFlake %q).legacyPackages.${sys};\n", n.Nixpkgs)
		fmt.Fprintf(b, "    sets = { nixpkgs = pkgs;")
		for _, name := range names {
			fmt.Fprintf(b, " %s = let f = builtins.getFlake %q; in f.legacyPackages.${sys} or f.packages.${sys};", name, n.Inputs[name].URL)
		}
		fmt.Fprintf(b, " };\n")
		fmt.Fprintf(b, "  in pkgs.buildEnv {\n")
		fmt.Fprintf(b, "    name = \"remora-system\";\n")
		fmt.Fprintf(b, "    paths = map (s: let p = pkgs.lib.splitString \"#\" s; in\n")
		fmt.Fprintf(b, "      pkgs.lib.attrByPath (pkgs.lib.splitString \".\" (pkgs.lib.last p)) (throw \"nix: no attribute ${s}\")\n")
		fmt.Fprintf(b, "        sets.${if builtins.length p == 2 then builtins.head p else \"nixpkgs\"})\n")
	}
	fmt.Fprintf(b, "      [ %s ];\n", strings.Join(attrs, " "))
	fmt.Fprintf(b, "  }')\"\n\n")
	b.WriteString("mkdir -p /out/etc/profile.d\n")
	b.WriteString("nix \"${nix_flags[@]}\" copy --no-check-sigs --to /out \"$profile\"\n")
	fmt.Fprintf(b, "mkdir -p /out%s\n", path.Dir(nixProfile))
	fmt.Fprintf(b, "ln -sfn \"$profile\" /out%s\n", nixProfile)
	fmt.Fprintf(b, "printf '%%s\\n' 'export PATH=\"$PATH:%s/bin\"' > /out/etc/profile.d/remora-nix.sh\n", nixProfile)
	b.WriteString("REMORA_EOF\n\n")
}

// SupportedPMs lists the package managers Containerfile generation handles.
func SupportedPMs() []string { return pkgmgr.Families() }

// Containerfile renders the full Containerfile for m. base is the resolved
// base image ref (never empty — the caller resolves "follow booted image",
// and pins it to a digest where it can), pmName the resolved package manager.
//
// lock is the name of a lockfile in the build context, or "" for none. When
// set, the package layer COPYies it and installs from it, which is what makes
// podman's cache key the resolved package set rather than the spec list: an
// unchanged upstream yields a byte-identical lockfile, so the COPY hits cache
// and the whole rebuild is a no-op. The caller is responsible for the lockfile
// actually existing — see internal/resolve.
func Containerfile(m *manifest.Manifest, base, pmName, lock string) (string, error) {
	p, ok := pms[pmName]
	if !ok {
		return "", fmt.Errorf("unsupported package manager %q (supported: %s)",
			pmName, strings.Join(SupportedPMs(), ", "))
	}

	if len(m.Remove) > 0 && p.remove == nil {
		return "", fmt.Errorf("remove: is not supported on %s bases (only %s)", pmName, supporting(func(p pm) bool { return p.remove != nil }))
	}
	if m.LockBase && p.locked == nil {
		return "", fmt.Errorf("lock_base: is not supported on %s bases (only %s)", pmName, supporting(func(p pm) bool { return p.locked != nil }))
	}

	var b strings.Builder
	b.WriteString("# Generated by remora — DO NOT EDIT.\n")
	b.WriteString("# Customize via remora.yaml, build_files/*.sh, and system_files/ instead.\n\n")

	if m.Nix != nil {
		writeNixStage(&b, m.Nix)
	}

	// Build context stage: scripts + overlay referenced without ending up
	// as layers in the final image (renner0e/server pattern).
	b.WriteString("FROM scratch AS ctx\n")
	b.WriteString("COPY build_files /build_files\n")
	b.WriteString("COPY system_files /system_files\n\n")

	fmt.Fprintf(&b, "FROM %s\n\n", base)

	ctxMount := "--mount=type=bind,from=ctx,source=/,target=/ctx"
	tmpMount := "--mount=type=tmpfs,dst=/tmp"

	// Layer 1: overlay + extra_run. Cheap and changes rarely.
	writeRun(&b, "System files overlay and extra_run", []string{ctxMount, tmpMount}, func(s *strings.Builder) {
		s.WriteString("if [ -d /ctx/system_files ] && [ -n \"$(ls -A /ctx/system_files 2>/dev/null)\" ]; then\n")
		s.WriteString("    cp -avf /ctx/system_files/. /\n")
		s.WriteString("fi\n")
		if len(m.ExtraRun) > 0 {
			s.WriteString("\n# extra_run (manifest)\n")
			for _, line := range m.ExtraRun {
				s.WriteString(line + "\n")
			}
		}
	})

	// Layer 2: the package transaction, on its own so that editing a build
	// script or the overlay does not invalidate it.
	// A lockfile is resolved against the untouched base, so it does not apply
	// once the base's packages are locked or removed.
	useLock := lock != "" && p.installLock != nil && !m.LockBase && len(m.Remove) == 0 && len(m.Packages) > 0
	if len(m.Packages) > 0 || len(m.Remove) > 0 {
		const lockDst = "/run/remora"
		if useLock {
			b.WriteString("# Lockfile: the resolved package set. Its checksum is this layer's\n")
			b.WriteString("# cache key, so an unchanged resolution rebuilds to the same digest.\n")
			fmt.Fprintf(&b, "COPY %s %s/%s\n\n", lock, lockDst, lock)
		}
		mounts := append([]string{tmpMount}, p.cacheMounts...)
		writeRun(&b, "Packages (manifest)", mounts, func(s *strings.Builder) {
			if p.preInstall != "" {
				s.WriteString(p.preInstall)
				s.WriteString("\n")
			}
			switch {
			case useLock:
				s.WriteString(p.installLock(lockDst+"/"+lock) + "\n")
			case m.LockBase:
				s.WriteString(p.locked.before)
				s.WriteString(p.locked.install(m.Packages) + "\n")
				s.WriteString(p.locked.after)
			default:
				if len(m.Remove) > 0 {
					s.WriteString(p.remove(m.Remove) + "\n")
				}
				if len(m.Packages) > 0 {
					s.WriteString(p.install(m.Packages) + "\n")
				}
			}
			scrub := append(append([]string{}, p.scrub...), commonScrub...)
			if useLock {
				// The lockfile is build input, not image content.
				scrub = append([]string{lockDst}, scrub...)
			}
			s.WriteString("\n# Scrub build-varying state so identical inputs yield an identical digest.\n")
			s.WriteString("rm -rf " + strings.Join(scrub, " ") + "\n")
		})
	}

	// Nix layer: the closure built in the nix-build stage, after the package
	// layer so neither invalidates the other.
	if m.Nix != nil {
		b.WriteString("# Nix packages (manifest): baked, read-only /nix store and one system profile.\n")
		b.WriteString("COPY --from=nix-build /out/ /\n\n")
	}

	// Layer 3: user build scripts.
	writeRun(&b, "User build scripts, in lexical order", []string{ctxMount, tmpMount}, func(s *strings.Builder) {
		s.WriteString("for script in /ctx/build_files/*.sh; do\n")
		s.WriteString("    [ -e \"$script\" ] || continue\n")
		s.WriteString("    echo \"remora: running $script\"\n")
		s.WriteString("    bash \"$script\"\n")
		s.WriteString("done\n")
	})

	// Labels bootc could read to show what a local image is built on, as
	// proposed in https://forge.fedoraproject.org/atomic/tracker/issues/4.
	fmt.Fprintf(&b, "LABEL io.github.bootc-dev.local.remote-base-ref=%q \\\n    io.github.bootc-dev.local.builder=\"remora\"\n\n", TrackedRef(base))

	b.WriteString("RUN bootc container lint\n")
	return b.String(), nil
}

// TrackedRef is the image name a pinned base follows: base without its
// digest, when a tag is left to follow.
func TrackedRef(base string) string {
	name, _, pinned := strings.Cut(base, "@")
	if pinned && strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		return name
	}
	return base
}

// supporting lists the package managers for which has is true.
func supporting(has func(pm) bool) string {
	var names []string
	for _, name := range SupportedPMs() {
		if has(pms[name]) {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

// writeRun emits one heredoc RUN layer with the given mounts and body.
// Debian and Alpine use dash/ash as /bin/sh, which reject `set -o pipefail`,
// so enable pipefail only when the container's shell supports it.
func writeRun(b *strings.Builder, comment string, mounts []string, body func(*strings.Builder)) {
	fmt.Fprintf(b, "# %s\n", comment)
	fmt.Fprintf(b, "RUN %s <<'REMORA_EOF'\n", strings.Join(mounts, " \\\n    "))
	b.WriteString("set -eu\n")
	b.WriteString("(set -o pipefail 2>/dev/null) && set -o pipefail || true\n\n")
	body(b)
	b.WriteString("REMORA_EOF\n\n")
}
