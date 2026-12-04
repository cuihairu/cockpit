package rpc

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// ============ SMART Provider ============
//
// Read-only disk health observation (see docs/guide/disk-health-design.md):
// lsblk discovers physical disks + per-disk smartctl --json -H -A reads the whitelist fields (D3/D4).
// No inputs, read-only, zero validation surface (D2); one disk failing does not affect the others;
// without smartctl it returns available=false (D1, inspection and frontend skip without erroring).

const (
	// smartLsblkTimeout disk discovery command timeout
	smartLsblkTimeout = 5 * time.Second
	// smartCtlTimeout per-disk smartctl timeout
	smartCtlTimeout = 10 * time.Second
	// smartTotalTimeout overall limit for the whole RPC (D3)
	smartTotalTimeout = 30 * time.Second
)

// Command names are variables purely for test injection
var (
	smartLsblkBin = "lsblk"
	smartCtlBin   = "smartctl"
	// smartCtlLookPath smartctl detection, replaced by test stubs (a fake path cannot pass the real LookPath)
	smartCtlLookPath = exec.LookPath
)

// SmartProvider is the disk health observation, mounted under the hardware-monitor capability (D1)
type SmartProvider struct {
	run Commander
}

// NewSmartProvider creates the provider; when run is nil real command execution is used
func NewSmartProvider(run Commander) *SmartProvider {
	if run == nil {
		run = defaultCommander
	}
	return &SmartProvider{run: run}
}

// Type returns the RPC provider type (reuses the hardware-monitor capability)
func (p *SmartProvider) Type() string { return "hardware-monitor" }

// Call handles RPC dispatch
func (p *SmartProvider) Call(action string, _ map[string]interface{}) (interface{}, error) {
	if action != "status" {
		return nil, fmt.Errorf("unsupported action %q", action)
	}
	return p.readSmart()
}

// readSmart does disk discovery + per-disk readings
func (p *SmartProvider) readSmart() (interface{}, error) {
	if _, err := smartCtlLookPath(smartCtlBin); err != nil {
		return map[string]interface{}{"available": false, "devices": []smartDevice{}}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), smartTotalTimeout)
	defer cancel()

	out, _, err := p.run(ctx, smartLsblkBin, "--json", "--paths", "-b",
		"-o", "NAME,TYPE,SIZE,MODEL,SERIAL")
	if err != nil {
		return nil, fmt.Errorf("lsblk failed: %w", err)
	}
	disks := parseLsblkDisks(out)

	devices := make([]smartDevice, 0, len(disks))
	for _, d := range disks {
		devices = append(devices, p.readOneDisk(ctx, d))
	}
	return map[string]interface{}{"available": true, "devices": devices}, nil
}

// readOneDisk reads one disk via smartctl; on failure marks unknown + summary without interrupting the whole (D5/D3)
func (p *SmartProvider) readOneDisk(ctx context.Context, d lsblkDisk) smartDevice {
	cmdCtx, cancel := context.WithTimeout(ctx, smartCtlTimeout)
	defer cancel()

	out, stderr, err := p.run(cmdCtx, smartCtlBin, "--json", "-H", "-A", d.Name)
	if err == nil {
		return parseSmartctlDevice(d, out)
	}
	dev := smartDevice{
		Name: d.Name, Model: d.Model, Serial: d.Serial,
		SizeBytes: d.SizeBytes, Health: smartHealthUnknown,
	}
	dev.Error = smartErrSummary(stderr, err)
	return dev
}
