// Package shim intercepts the native package manager on a bootc host.
//
// On an image-based system `dnf install` can't modify the read-only /usr and
// dies with a confusing error. The shims live in /usr/local/bin (machine-
// local, writable /var/usrlocal on bootc systems, ahead of /usr/bin in the
// default PATH), catch only the MUTATING subcommands, and redirect the user
// to remora — offering to run the equivalent `remora install/remove`
// interactively. Every other invocation (search, info, query, ...) is
// exec'd through to the real binary, so the tools stay useful.
//
// Scripts that call the absolute /usr/bin path are unaffected, and inside
// containers/toolboxes the container's own /usr/bin wins — the shims only
// ever apply to the host session, where the native command was already
// broken.
package shim

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tuna-os/remora/internal/pkgmgr"
)

// Dir is where shims are installed.
const Dir = "/usr/local/bin"

// names returns the commands to shim for a package-manager family.
func names(pm string) []string {
	switch pm {
	case "dnf":
		return []string{"dnf", "dnf5", "yum"}
	case "zypper":
		return []string{"zypper"}
	case "pacman":
		return []string{"pacman"}
	case "apt":
		return []string{"apt", "apt-get"}
	case "portage":
		return []string{"emerge"}
	case "apk":
		return []string{"apk"}
	}
	return nil
}

func allNames() []string {
	var result []string
	for _, pm := range pkgmgr.Families() {
		for _, name := range names(pm) {
			if !slices.Contains(result, name) {
				result = append(result, name)
			}
		}
	}
	return result
}

// scanSpec describes the option syntax of one family. Long options (`--name`)
// are matched as whole words and short options are matched letter by letter,
// since short flags bundle (`apt -qs`, `-yt NAME`).
type scanSpec struct {
	// valueLong and valueShort list the options that take their value as
	// the next word (`apt --target-release bookworm`, `apt -t bookworm`),
	// so that the value is neither read as the subcommand nor passed on as
	// a package name. A short value letter ends its bundle: the rest of the
	// word is the value (`-tbookworm`), or the next word when nothing is
	// left (`-yt bookworm`). `--name=value` is one word and needs no entry.
	valueLong  string // `|`-separated long options
	valueShort string // `|`-separated letters
	// valueShortBefore and valueShortAfter list letters that take a value
	// only before the subcommand (a global option) or only after it (a
	// command option), because the same letter means something else on the
	// other side of it. zypper's `-C` is `--cache-dir DIR` before the
	// subcommand and the boolean `--capability` after it.
	valueShortBefore string // `|`-separated letters
	valueShortAfter  string // `|`-separated letters
	// readOnlyLong and readOnlyShort list the options that make a call
	// read-only (help, version, dry run, download only). Such a call works
	// on a read-only /usr and always passes through to the real binary.
	readOnlyLong  string
	readOnlyShort string
	// flagStyle marks a tool without subcommand words (pacman, emerge): the
	// operation is the first word when that starts with a dash, and every
	// other word that is not an option or its value is a package.
	flagStyle bool
	// optionalValues marks a tool whose options may take a `y`, `n`, `rdeps`
	// or numeric value as the next word (`emerge --ask n`, `-j 4`).
	optionalValues bool
	// markLong and markShort are case arms, for long options and for bundled
	// letters, that set the variable mark, which the family's dispatch reads
	// afterwards.
	mark      string
	markLong  string
	markShort string
}

