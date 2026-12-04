package rpc

import (
	"encoding/json"
	"strconv"
	"strings"
)

// SMART disk health parsing (pure functions, see docs/guide/disk-health-design.md D3/D4).
// Only whitelist fields are taken (D4); smartctl's full JSON is never passed through;
// unavailable numeric fields stay nil (json omitempty), the frontend displays "—".

// smartHealth has three health states (D5)
const (
	smartHealthPassed  = "passed"
	smartHealthFailed  = "failed"
	smartHealthUnknown = "unknown"
)

// smartDevice is a smart.status devices[] element
type smartDevice struct {
	Name               string  `json:"name"`
	Model              string  `json:"model,omitempty"`
	Serial             string  `json:"serial,omitempty"`
	SizeBytes          uint64  `json:"sizeBytes,omitempty"`
	Health             string  `json:"health"`
	TemperatureC       int     `json:"temperatureC,omitempty"`
	PowerOnHours       *uint64 `json:"powerOnHours,omitempty"`
	ReallocatedSectors *uint64 `json:"reallocatedSectors,omitempty"`
	PendingSectors     *uint64 `json:"pendingSectors,omitempty"`
	MediaErrors        *uint64 `json:"mediaErrors,omitempty"`
	PercentUsed        int     `json:"percentUsed,omitempty"`
	Error              string  `json:"error,omitempty"`
}

// lsblkDisk is a physical disk discovered by lsblk
type lsblkDisk struct {
	Name      string
	Model     string
	Serial    string
	SizeBytes uint64
}

// parseLsblkDisks parses lsblk --json output, filtering TYPE=="disk" (excluding loop/ram/partitions)
func parseLsblkDisks(out []byte) []lsblkDisk {
	var parsed struct {
		BlockDevices []struct {
			Name   string      `json:"name"`
			Type   string      `json:"type"`
			Size   json.Number `json:"size"`
			Model  string      `json:"model"`
			Serial string      `json:"serial"`
		} `json:"blockdevices"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil
	}
	var disks []lsblkDisk
	for _, d := range parsed.BlockDevices {
		if d.Type != "disk" || d.Name == "" {
			continue
		}
		disk := lsblkDisk{Name: d.Name, Model: d.Model, Serial: d.Serial}
		if n, err := d.Size.Int64(); err == nil && n > 0 {
			disk.SizeBytes = uint64(n)
		}
		disks = append(disks, disk)
	}
	return disks
}

// smartRawNumber parses smartctl raw.value compatibly: different versions may use a number or a string
func smartRawNumber(v interface{}) *uint64 {
	switch n := v.(type) {
	case float64:
		if n < 0 {
			return nil
		}
		u := uint64(n)
		return &u
	case string:
		s := strings.TrimSpace(n)
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return &u
		}
	}
	return nil
}

// ataAttrByID finds raw.value by id from ata_smart_attributes.table
func ataAttrByID(table []interface{}, id float64) *uint64 {
	for _, item := range table {
		attr, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if aid, ok := attr["id"].(float64); !ok || aid != id {
			continue
		}
		raw, ok := attr["raw"].(map[string]interface{})
		if !ok {
			continue
		}
		return smartRawNumber(raw["value"])
	}
	return nil
}

// smartErrSummary error summary: truncates stderr after trimming blanks (frontend hint only, no alerting)
func smartErrSummary(stderr []byte, err error) string {
	s := strings.TrimSpace(string(stderr))
	if s == "" && err != nil {
		s = err.Error()
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// parseSmartctlDevice parses one disk's smartctl --json -H -A output, filling whitelist fields (D4).
// base carries the name/model/size known on the lsblk side; health=unknown when no smart_status.
func parseSmartctlDevice(base lsblkDisk, out []byte) smartDevice {
	dev := smartDevice{
		Name:      base.Name,
		Model:     base.Model,
		Serial:    base.Serial,
		SizeBytes: base.SizeBytes,
		Health:    smartHealthUnknown,
	}
	var parsed struct {
		Device struct {
			Type string `json:"type"`
		} `json:"device"`
		SmartStatus *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temperature struct {
			Current int `json:"current"`
		} `json:"temperature"`
		AtaAttrs struct {
			Table []interface{} `json:"table"`
		} `json:"ata_smart_attributes"`
		NVMeHealth struct {
			PowerOnHours   interface{} `json:"power_on_hours"`
			MediaErrors    interface{} `json:"media_errors"`
			CriticalWarn   interface{} `json:"critical_warning"`
			PercentageUsed interface{} `json:"percentage_used"`
		} `json:"nvme_smart_health_information_log"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		dev.Error = "smartctl 输出解析失败"
		return dev
	}

	if parsed.SmartStatus != nil {
		if parsed.SmartStatus.Passed {
			dev.Health = smartHealthPassed
		} else {
			dev.Health = smartHealthFailed
		}
	} else if dev.Error == "" {
		// No health conclusion (disk lacks SMART support / restricted permissions etc.), give the frontend a hint (D5)
		dev.Error = "SMART 状态不可用"
	}
	if parsed.Temperature.Current != 0 {
		dev.TemperatureC = parsed.Temperature.Current
	}

	// ATA key attributes: 5=Reallocated_Sector_Ct 197=Current_Pending_Sector 9=Power_On_Hours
	if len(parsed.AtaAttrs.Table) > 0 {
		dev.ReallocatedSectors = ataAttrByID(parsed.AtaAttrs.Table, 5)
		dev.PendingSectors = ataAttrByID(parsed.AtaAttrs.Table, 197)
		dev.PowerOnHours = ataAttrByID(parsed.AtaAttrs.Table, 9)
	}

	// NVMe: smart_health_information_log (a non-zero critical_warning is recorded as an error hint)
	if parsed.Device.Type == "nvme" {
		if dev.PowerOnHours == nil {
			dev.PowerOnHours = smartRawNumber(parsed.NVMeHealth.PowerOnHours)
		}
		if dev.MediaErrors == nil {
			dev.MediaErrors = smartRawNumber(parsed.NVMeHealth.MediaErrors)
		}
		if p := smartRawNumber(parsed.NVMeHealth.PercentageUsed); p != nil {
			dev.PercentUsed = int(*p)
		}
		if cw := smartRawNumber(parsed.NVMeHealth.CriticalWarn); cw != nil && *cw != 0 && dev.Error == "" {
			dev.Error = "NVMe critical_warning 非 0"
		}
	}
	return dev
}
