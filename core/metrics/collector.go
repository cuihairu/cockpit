// Package metrics collects system information (agent-core ① general capability layer): gopsutil v3
// CPU/memory/disk/network/host/load sampling (architecture doc capability list #5, in-place consolidation).
// Zero business, zero platform branching; new dependencies must pass the OpenWrt static compilation check (CGO=0).
package metrics

import (
	"runtime"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/host"
	"github.com/shirou/gopsutil/v3/load"
	"github.com/shirou/gopsutil/v3/mem"
	"github.com/shirou/gopsutil/v3/net"
)

// Collector is the system information collector
type Collector struct {
	lastNetBytesSent uint64
	lastNetBytesRecv uint64
	lastNetTime      time.Time
}

// NewCollector creates a collector
func NewCollector() *Collector {
	return &Collector{
		lastNetTime: time.Now(),
	}
}

// Collect collects system information
func (c *Collector) Collect() *protocol.SystemInfoPayload {
	info := &protocol.SystemInfoPayload{}

	// collect CPU information
	if cpuPercent, err := cpu.Percent(time.Second, false); err == nil && len(cpuPercent) > 0 {
		info.CPUUsage = cpuPercent[0]
	}
	if cpuInfo, err := cpu.Counts(true); err == nil {
		info.CPUCores = cpuInfo
	}
	// CPU frequency must be read from /proc/cpuinfo; gopsutil does not support this cross-platform yet
	info.CPUFreqMHz = 0

	// collect memory information
	if memStat, err := mem.VirtualMemory(); err == nil {
		info.MemTotal = memStat.Total
		info.MemUsed = memStat.Used
		info.MemAvailable = memStat.Available
		info.MemUsagePercent = memStat.UsedPercent
	}

	// collect disk information (root partition)
	if diskStat, err := disk.Usage("/"); err == nil {
		info.DiskTotal = diskStat.Total
		info.DiskUsed = diskStat.Used
		info.DiskFree = diskStat.Free
		info.DiskUsagePercent = diskStat.UsedPercent
	}

	// collect network information
	if netStats, err := net.IOCounters(false); err == nil && len(netStats) > 0 {
		totalSent := uint64(0)
		totalRecv := uint64(0)
		for _, stat := range netStats {
			totalSent += stat.BytesSent
			totalRecv += stat.BytesRecv
		}
		info.NetBytesSent = totalSent
		info.NetBytesRecv = totalRecv
		c.lastNetBytesSent = totalSent
		c.lastNetBytesRecv = totalRecv
		c.lastNetTime = time.Now()
	}

	// collect host information
	if hostInfo, err := host.Info(); err == nil {
		info.OSName = hostInfo.OS
		info.OSVersion = hostInfo.PlatformVersion
		info.Arch = hostInfo.KernelArch
		info.Uptime = uint64(hostInfo.Uptime)
		info.Hostname = hostInfo.Hostname
	}

	// collect load information (Unix-like systems only)
	if loadStat, err := load.Avg(); err == nil {
		info.Load1 = loadStat.Load1
		info.Load5 = loadStat.Load5
		info.Load15 = loadStat.Load15
	}

	return info
}

// CollectBasic collects basic information (non-blocking)
func (c *Collector) CollectBasic() *protocol.SystemInfoPayload {
	info := &protocol.SystemInfoPayload{}

	// collect CPU information (fast sampling)
	if cpuPercent, err := cpu.Percent(0, false); err == nil && len(cpuPercent) > 0 {
		info.CPUUsage = cpuPercent[0]
	}

	// collect memory information
	if memStat, err := mem.VirtualMemory(); err == nil {
		info.MemTotal = memStat.Total
		info.MemUsed = memStat.Used
		info.MemAvailable = memStat.Available
		info.MemUsagePercent = memStat.UsedPercent
	}

	// collect disk information
	if diskStat, err := disk.Usage("/"); err == nil {
		info.DiskTotal = diskStat.Total
		info.DiskUsed = diskStat.Used
		info.DiskFree = diskStat.Free
		info.DiskUsagePercent = diskStat.UsedPercent
	}

	// host information usually does not change and can be cached during initialization
	if hostInfo, err := host.Info(); err == nil {
		info.OSName = hostInfo.OS
		info.OSVersion = hostInfo.PlatformVersion
		info.Arch = hostInfo.KernelArch
		info.Uptime = uint64(hostInfo.Uptime)
		info.Hostname = hostInfo.Hostname
	}

	return info
}

// GetRuntimeInfo returns runtime information
func GetRuntimeInfo() map[string]interface{} {
	return map[string]interface{}{
		"goVersion":  runtime.Version(),
		"goroutines": runtime.NumGoroutine(),
		"compiler":   runtime.Compiler,
		"arch":       runtime.GOARCH,
		"os":         runtime.GOOS,
	}
}

// GetCPUInfo returns detailed CPU information
func GetCPUInfo() ([]cpu.InfoStat, error) {
	return cpu.Info()
}

// GetDiskPartitions returns disk partition information
func GetDiskPartitions() ([]disk.PartitionStat, error) {
	return disk.Partitions(true)
}

// GetNetInterfaces returns network interface information
func GetNetInterfaces() ([]net.InterfaceStat, error) {
	return net.Interfaces()
}