// The value lists below come from the tools' own option tables: dnf5
// (`dnf5 <command> --help`), dnf4 (dnf/cli/option_parser.py), apt
// (apt-private/private-cmndline.cc), zypper(8), apk(8) of apk-tools 3, pacman
// (src/pacman/pacman.c) and portage (lib/_emerge/main.py).
var scanSpecs = map[string]scanSpec{
	"dnf": {
		valueLong: "--config|--exclude|--excludepkgs|--enablerepo|--disablerepo|--enable-repo|--disable-repo|--repo|--repoid|--setopt|--setvar|" +
			"--installroot|--releasever|--releasever-major|--releasever-minor|--forcearch|--debuglevel|--errorlevel|--randomwait|" +
			"--disableplugin|--enableplugin|--disable-plugin|--enable-plugin|--disableexcludes|--disableexcludepkgs|--color|--rpmverbosity|" +
			"--from-repo|--installed-from-repo|--from-vendor|--comment|--destdir|--downloaddir|--store|--limit|--dump-repo-config|--repofrompath|" +
			"--advisory|--advisories|--advisory-severities|--bz|--bzs|--cve|--cves|--sec-severity|--secseverity|" +
			"--allow-vendor-change-to|--allow-vendor-change-from|--allow-vendor-change-for-pkgs|--with-vendor-policy|--disable-vendor-policy-source",
		valueShort:    "c|x|d|e|R",
		readOnlyLong:  "--help|--version|--assumeno|--downloadonly|--dry-run",
		readOnlyShort: "h",
	},
	"zypper": {
		valueLong: "--config|--table-style|--reposd-dir|--servicesd-dir|--cache-dir|--raw-cache-dir|--solv-cache-dir|--pkg-cache-dir|--userdata|" +
			"--plus-repo|--plus-content|--releasever|--root|--installroot|--solver-focus|" +
			"--repo|--type|--from|--download|--filter-version-change|--priority",
		valueShort:       "c|p|s",
		valueShortBefore: "C|R|D",
		valueShortAfter:  "r|t",
		readOnlyLong:     "--help|--version|--dry-run|--download-only",
		readOnlyShort:    "h|V|D|d",
	},
	"apt": {
		valueLong: "--option|--config-file|--target-release|--default-release|--snapshot|--solver|--planner|--comment|--error-on|" +
			"--host-architecture|--build-profiles|--with-source|--cli-version",
		valueShort:    "o|c|t|S|a|P|e",
		readOnlyLong:  "--help|--version|--simulate|--just-print|--dry-run|--recon|--no-act|--assume-no|--print-uris|--download-only",
		readOnlyShort: "h|v|s|d",
	},
	"apk": {
		valueLong: "--root|--repository|--repository-config|--virtual|--keys-dir|--repositories-file|--arch|--cache-dir|--cache-max-age|" +
			"--preupgrade-depends|--progress-fd|--timeout|--uvol-manager|--wait",
		valueShort:    "p|X|t|A",
		readOnlyLong:  "--help|--version|--simulate",
		readOnlyShort: "h|V|s",
	},
	// pacman's letters depend on the operation: `-s` and friends turn `-S`
	// into a query, while `-Rs` is a recursive removal.
	"pacman-install": {
		valueLong:     pacmanValueLong,
		valueShort:    "b|r",
		mark:          "upgrade",
		markLong:      `--sysupgrade) upgrade=1; continue ;;`,
		markShort:     `u) upgrade=1; noisy=1 ;;`,
		readOnlyLong:  "--help|--version|--print|--print-format|--print-format=*|--downloadonly|--search|--info|--list|--groups|--clean",
		readOnlyShort: "h|V|p|w|s|i|l|g|c",
		flagStyle:     true,
	},
	"pacman-remove": {
		valueLong:     pacmanValueLong,
		valueShort:    "b|r",
		readOnlyLong:  "--help|--version|--print|--print-format|--print-format=*",
		readOnlyShort: "h|V|p",
		flagStyle:     true,
	},
	// Besides the read-only options, portage lists the other actions, so that
	// `emerge vim --unmerge` is not offered as an install. `--deselect` (`-W`)
	// is only marked: it is an action of its own unless the call is a removal.
	"portage": {
		valueLong: "--accept-properties|--accept-restrict|--autounmask-backtrack|--autounmask-license|--autounmask-use|--backtrack|" +
			"--buildpkg-exclude|--color|--complete-graph-if-new-use|--complete-graph-if-new-ver|--config-root|--dynamic-deps|--exclude|" +
			"--getbinpkg-exclude|--getbinpkg-include|--ignore-built-slot-operator-deps|--ignore-soname-deps|--implicit-system-deps|" +
			"--jobs-tmpdir-require-free-gb|--merge-wait-scope|--misspell-suggestions|--pkg-format|--prefix|--quickpkg-direct|" +
			"--quickpkg-direct-root|--rebuild-exclude|--rebuild-ignore|--rebuilt-binaries-timestamp|--regex-search-auto|--reinstall|" +
			"--reinstall-atoms|--root|--search-index|--search-similarity|--sync-submodule|--sysroot|--usepkg-exclude|--usepkg-include|" +
			"--useoldpkg-atoms|--with-bdeps|--with-bdeps-auto",
		valueShort: "X",
		readOnlyLong: "--help|--version|--pretend|--fetchonly|--fetch-all-uri|--check-news|--clean|--config|--depclean|--info|--list-sets|" +
			"--metadata|--moo|--prune|--rage-clean|--regen|--resume|--search|--searchdesc|--status|--sync|--unmerge",
		readOnlyShort:  "h|V|p|f|F|c|C|P|r|s|S",
		mark:           "deselect",
		markLong:       `--deselect|--deselect=y) deselect=1; dropped="$dropped $a"; continue ;;`,
		markShort:      `W) deselect=1; noisy=1 ;;`,
		flagStyle:      true,
		optionalValues: true,
	},
}

