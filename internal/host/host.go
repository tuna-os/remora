// Package host handles package-manager detection and systemd operations.
// It also detects package managers in the running base image.
package host

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"
)

// DetectPM picks the package manager for the running system. The booted
// image is the base image, so inspecting the host is inspecting the base.
func DetectPM() (string, error) {
	start := time.Now()
	pm, err := detectPM(osReleaseID(), binaryExists)
	if err != nil {
		slog.Debug("host package manager detection failed",
			"phase", "pm.detect",
			"error_category", "pm_detect_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return "", err
	}
	slog.Debug("detected host package manager",
		"phase", "pm.detect",
		"pm", pm,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return pm, nil
}

// detectPM prefers an actual package-manager binary over os-release
// heuristics; os-release breaks ties for derivatives.
func detectPM(osID string, exists func(string) bool) (string, error) {
	switch {
	case exists("dnf5") || exists("dnf"):
		return "dnf", nil
	case exists("zypper"):
		return "zypper", nil
	case exists("pacman"):
		return "pacman", nil
	case exists("apt-get"):
		return "apt", nil
	case exists("emerge"):
		return "portage", nil
	case exists("apk"):
		return "apk", nil
	}
	switch osID {
	case "fedora", "rhel", "centos", "almalinux", "rocky":
		return "dnf", nil
	case "opensuse", "opensuse-tumbleweed", "opensuse-leap", "sles":
		return "zypper", nil
	case "arch", "cachyos", "manjaro":
		return "pacman", nil
	case "debian", "ubuntu":
		return "apt", nil
	case "gentoo":
		return "portage", nil
	case "alpine", "postmarketos":
		return "apk", nil
	}
	return "", fmt.Errorf("could not detect package manager (os-release ID=%q); set package_manager in remora.yaml", osID)
}

func binaryExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func osReleaseID() string {
	return osReleaseIDFromPath("/etc/os-release")
}

func osReleaseIDFromPath(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return parseOSReleaseID(data)
}

func parseOSReleaseID(data []byte) string {
	for _, line := range strings.Split(string(data), "\n") {
		if after, ok := strings.CutPrefix(line, "ID="); ok {
			return strings.Trim(after, `"`)
		}
	}
	return ""
}

// UupdPresent reports whether uupd (Universal Blue's updater) is installed.
func UupdPresent() bool {
	return exec.Command("systemctl", "cat", "--", "uupd.service").Run() == nil
}

// Systemctl runs systemctl with args, streaming output.
func Systemctl(args ...string) error {
	start := time.Now()
	cmd := exec.Command("systemctl", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if err != nil {
		slog.Debug("systemctl failed",
			"phase", "systemd",
			"args", strings.Join(args, " "),
			"error_category", "systemd_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		if len(args) > 0 {
			return fmt.Errorf("systemctl %s: %w", args[0], err)
		}
		return fmt.Errorf("systemctl: %w", err)
	}
	slog.Debug("ran systemctl",
		"phase", "systemd",
		"args", strings.Join(args, " "),
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return nil
}

// imageProbe is the script run inside the base image. It reports the first
// package-manager binary on PATH and the os-release ID, which is exactly the
// pair detectPM needs — the same contract used for the host, sourced from
// the image instead.
const imageProbe = `. /etc/os-release 2>/dev/null || true
for b in dnf5 dnf zypper pacman apt-get emerge apk; do
  command -v "$b" >/dev/null 2>&1 && { echo "bin=$b"; break; }
done
echo "id=${ID:-}"`

// DetectPMInImage probes the base image itself for its package manager,
// rather than inferring it from the host. The two only agree when the base
// image is the booted image; an explicit `base:` in the manifest can be any
// distribution at all, so asking the host would happily generate a
// Containerfile that runs dnf inside an apt image.
func DetectPMInImage(image string) (string, error) {
	start := time.Now()
	out, err := exec.Command("podman", "run", "--rm", "--entrypoint", "", image, "sh", "-c", imageProbe).Output()
	if err != nil {
		slog.Debug("image package manager probe failed",
			"phase", "pm.probe",
			"image", image,
			"error_category", "pm_detect_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return "", fmt.Errorf("probing %s for its package manager: %w", image, err)
	}
	pm, err := parseImageProbe(out)
	if err != nil {
		slog.Debug("image package manager probe unrecognized",
			"phase", "pm.probe",
			"image", image,
			"error_category", "pm_detect_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return "", err
	}
	slog.Debug("probed image package manager",
		"phase", "pm.probe",
		"image", image,
		"pm", pm,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return pm, nil
}

// parseImageProbe turns imageProbe's output into a package-manager name.
// Split out from DetectPMInImage so the classification is testable without
// a container runtime.
func parseImageProbe(out []byte) (string, error) {
	var bin, osID string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "bin="); ok {
			bin = after
		}
		if after, ok := strings.CutPrefix(line, "id="); ok {
			osID = strings.Trim(after, `"`)
		}
	}
	return detectPM(osID, func(name string) bool { return name == bin })
}
