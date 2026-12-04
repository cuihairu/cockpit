package agent

import (
	"bufio"
	"os"
	"strings"
	"sync"

	"github.com/shirou/gopsutil/v3/host"
)

// VirtualizationType virtualization type
type VirtualizationType string

const (
	VirtTypeNone       VirtualizationType = "none"       // bare metal
	VirtTypeKVM        VirtualizationType = "kvm"        // KVM
	VirtTypeVMware     VirtualizationType = "vmware"     // VMware
	VirtTypeVirtualBox VirtualizationType = "virtualbox" // VirtualBox
	VirtTypeQEMU       VirtualizationType = "qemu"       // QEMU
	VirtTypeXen        VirtualizationType = "xen"        // Xen
	VirtTypeHyperV     VirtualizationType = "hyperv"     // Hyper-V
	VirtTypeParallels  VirtualizationType = "parallels"  // Parallels
	VirtTypeContainer  VirtualizationType = "container"  // container (Docker/LXC)
	VirtTypeOpenVZ     VirtualizationType = "openvz"     // OpenVZ
	VirtTypeLXC        VirtualizationType = "lxc"        // LXC
	VirtTypeDocker     VirtualizationType = "docker"     // Docker
)

// SystemRole system role
type SystemRole string

const (
	RoleGuest SystemRole = "guest" // VM/container
	RoleHost  SystemRole = "host"  // bare metal/host machine
)

// VirtualizationInfo virtualization information
type VirtualizationInfo struct {
	Type     VirtualizationType `json:"type"`
	Role     SystemRole         `json:"role"`
	Platform string             `json:"platform,omitempty"` // specific platform information
}

var (
	cachedVirtInfo *VirtualizationInfo
	virtOnce       sync.Once
)

// The probe paths and external dependencies are package-level variables only so tests can inject them
// (cov_* tests point at temporary files); the defaults are the production values and behavior is unchanged; reads/writes go
// through injectRead/injectSwap (see inject.go) — the reader sits on the register background goroutine's Facts.Virtualization path.
var (
	sysProductNamePath    = "/sys/class/dmi/id/product_name"
	sysHypervisorTypePath = "/sys/hypervisor/type"
	procCpuInfoPath       = "/proc/cpuinfo"
	proc1CgroupPath       = "/proc/1/cgroup"
	dockerEnvPath         = "/.dockerenv"

	// hostVirtualization the gopsutil probing function; replaceable in tests
	hostVirtualization = host.Virtualization
)

// DetectVirtualization detects virtualization information (cached)
func DetectVirtualization() *VirtualizationInfo {
	virtOnce.Do(func() {
		cachedVirtInfo = detectVirtualizationImpl()
	})
	return cachedVirtInfo
}

// detectVirtualizationImpl the actual detection logic
func detectVirtualizationImpl() *VirtualizationInfo {
	info := &VirtualizationInfo{
		Type: VirtTypeNone,
		Role: RoleHost,
	}

	// try gopsutil first
	if virtType, role, err := injectRead(&hostVirtualization)(); err == nil {
		if virtType != "" {
			info.Type = VirtualizationType(virtType)
			info.Role = SystemRole(role)
			return info
		}
	}

	// gopsutil detection failed; try manual detection
	info = detectVirtualizationManual()
	return info
}