const pacmanValueLong = "--arch|--ask|--assume-installed|--cachedir|--color|--config|--dbpath|--gpgdir|--hookdir|--ignore|--ignoregroup|" +
	"--logfile|--overwrite|--root|--sysroot"

// scanTemplate is the option scan of the shims. The @NAME@
// placeholders are filled from a scanSpec.
const scanTemplate = `sub=@SUB@
keep=
dropped=
opt=
dd=
pass=
@MARK@@PREV@i=0
for a in "$@"; do
    i=$((i + 1))
@SKIPOP@    if [ -n "$opt" ]; then
        dropped="$dropped $opt $a"
        opt=
        continue
    fi
    if [ -z "$dd" ]; then
@OPTIONAL@        case "$a" in
        --) dd=1; continue ;;
        @ROLONG@) pass=1; break ;;
        @VALLONG@) opt=$a; continue ;;
        --yes|--assumeyes|--assume-yes|--quiet) continue ;;
        @MARKLONG@
        --*) dropped="$dropped $a"; continue ;;
        -?*)
            rest=${a#-}
            noisy=
            take=
            while [ -n "$rest" ]; do
                l=${rest%"${rest#?}"}
                rest=${rest#?}
@POSITION@                case "$l" in
                @ROSHORT@) pass=1; break ;;
                @VALSHORT@) noisy=1; [ -n "$rest" ] || take=1; break ;;
                y|q) ;;
                @MARKSHORT@
                *) noisy=1 ;;
                esac
            done
            [ -z "$pass" ] || break
            if [ -n "$take" ]; then
                opt=$a
            elif [ -n "$noisy" ]; then
                dropped="$dropped $a"
            fi
            continue ;;
        esac
    fi
    if [ -z "$sub" ]; then sub=$a; else case "$a" in -*) dropped="$dropped $a";; *) keep="$keep $i";; esac; fi
done
[ -z "$pass" ] || sub=
`

// scan renders the shell that sorts the words of a call: for a
// subcommand-style tool the subcommand is the first word that is not an option
// or an option's value, so `dnf -y install vim` and `apt -t bookworm install
// vim` are installs. It sets:
//
//	sub      the subcommand (any non-empty word for a flagStyle tool), empty
//	         when the call must pass through
//	keep     the 1-based positions of the words that are package arguments
//	dropped  the options remora cannot take, for the notice to the user
//
// A `--` ends option parsing: later words are not matched against any option,
// and `--` itself is not passed on. A dash-leading word after both `--` and the
// subcommand is still added to dropped, not keep, because remora cannot take a
// package name that starts with '-'.
func (s scanSpec) scan() string {
	var sub, skipOp, mark, prev, optional string
	if s.mark != "" {
		mark = s.mark + "=\n"
	}
	if s.flagStyle {
		sub = "flag"
		skipOp = "    [ \"$i\" -gt 1 ] || case \"$a\" in -*) continue ;; esac\n"
	}
	if s.optionalValues {
		prev = "prev=\n"
		optional = `        last=$prev
        prev=$a
        case "$last" in
        -*) case "$a" in
            y|n|rdeps)
                [ "$a" != n ] || case "$last" in --deselect|-W|-[!-]*W) deselect= ;; esac
                dropped="$dropped $a"; continue ;;
            text|json)
                [ "$last" != --circular-deps-report ] || { dropped="$dropped $a"; continue; } ;;
            *[!0-9.]*) ;;
            *) dropped="$dropped $a"; continue ;;
            esac ;;
        esac
`
	}
	return strings.NewReplacer(
		"@SUB@", sub,
		"@SKIPOP@", skipOp,
		"@MARK@", mark,
		"@PREV@", prev,
		"@OPTIONAL@", optional,
		"@POSITION@", s.positionCases(),
		"@ROLONG@", s.readOnlyLong,
		"@VALLONG@", s.valueLong,
		"@ROSHORT@", s.readOnlyShort,
		"@VALSHORT@", s.valueShort,
		"@MARKLONG@", s.markLong,
		"@MARKSHORT@", s.markShort,
	).Replace(scanTemplate)
}

