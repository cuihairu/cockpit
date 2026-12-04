//go:build darwin

package platform

import (
	"os"

	"github.com/cuihairu/cockpit/core/platform/darwin"
)

// Compile-time assembly: GOOS decides which implementation gets wired in, zero runtime branches. The Host contract is
// assembled here, leaves only emit raw facts (primitive return values) — a leaf naming the root's Paths
// type would create an import cycle with this file.
func init() { Register(host{}) }

type host struct{ darwin.Host }

func (host) Paths() Paths {
	c, d, l := darwin.PathDirs()
	return Paths{ConfigDir: c, DataDir: d, LogDir: l}
}

// Services service contract (P7b): always nil — launchd interaction in the leaf is launchctl argv
// + plist directory primitives, parsing stays in the business layer to keep Linux CI testable; launchctl verb
// semantics (bootout/kickstart) are not isomorphic to the SCM's five verbs, so ServiceManager is not force-fitted.
func (host) Services() ServiceManager { return nil }

func (host) Signals() []os.Signal { return darwin.GracefulSignals() }
