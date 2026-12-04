package detector

import (
	"bytes"
	"os"
	"os/exec"
	"strings"

	"github.com/cuihairu/cockpit/internal/protocol"
)

func init() {
	Register(&OpenWrtDetector{})
}

// Detection paths are package-level variables only so tests can inject them (cov_* tests point at temp files);
// the defaults are the production values.
var (
	openwrtReleasePath = "/etc/openwrt_release"
	ubusBinPath        = "/bin/ubus"
	opkgBinPath        = "/bin/opkg"
)

// OpenWrtDetector detects OpenWrt
type OpenWrtDetector struct{}

// Name returns the detector name
func (d *OpenWrtDetector) Name() string {
	return "openwrt"
}

// Priority is the detection priority (checked first)
func (d *OpenWrtDetector) Priority() int {
	return 5
}

// Detect detects an OpenWrt environment
func (d *OpenWrtDetector) Detect() (*protocol.Capability, error) {
	// 1. check /etc/openwrt_release
	if _, err := os.Stat(openwrtReleasePath); err == nil {
		return d.readOpenWrtRelease()
	}

	// 2. check the ubus tool
	if _, err := os.Stat(ubusBinPath); err == nil {
		return &protocol.Capability{
			Type: "openwrt",
			Metadata: map[string]any{
				"detection": "ubus",
			},
		}, nil
	}

	// 3. check the opkg package manager
	if _, err := os.Stat(opkgBinPath); err == nil {
		return &protocol.Capability{
			Type: "openwrt",
			Metadata: map[string]any{
				"detection": "opkg",
			},
		}, nil
	}

	return nil, nil
}

// readOpenWrtRelease reads OpenWrt version info
func (d *OpenWrtDetector) readOpenWrtRelease() (*protocol.Capability, error) {
	data, err := os.ReadFile(openwrtReleasePath)
	if err != nil {
		return nil, err
	}

	metadata := make(map[string]any)
	lines := bytes.Split(data, []byte("\n"))
	for _, line := range lines {
		parts := bytes.SplitN(line, []byte("="), 2)
		if len(parts) == 2 {
			key := strings.TrimSpace(string(parts[0]))
			value := strings.Trim(strings.TrimSpace(string(parts[1])), `"`)
			metadata[key] = value
		}
	}

	return &protocol.Capability{
		Type:     "openwrt",
		Metadata: metadata,
	}, nil
}

// GetSystemInfo gets OpenWrt system info
func GetSystemInfo() (map[string]any, error) {
	// use ubus to get system info
	cmd := exec.Command(ubusBinPath, "call", "system", "info")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	info := make(map[string]any)
	// naive JSON parsing (production should use json.Unmarshal)
	info["raw_output"] = string(output)

	return info, nil
}
