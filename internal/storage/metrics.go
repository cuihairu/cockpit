package storage

import (
	"time"
)

// SystemMetric System metrics history record
type SystemMetric struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	AgentID   string    `gorm:"index;not null" json:"agentId"`
	Timestamp time.Time `gorm:"index" json:"timestamp"`

	// CPU info
	CPUUsage   float64 `json:"cpuUsage"`   // CPU usage (0-100)
	CPUCores   int     `json:"cpuCores"`   // CPU core count
	CPUFreqMHz float64 `json:"cpuFreqMhz"` // CPU frequency

	// Memory info
	MemTotal        uint64  `json:"memTotal"`        // total memory (bytes)
	MemUsed         uint64  `json:"memUsed"`         // used memory (bytes)
	MemAvailable    uint64  `json:"memAvailable"`    // available memory (bytes)
	MemUsagePercent float64 `json:"memUsagePercent"` // memory usage percentage

	// Disk info
	DiskTotal        uint64  `json:"diskTotal"`        // total disk space (bytes)
	DiskUsed         uint64  `json:"diskUsed"`         // used disk space (bytes)
	DiskFree         uint64  `json:"diskFree"`         // available disk space (bytes)
	DiskUsagePercent float64 `json:"diskUsagePercent"` // disk usage percentage

	// Network info
	NetBytesSent uint64 `json:"netBytesSent"` // bytes sent
	NetBytesRecv uint64 `json:"netBytesRecv"` // bytes received

	// System info
	OSName    string `json:"osName"`    // OS name
	OSVersion string `json:"osVersion"` // OS version
	Arch      string `json:"arch"`      // architecture (amd64, arm64, etc)
	Uptime    uint64 `json:"uptime"`    // system uptime (seconds)

	// Load info (Unix-like)
	Load1  float64 `json:"load1"`  // 1-minute load
	Load5  float64 `json:"load5"`  // 5-minute load
	Load15 float64 `json:"load15"` // 15-minute load

	CreatedAt time.Time `json:"createdAt"`
}

// SystemInfoSnapshot System information snapshot (latest state)
type SystemInfoSnapshot struct {
	ID      uint   `gorm:"primaryKey" json:"id"`
	AgentID string `gorm:"uniqueIndex;not null" json:"agentId"`

	// CPU info
	CPUUsage   float64 `json:"cpuUsage"`
	CPUCores   int     `json:"cpuCores"`
	CPUFreqMHz float64 `json:"cpuFreqMhz"`

	// Memory info
	MemTotal        uint64  `json:"memTotal"`
	MemUsed         uint64  `json:"memUsed"`
	MemAvailable    uint64  `json:"memAvailable"`
	MemUsagePercent float64 `json:"memUsagePercent"`

	// Disk info
	DiskTotal        uint64  `json:"diskTotal"`
	DiskUsed         uint64  `json:"diskUsed"`
	DiskFree         uint64  `json:"diskFree"`
	DiskUsagePercent float64 `json:"diskUsagePercent"`

	// Network info
	NetBytesSent uint64 `json:"netBytesSent"`
	NetBytesRecv uint64 `json:"netBytesRecv"`

	// System info
	OSName    string `json:"osName"`
	OSVersion string `json:"osVersion"`
	Arch      string `json:"arch"`
	Uptime    uint64 `json:"uptime"`
	Hostname  string `json:"hostname"`

	// Load info
	Load1  float64 `json:"load1"`
	Load5  float64 `json:"load5"`
	Load15 float64 `json:"load15"`

	UpdatedAt time.Time `json:"updatedAt"`
}

// TableName specifies the table name
func (SystemMetric) TableName() string {
	return "system_metrics"
}

// TableName specifies the table name
func (SystemInfoSnapshot) TableName() string {
	return "system_info_snapshots"
}