// positionCases renders the letters whose meaning depends on which side of
// the subcommand they are on, or nothing when the family has none. The cases
// run before the read-only letters, so zypper's `-D` is `--reposd-dir DIR`
// before the subcommand and the read-only `--dry-run` after it.
func (s scanSpec) positionCases() string {
	const take = `noisy=1; [ -n "$rest" ] || take=1; break ;;`
	var b strings.Builder
	if s.valueShortBefore != "" {
		fmt.Fprintf(&b, "                if [ -z \"$sub\" ]; then\n                    case \"$l\" in\n                    %s) %s\n                    esac\n                fi\n", s.valueShortBefore, take)
	}
	if s.valueShortAfter != "" {
		fmt.Fprintf(&b, "                if [ -n \"$sub\" ]; then\n                    case \"$l\" in\n                    %s) %s\n                    esac\n                fi\n", s.valueShortAfter, take)
	}
	return b.String()
}

// keepPackageArgs rebuilds "$@" from the words that scan marked in keep.
// remora takes package names only, so the subcommand and every option are
// gone.
const keepPackageArgs = `n=$#
i=0
while [ "$i" -lt "$n" ]; do
    i=$((i + 1))
    a=$1
    shift
    case " $keep " in
    *" $i "*) set -- "$@" "$a" ;;
    esac
done
if [ -n "$dropped" ]; then
    echo "remora does not take options, so these are not passed on:$dropped" >&2
fi`

