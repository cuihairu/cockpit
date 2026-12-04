//go:build linux

package platform

import (
	"os"

	"github.com/cuihairu/cockpit/core/platform/linux"
)

// Compile-time assembly: GOOS decides which implementation gets wired in, zero runtime branches. The Host contract is
// assembled here, leaves only emit raw facts (primitive return values) — a leaf naming the root's Paths
// type would create an import cycle with this file.
func init() { Register(host{}) }

type host struct{ linux.Host }

func (host) Paths() Paths {
	c, d, l := linux.PathDirs()
	return Paths{ConfigDir: c, DataDir: d, LogDir: l}
}

// Services service contract (P7b): always nil — systemd service management is the systemctl argv
// business plugin channel (Commander injection keeps Linux CI testable), not a platform fact.
func (host) Services() ServiceManager { return nil }

func (host) Signals() []os.Signal { return linux.GracefulSignals() }
