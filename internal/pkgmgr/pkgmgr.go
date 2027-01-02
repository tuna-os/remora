// Package pkgmgr owns the set of package-manager families remora supports.
//
// Each family's behaviour lives with the package that needs it: the install
// recipe in internal/generate, the shimmed commands in internal/shim,
// detection in internal/host. This package only names the families, so that
// adding one is a change every one of those sites is tested against.
package pkgmgr

// families is the canonical, ordered list. Order is user-visible: it is the
// order error messages and documentation list the families in.
var families = []string{"dnf", "zypper", "pacman", "apt", "portage", "apk"}

// Families returns the supported package-manager families, in canonical
// order. The caller owns the returned slice.
func Families() []string {
	return append([]string(nil), families...)
}

// RPMDBCopyUp is shell that makes an image's rpm database writable inside a
// container. The database lives in a lower overlayfs layer, and rpm's sqlite
// backend needs an atomic rename to write, which fails there ("database disk
// image is malformed"). It is copied up into the writable layer before dnf
// touches it. The location is resolved from rpm itself (/usr/share/rpm on
// rpm-ostree/bootc, /usr/lib/sysimage/rpm elsewhere) and symlinks are
// followed so the real directory is copied, not a link to the lower layer.
// See https://github.com/tuna-os/remora/issues/44.
const RPMDBCopyUp = "rpmdb_dir=\"$(readlink -f \"$(rpm --eval '%_dbpath')\")\"\n" +
	"if [ -d \"$rpmdb_dir\" ]; then\n" +
	"    cp -a \"$rpmdb_dir\" \"$rpmdb_dir.copyup\"\n" +
	"    rm -rf \"$rpmdb_dir\"\n" +
	"    mv \"$rpmdb_dir.copyup\" \"$rpmdb_dir\"\n" +
	"    rpm --rebuilddb\n" +
	"fi\n"