// Script renders the shim for one command of a package-manager family.
func Script(pm, name string) (string, error) {
	var dispatch string
	switch pm {
	case "dnf", "zypper", "apt":
		// Subcommand-style tools. Map mutating subcommands to remora verbs.
		dispatch = scanSpecs[pm].scan() + `case "$sub" in
install|in) op=install ;;
remove|rm|erase|purge|autoremove) op=remove ;;
upgrade|up|update|dist-upgrade|full-upgrade|dup) op=build ;;
*) op= ;;
esac`
	case "pacman":
		// Flag-style: -S… installs, -R… removes, -S…u… upgrades. The letters
		// of a bundle come in any order and may repeat. A modifier that is
		// not listed here (-Ss, -Sw, -Rp, ...) passes the call through.
		dispatch = `case "${1:-}" in
--*) op= ;;
-*S*) op=install
    case "${1#-}" in
    *[!Syu]*) op= ;;
    *u*) op=build ;;
    esac ;;
-*R*) op=remove
    case "${1#-}" in
    *[!Rcnsud]*) op= ;;
    esac ;;
*) op= ;;
esac
case "$op" in
remove)
` + scanSpecs["pacman-remove"].scan() + `;;
*)
` + scanSpecs["pacman-install"].scan() + `;;
esac
[ -n "$sub" ] || op=
# "-S -u" is "-Su". Without a package there is nothing to suggest.
if [ "$op" = install ]; then
    if [ -n "$upgrade" ]; then
        op=build
    elif [ -z "$keep" ]; then
        op=
    fi
fi`
	case "portage":
		// emerge's default action installs; a bare atom means install,
		// explicit flags select remove/upgrade, other flags pass through
		// (--search, --pretend, --info, ...).
		dispatch = `case "${1:-}" in
--unmerge|-C|--depclean|-c) op=remove ;;
--sync|--update|-u|-uDN|-avuDN) op=build ;;
-*|"") op= ;;
*) op=install ;;
esac
` + scanSpecs[pm].scan() + `[ -n "$sub" ] || op=
[ -z "$deselect" ] || [ "$op" = remove ] || op=`
	case "apk":
		dispatch = scanSpecs[pm].scan() + `case "$sub" in
add) op=install ;;
del) op=remove ;;
upgrade) op=build ;;
*) op= ;;
esac`
	default:
		return "", fmt.Errorf("no shim for package manager %q", pm)
	}

	return fmt.Sprintf(`#!/bin/sh
# remora shim for %[1]s — generated by remora, remove with: remora shims --remove
# Mutating package operations can't touch the read-only /usr of a bootc
# system; they go through remora (local layering) instead. Everything else
# passes through to the real %[1]s.
real=""
for p in /usr/bin/%[1]s /usr/sbin/%[1]s /sbin/%[1]s /bin/%[1]s; do
    [ -x "$p" ] && { real="$p"; break; }
done
[ -n "$real" ] || { echo "remora shim: real %[1]s not found" >&2; exit 127; }

%[2]s

if [ -z "$op" ]; then
    exec "$real" "$@"
fi
%[3]s
if [ "$op" = build ]; then
    # remora build takes no arguments. Whatever the user passed to the
    # package manager (--noconfirm, @world, package names) means nothing to it.
    set --
fi

echo "This is a bootc (image-based) system: /usr is read-only, so '%[1]s' cannot change packages here." >&2
if [ "$op" != build ] && [ "$#" -eq 0 ]; then
    # remora rejects an empty package list, so there is nothing to run.
    echo "remora needs package names: remora $op PKG..." >&2
    exit 1
fi
if [ "$op" = build ]; then
    echo "System updates are image updates. To rebuild your layered image on the newest base:" >&2
    echo "  remora build" >&2
else
    echo "Package changes are layered onto your image with remora:" >&2
    echo "  remora $op $*" >&2
fi
if [ -t 0 ] && [ -t 2 ]; then
    printf 'Run that now? [y/N] ' >&2
    read -r ans
    case "$ans" in
    y|Y|yes|YES) exec remora "$op" "$@" ;;
    esac
fi
exit 1
`, name, dispatch, keepPackageArgs), nil
}

// Install writes the shims for pm into dir (Dir in production). It refuses
// to overwrite files it didn't generate.
func Install(dir, pm string) ([]string, error) {
	cmds := names(pm)
	if cmds == nil {
		return nil, fmt.Errorf("no shims defined for package manager %q", pm)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// Preflight the desired paths before changing anything. Installation is a
	// reconciliation operation, but it must never remove an old shim and then
	// discover that a foreign file prevents installing the replacement set.
	for _, name := range cmds {
		path := filepath.Join(dir, name)
		if data, err := os.ReadFile(path); err == nil && !isOurs(data) {
			return nil, fmt.Errorf("%s exists and is not a remora shim; not overwriting", path)
		}
	}
	for _, name := range allNames() {
		if slices.Contains(cmds, name) {
			continue
		}
		path := filepath.Join(dir, name)
		if data, err := os.ReadFile(path); err == nil && isOurs(data) {
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		}
	}
	var installed []string
	for _, name := range cmds {
		path := filepath.Join(dir, name)
		script, err := Script(pm, name)
		if err != nil {
			return installed, err
		}
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			return installed, err
		}
		installed = append(installed, path)
	}
	return installed, nil
}

// Remove deletes every remora-generated shim from dir, regardless of which
// package-manager family is active. Files that aren't remora shims are left
// alone.
func Remove(dir string) ([]string, error) {
	var removed []string
	for _, name := range allNames() {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil || !isOurs(data) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, err
		}
		removed = append(removed, path)
	}
	return removed, nil
}

func isOurs(data []byte) bool {
	return strings.Contains(string(data), "remora shim for")
}