// detectVirtualizationManual manually detects virtualization (fallback)
func detectVirtualizationManual() *VirtualizationInfo {
	info := &VirtualizationInfo{
		Type: VirtTypeNone,
		Role: RoleHost,
	}

	// detect a container environment
	if isContainer() {
		info.Role = RoleGuest
		info.Type = detectContainerType()
		return info
	}

	// check /sys/class/dmi/id/product_name
	if productName, err := readSysFile(injectRead(&sysProductNamePath)); err == nil {
		productName = strings.ToLower(productName)
		if strings.Contains(productName, "vmware") {
			info.Type = VirtTypeVMware
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(productName, "virtualbox") {
			info.Type = VirtTypeVirtualBox
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(productName, "qemu") || strings.Contains(productName, "standard pc") {
			info.Type = VirtTypeQEMU
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(productName, "kvm") {
			info.Type = VirtTypeKVM
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(productName, "parallels") {
			info.Type = VirtTypeParallels
			info.Role = RoleGuest
			return info
		}
	}

	// check the model name in /proc/cpuinfo
	if cpuInfo, err := readProcCpuInfo(); err == nil {
		cpuInfo = strings.ToLower(cpuInfo)
		if strings.Contains(cpuInfo, "qemu") {
			info.Type = VirtTypeQEMU
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(cpuInfo, "vmware") {
			info.Type = VirtTypeVMware
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(cpuInfo, "xen") {
			info.Type = VirtTypeXen
			info.Role = RoleGuest
			return info
		}
		if strings.Contains(cpuInfo, "kvm") {
			info.Type = VirtTypeKVM
			info.Role = RoleGuest
			return info
		}
	}

	// check /sys/hypervisor/type (Xen)
	if hypervisorType, err := readSysFile(injectRead(&sysHypervisorTypePath)); err == nil {
		info.Type = VirtTypeXen
		info.Role = RoleGuest
		info.Platform = hypervisorType
		return info
	}

	// check systemd-detect-virt (if available)
	if systemdVirt, err := injectRead(&runCommand)("systemd-detect-virt", "--vm"); err == nil && systemdVirt != "" {
		info.Type = VirtualizationType(systemdVirt)
		info.Role = RoleGuest
		return info
	}

	// default to bare metal
	return info
}

// isContainer detects whether we are running inside a container
func isContainer() bool {
	// check /.dockerenv
	if _, err := os.Stat(injectRead(&dockerEnvPath)); err == nil {
		return true
	}

	// check /proc/1/cgroup
	if cgroup, err := readSysFile(injectRead(&proc1CgroupPath)); err == nil {
		cgroup = strings.ToLower(cgroup)
		if strings.Contains(cgroup, "docker") || strings.Contains(cgroup, "lxc") || strings.Contains(cgroup, "kubepods") {
			return true
		}
	}

	return false
}

// detectContainerType detects the container type
func detectContainerType() VirtualizationType {
	// check /proc/1/cgroup
	if cgroup, err := readSysFile(injectRead(&proc1CgroupPath)); err == nil {
		cgroup = strings.ToLower(cgroup)
		if strings.Contains(cgroup, "docker") || strings.Contains(cgroup, "containerd") {
			return VirtTypeDocker
		}
		if strings.Contains(cgroup, "lxc") {
			return VirtTypeLXC
		}
		if strings.Contains(cgroup, "kubepods") {
			return VirtTypeContainer // Kubernetes
		}
	}

	return VirtTypeContainer
}

// readSysFile reads a system file
func readSysFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// readProcCpuInfo reads /proc/cpuinfo
func readProcCpuInfo() (string, error) {
	file, err := os.Open(injectRead(&procCpuInfoPath))
	if err != nil {
		return "", err
	}
	defer file.Close()

	var modelName string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "model name") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				modelName = strings.TrimSpace(parts[1])
				break
			}
		}
	}
	return modelName, scanner.Err()
}

// runCommand executes a command (simple implementation, only used for detection).
// It is declared as a variable purely so tests can inject it (cov_* tests simulate
// systemd-detect-virt output); the default implementation matches the original behavior.
var runCommand = func(name string, args ...string) (string, error) {
	// simplified implementation; it could call exec.Command in reality
	// returning empty here lets gopsutil and the other detection methods take priority
	return "", os.ErrNotExist
}

// IsVirtualMachine reports whether it is a virtual machine
func IsVirtualMachine() bool {
	info := DetectVirtualization()
	return info.Role == RoleGuest && info.Type != VirtTypeContainer
}

// IsContainer reports whether it is a container
func IsContainer() bool {
	info := DetectVirtualization()
	return info.Type == VirtTypeDocker || info.Type == VirtTypeLXC || info.Type == VirtTypeContainer
}

// IsPhysicalMachine reports whether it is a physical machine
func IsPhysicalMachine() bool {
	info := DetectVirtualization()
	return info.Role == RoleHost
}
