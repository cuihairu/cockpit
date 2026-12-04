//go:build !darwin

package rpc

import "fmt"

// launchd service management stub (service-design.md D10.5): compile placeholder on non-darwin platforms.
// On the normal path the detection gating (agent.go reports the launchd capability only on GOOS=darwin)
// never registers this provider at all; Call is the defense layer's explicit error.
type LaunchdServiceProvider struct{}

func NewLaunchdServiceProvider() *LaunchdServiceProvider {
	return &LaunchdServiceProvider{}
}

func (p *LaunchdServiceProvider) Type() string { return "service" }

func (p *LaunchdServiceProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	return nil, fmt.Errorf("launchd service backend requires a darwin agent build")
}
