package server

import (
	"fmt"
	"regexp"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Upgrade/rollback decision pure functions (P0 Agent fourth slice, see
// docs/design/agent-upgrade-rollback.md §3.3 health window/rollback success conditions). All unit-testable, no DB access.

// DefaultUpgradeHealthWindow default health window (design §3.3: 120s).
const DefaultUpgradeHealthWindow = 120 * time.Second

// upgradeHealthWindow reads the configured window (<=0 falls back to default).
func (s *Server) upgradeHealthWindow() time.Duration {
	if s.cfg == nil || s.cfg.Upgrade == nil || s.cfg.Upgrade.HealthWindowS <= 0 {
		return DefaultUpgradeHealthWindow
	}
	return time.Duration(s.cfg.Upgrade.HealthWindowS) * time.Second
}

// upgradeMaxArtifactBytes artifact size upper bound (config maxArtifactMB, default 256MB).
func (s *Server) upgradeMaxArtifactBytes() int64 {
	const def = 256 << 20
	if s.cfg == nil || s.cfg.Upgrade == nil || s.cfg.Upgrade.MaxArtifactMB <= 0 {
		return def
	}
	return int64(s.cfg.Upgrade.MaxArtifactMB) << 20
}

// versionFormatRe semver-lite format (v? dot-separated numeric segments), for artifact version validation.
var versionFormatRe = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+)*$`)

// ValidUpgradeVersion version is parseable (semver-lite format).
func ValidUpgradeVersion(v string) bool {
	return versionFormatRe.MatchString(v)
}

// validateArtifactMeta artifact metadata validation (design §3.1): version parseable,
// min_version satisfied, size positive and bounded, sha256 is 64-char hex. Returns human-readable errors.
func validateArtifactMeta(version, minVersion, sha256 string, size, maxBytes int64) error {
	if !ValidUpgradeVersion(version) {
		return fmt.Errorf("invalid version %q (want semver-lite, e.g. 1.2.0)", version)
	}
	if minVersion != "" && !ValidUpgradeVersion(minVersion) {
		return fmt.Errorf("invalid min_version %q", minVersion)
	}
	if !protocol.VersionSatisfies(version, minVersion) {
		return fmt.Errorf("version %q does not satisfy min_version %q", version, minVersion)
	}
	if size <= 0 {
		return fmt.Errorf("artifact is empty")
	}
	if maxBytes > 0 && size > maxBytes {
		return fmt.Errorf("artifact %d bytes exceeds limit %d", size, maxBytes)
	}
	if len(sha256) != 64 {
		return fmt.Errorf("invalid sha256 length %d (want 64)", len(sha256))
	}
	for i := 0; i < len(sha256); i++ {
		c := sha256[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return fmt.Errorf("invalid sha256 (non-hex char at %d)", i)
		}
	}
	return nil
}

// upgradeNextStatus pure decision: returns (next status, reason); ("", "") = keep current state.
//
//   - planned -> deploying: artifact already validated at creation, reconcile arms the intent.
//   - deploying: agent reports target version -> verifying; unchanged within the window stays;
//     window expired and still on the original version -> rolled_back (rollback condition "version still original" hit,
//     agent already on the original version means rollback succeeded); window expired and agent offline/unexpected version -> failed.
//   - verifying: capability contract failure -> rolled_back; stable at the target version for a full window ->
//     succeeded; agent back to the original version -> rolled_back; agent offline/unexpected -> failed.
func upgradeNextStatus(u *storage.AgentUpgrade, agentVersion string, window time.Duration, now time.Time, capOK bool) (string, string) {
	switch u.Status {
	case storage.UpgradeStatusPlanned:
		return storage.UpgradeStatusDeploying, "artifact verified, intent armed"
	case storage.UpgradeStatusDeploying:
		switch {
		case agentVersion == u.ToVersion:
			return storage.UpgradeStatusVerifying, "agent reports target version"
		case agentVersion == "":
			if u.DeployedAt != nil && now.Sub(*u.DeployedAt) > window {
				return storage.UpgradeStatusFailed, "health window expired without agent re-registration"
			}
		case agentVersion == u.FromVersion:
			if u.DeployedAt != nil && now.Sub(*u.DeployedAt) > window {
				return storage.UpgradeStatusRolledBack, "window expired, agent still on original version"
			}
		default:
			if u.DeployedAt != nil && now.Sub(*u.DeployedAt) > window {
				return storage.UpgradeStatusFailed, "unexpected version reported during deploy"
			}
		}
	case storage.UpgradeStatusVerifying:
		switch {
		case !capOK:
			return storage.UpgradeStatusRolledBack, "capability contract check failed after upgrade"
		case agentVersion == u.ToVersion:
			if u.VerifiedAt != nil && now.Sub(*u.VerifiedAt) >= window {
				return storage.UpgradeStatusSucceeded, "health window passed at target version"
			}
		case agentVersion == u.FromVersion:
			return storage.UpgradeStatusRolledBack, "agent reverted to original version"
		case agentVersion == "":
			if u.VerifiedAt != nil && now.Sub(*u.VerifiedAt) > window {
				return storage.UpgradeStatusFailed, "agent offline during health window"
			}
		default:
			return storage.UpgradeStatusFailed, "unexpected version during verification"
		}
	}
	return "", ""
}

// upgradeCapabilityOK whether the agent-reported capabilities satisfy the contract required by the intent (empty requirement = true).
func upgradeCapabilityOK(reported []storage.Capability, required []string) bool {
	if len(required) == 0 {
		return true
	}
	have := map[string]bool{}
	for _, c := range reported {
		have[c.Type] = true
	}
	for _, r := range required {
		if !have[r] {
			return false
		}
	}
	return true
}
