// Package bootc wraps queries and mutations against the bootc deployment.
package bootc

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"time"
)

// Deployment describes one slot in `bootc status --json`.
type Deployment struct {
	Image       string
	Transport   string
	ImageDigest string
}

// Status is the subset of `bootc status --json` remora inspects.
type Status struct {
	Staged         *Deployment
	Booted         *Deployment
	Rollback       *Deployment
	RollbackQueued bool
}

// StagedOrBootedDigest returns the digest of the image the system will next
// boot: the staged deployment if there is one, otherwise the booted one.
func (s Status) StagedOrBootedDigest() string {
	if s.Staged != nil && s.Staged.ImageDigest != "" {
		return s.Staged.ImageDigest
	}
	if s.Booted != nil {
		return s.Booted.ImageDigest
	}
	return ""
}

type rawDeployment struct {
	Image struct {
		Image struct {
			Image     string `json:"image"`
			Transport string `json:"transport"`
		} `json:"image"`
		ImageDigest string `json:"imageDigest"`
	} `json:"image"`
}

func (r *rawDeployment) toDeployment() *Deployment {
	if r == nil {
		return nil
	}
	return &Deployment{
		Image:       r.Image.Image.Image,
		Transport:   r.Image.Image.Transport,
		ImageDigest: r.Image.ImageDigest,
	}
}

// GetStatus queries `bootc status --json` and parses the deployment slots.
func GetStatus() (Status, error) {
	out, err := exec.Command("bootc", "status", "--json").Output()
	if err != nil {
		return Status{}, fmt.Errorf("bootc status (is this a bootc system?): %w", err)
	}
	return parseStatus(out)
}

func parseStatus(statusJSON []byte) (Status, error) {
	var raw struct {
		Status struct {
			Staged         *rawDeployment `json:"staged"`
			Booted         *rawDeployment `json:"booted"`
			Rollback       *rawDeployment `json:"rollback"`
			RollbackQueued bool           `json:"rollbackQueued"`
		} `json:"status"`
	}
	if err := json.Unmarshal(statusJSON, &raw); err != nil {
		return Status{}, fmt.Errorf("parsing bootc status: %w", err)
	}
	return Status{
		Staged:         raw.Status.Staged.toDeployment(),
		Booted:         raw.Status.Booted.toDeployment(),
		Rollback:       raw.Status.Rollback.toDeployment(),
		RollbackQueued: raw.Status.RollbackQueued,
	}, nil
}

// BootedImage returns the image ref the system is currently booted from,
// via bootc status --json.
func BootedImage() (string, error) {
	out, err := exec.Command("bootc", "status", "--json").Output()
	if err != nil {
		return "", fmt.Errorf("bootc status (is this a bootc system?): %w", err)
	}
	return parseBootedImage(out)
}

func parseBootedImage(statusJSON []byte) (string, error) {
	st, err := parseStatus(statusJSON)
	if err != nil {
		return "", err
	}
	if st.Booted == nil || st.Booted.Image == "" {
		return "", fmt.Errorf("bootc status reports no booted image")
	}
	return st.Booted.Image, nil
}

// BootedImageDigest returns the image ref and digest the system is booted
// from. The digest is what makes a base pin reproducible: a tag moves, a
// digest does not.
func BootedImageDigest() (ref, digest string, err error) {
	out, err := exec.Command("bootc", "status", "--json").Output()
	if err != nil {
		return "", "", fmt.Errorf("bootc status (is this a bootc system?): %w", err)
	}
	return parseBootedImageDigest(out)
}

func parseBootedImageDigest(statusJSON []byte) (string, string, error) {
	st, err := parseStatus(statusJSON)
	if err != nil {
		return "", "", err
	}
	if st.Booted == nil || st.Booted.Image == "" {
		return "", "", fmt.Errorf("bootc status reports no booted image")
	}
	return st.Booted.Image, st.Booted.ImageDigest, nil
}

func buildBootcSwitchArgs(ref string, apply bool, softReboot string) []string {
	args := []string{"switch", "--transport=containers-storage"}
	if apply {
		args = append(args, "--apply")
	}
	if softReboot != "" {
		args = append(args, "--soft-reboot="+softReboot)
	}
	args = append(args, ref)
	return args
}

// BootcSwitch rebases the system onto ref. ref should carry a digest so that
// bootc sees a distinct target even when the tag is unchanged.
func BootcSwitch(ref string, apply bool, softReboot string) error {
	start := time.Now()
	args := buildBootcSwitchArgs(ref, apply, softReboot)
	slog.Debug("starting bootc switch", "phase", "bootc.switch", "ref", ref, "apply", apply, "soft_reboot", softReboot)
	cmd := exec.Command("bootc", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		slog.Debug("bootc switch failed",
			"phase", "bootc.switch",
			"ref", ref,
			"error_category", "bootc_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return fmt.Errorf("bootc switch to %s: %w", ref, err)
	}
	slog.Debug("completed bootc switch", "phase", "bootc.switch", "ref", ref, "duration_ms", time.Since(start).Milliseconds())
	return nil
}

// BootcRollback queues the previous bootc deployment for the next boot.
func BootcRollback() error {
	cmd := exec.Command("bootc", "rollback")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// StagedOrBootedDigest returns the digest of the image the system will next
// boot: the staged deployment if there is one, otherwise the booted one.
// remora compares a freshly built image against this to decide whether a
// switch would change anything.
func StagedOrBootedDigest() (string, error) {
	out, err := exec.Command("bootc", "status", "--json").Output()
	if err != nil {
		return "", fmt.Errorf("bootc status: %w", err)
	}
	return parseStagedOrBootedDigest(out)
}

func parseStagedOrBootedDigest(statusJSON []byte) (string, error) {
	st, err := parseStatus(statusJSON)
	if err != nil {
		return "", err
	}
	return st.StagedOrBootedDigest(), nil
}
