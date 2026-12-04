package detector

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/cuihairu/cockpit/internal/protocol"
)

func init() {
	Register(&HardwareDetector{})
}

// The probe paths are package-level vars only so tests can inject them (cov_* tests point at temp dirs);
// the defaults are production values.
var (
	thermalSysPath = "/sys/class/thermal"
	usbDevPath     = "/dev/usb"
	sysBlockPath   = "/sys/block"
)

// HardwareDetector is the hardware monitoring detector
type HardwareDetector struct{}

// Name is the detector name
func (d *HardwareDetector) Name() string {
	return "hardware-monitor"
}

// Priority is the detection priority
func (d *HardwareDetector) Priority() int {
	return 30
}

// Detect detects hardware monitoring capabilities
func (d *HardwareDetector) Detect() (*protocol.Capability, error) {
	features := make(map[string]any)

	// 1. check SMART support
	if d.hasSmartctl() {
		features["smart"] = true
	}

	// 2. check temperature monitoring
	if d.hasTempSensors() {
		features["temperature"] = true
	}

	// 3. check UPS support
	if d.hasUPS() {
		features["ups"] = true
	}

	if len(features) == 0 {
		return nil, nil
	}

	return &protocol.Capability{
		Type:     "hardware-monitor",
		Metadata: features,
	}, nil
}

// hasSmartctl reports whether the smartctl tool exists
func (d *HardwareDetector) hasSmartctl() bool {
	_, err := exec.LookPath("smartctl")
	if err != nil {
		return false
	}
	// try running it once to verify
	cmd := exec.Command("smartctl", "--version")
	return cmd.Run() == nil
}

// hasTempSensors reports whether temperature sensors exist
func (d *HardwareDetector) hasTempSensors() bool {
	// check /sys/class/thermal
	if entries, err := os.ReadDir(thermalSysPath); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "thermal_zone") {
				return true
			}
		}
	}

	// check lm-sensors
	_, err := exec.LookPath("sensors")
	if err == nil {
		cmd := exec.Command("sensors")
		return cmd.Run() == nil
	}

	return false
}

// hasUPS reports whether UPS support exists
func (d *HardwareDetector) hasUPS() bool {
	// check apcupsd
	_, err := exec.LookPath("apcaccess")
	if err == nil {
		return true
	}

	// check NUT (Network UPS Tools)
	_, err = exec.LookPath("upsc")
	if err == nil {
		return true
	}

	// check /dev/usb devices
	if _, err := os.Stat(usbDevPath); err == nil {
		entries, _ := os.ReadDir(usbDevPath)
		for _, entry := range entries {
			if strings.Contains(entry.Name(), "hiddev") ||
				strings.Contains(entry.Name(), "ups") {
				return true
			}
		}
	}

	return false
}

// GetDisks gets the disk list (for SMART monitoring)
func GetDisks() ([]string, error) {
	var disks []string

	// scan /sys/block
	entries, err := os.ReadDir(sysBlockPath)
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		// skip loop devices and CD-ROM
		if strings.HasPrefix(entry.Name(), "loop") ||
			strings.HasPrefix(entry.Name(), "sr") {
			continue
		}

		// check whether it is a physical device
		devicePath := filepath.Join(sysBlockPath, entry.Name())
		if _, err := os.Stat(filepath.Join(devicePath, "device")); err == nil {
			disks = append(disks, "/dev/"+entry.Name())
		}
	}

	return disks, nil
}
