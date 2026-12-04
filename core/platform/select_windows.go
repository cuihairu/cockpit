//go:build windows

package platform

import (
	"os"
	"time"

	"github.com/cuihairu/cockpit/core/platform/windows"
)

// Compile-time assembly: GOOS decides which implementation gets wired in, zero runtime branches. The Host contract is
// assembled here, leaves only emit raw facts (primitive return values) — a leaf naming the root's Paths
// type would create an import cycle with this file.
func init() { Register(host{}) }

type host struct{ windows.Host }

func (host) Paths() Paths {
	c, d, l := windows.PathDirs()
	return Paths{ConfigDir: c, DataDir: d, LogDir: l}
}

func (host) Signals() []os.Signal { return windows.GracefulSignals() }

// Services service contract (P7b): adapter from the SCM interaction layer (the leaf raw fact windows.Service)
// to the contract entity.
func (host) Services() ServiceManager { return svcMgr{} }

type svcMgr struct{}

func (svcMgr) List() ([]Service, error) {
	svcs, err := windows.List()
	if err != nil {
		return nil, err
	}
	out := make([]Service, 0, len(svcs))
	for _, s := range svcs {
		out = append(out, Service{
			Name:        s.Name,
			DisplayName: s.DisplayName,
			Status:      s.Status,
			StartType:   s.StartType,
		})
	}
	return out, nil
}

func (svcMgr) Action(name, action string, timeout time.Duration) error {
	return windows.Action(name, action, timeout)
}
