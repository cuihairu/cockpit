//go:build !linux && !darwin && !windows

package platform

import (
	"os"

	"github.com/cuihairu/cockpit/core/platform/other"
)

// Compile-time assembly: GOOS decides which implementation registers, zero runtime
// branching. The Host contract is assembled here; leaves only produce raw facts
// (primitive values) -- a leaf naming the root's Paths type would cycle with this file's import.
func init() { Register(host{}) }

type host struct{ other.Host }

func (host) Paths() Paths {
	c, d, l := other.PathDirs()
	return Paths{ConfigDir: c, DataDir: d, LogDir: l}
}

// Services service mounting contract (P7b): always nil -- no native service management.
func (host) Services() ServiceManager { return nil }

func (host) Signals() []os.Signal { return other.GracefulSignals() }
