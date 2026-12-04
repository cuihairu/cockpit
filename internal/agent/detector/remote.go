package detector

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
	"golang.org/x/crypto/ssh"
)

// RemoteServiceDetector remote service detector
type RemoteServiceDetector struct {
	// common service port mapping
	commonPorts map[protocol.RemoteProtocol][]int
}

// Remote service probing is the data source for the Workbench remote-control entry
// (SSH/RDP/VNC panels + built-in terminal fallback); it existed but was never registered —
// real-machine acceptance found the remote-services capability was never reported (2026-09-30); register via NewRemoteServiceDetector() (bare &RemoteServiceDetector{} leaves commonPorts nil).
func init() {
	Register(NewRemoteServiceDetector())
}

// NewRemoteServiceDetector creates a remote service detector
func NewRemoteServiceDetector() *RemoteServiceDetector {
	return &RemoteServiceDetector{
		commonPorts: map[protocol.RemoteProtocol][]int{
			protocol.RemoteProtocolSSH:    {22},
			protocol.RemoteProtocolRDP:    {3389},
			protocol.RemoteProtocolVNC:    {5900, 5901, 5902, 5903, 5904, 5905},
			protocol.RemoteProtocolTelnet: {23},
			protocol.RemoteProtocolFTP:    {21, 2121},
		},
	}
}

func (d *RemoteServiceDetector) Name() string {
	return "remote-services"
}

func (d *RemoteServiceDetector) Priority() int {
	return 100
}

func (d *RemoteServiceDetector) Detect() (*protocol.Capability, error) {
	services := d.DetectServices()

	if len(services) == 0 {
		return nil, nil
	}

	// build capability metadata
	metadata := make(map[string]interface{})
	for _, svc := range services {
		entry := map[string]interface{}{
			"host":    svc.Host,
			"port":    svc.Port,
			"name":    svc.Name,
			"running": svc.Running,
		}
		if len(svc.AuthMethods) > 0 {
			entry["authMethods"] = svc.AuthMethods
		}
		metadata[svc.Protocol] = entry
	}

	return &protocol.Capability{
		Type:     "remote-services",
		Endpoint: "local",
		Version:  "1.0",
		Metadata: metadata,
	}, nil
}

// DetectServices probes the locally exposed remote-control service surface
// (SSH/RDP/VNC/telnet/FTP), including the auth methods SSH supports. Detect and
// the runtime refresh (the services field in the agent heartbeat report) share this one entry point, keeping "reported at registration" and "re-probed result" consistent.
//
// Cost: one 500ms connection probe per protocol + an SSH auth-method probe (up to 3s),
// so it only runs at startup and in the background refresh loop, never on the heartbeat critical path.
func (d *RemoteServiceDetector) DetectServices() []protocol.RemoteServicePayload {
	scanned := d.ScanRemoteServices()
	detectedAt := time.Now().Unix()

	services := make([]protocol.RemoteServicePayload, 0, len(scanned))
	for _, svc := range scanned {
		item := protocol.RemoteServicePayload{
			Protocol:   string(svc.Protocol),
			Host:       svc.Host,
			Port:       svc.Port,
			Name:       svc.Name,
			Running:    svc.Running,
			DetectedAt: detectedAt,
		}
		if svc.Protocol == protocol.RemoteProtocolSSH {
			if methods, err := probeSSHAuthMethods(svc.Host, svc.Port); err == nil {
				item.AuthMethods = methods
			}
		}
		services = append(services, item)
	}
	return services
}

// ScanRemoteServices scans remote services
func (d *RemoteServiceDetector) ScanRemoteServices() []protocol.RemoteServiceInfo {
	var services []protocol.RemoteServiceInfo

	// probe the common ports on localhost
	hosts := []string{"127.0.0.1", "0.0.0.0", ""}

	for protocolType, ports := range d.commonPorts {
		for _, port := range ports {
			for _, host := range hosts {
				svc := d.checkService(host, port, protocolType)
				if svc != nil {
					services = append(services, *svc)
					break // stop probing other ports for this protocol once one is found
				}
			}
		}
	}

	return services
}

// checkService checks a single service
func (d *RemoteServiceDetector) checkService(host string, port int, protocolType protocol.RemoteProtocol) *protocol.RemoteServiceInfo {
	address := net.JoinHostPort(host, strconv.Itoa(port))
	if host == "" {
		address = ":" + strconv.Itoa(port)
	}

	// attempt the connection
	conn, err := net.DialTimeout("tcp", address, 500*time.Millisecond)
	if err != nil {
		return nil
	}
	conn.Close()

	// service is running
	return &protocol.RemoteServiceInfo{
		Protocol: protocolType,
		Host:     host,
		Port:     port,
		Name:     d.getServiceName(protocolType),
		Running:  true,
	}
}

// getServiceName gets the service name
func (d *RemoteServiceDetector) getServiceName(protocolType protocol.RemoteProtocol) string {
	switch protocolType {
	case protocol.RemoteProtocolSSH:
		return "SSH Server"
	case protocol.RemoteProtocolRDP:
		return "RDP Server"
	case protocol.RemoteProtocolVNC:
		return "VNC Server"
	case protocol.RemoteProtocolTelnet:
		return "Telnet Server"
	case protocol.RemoteProtocolFTP:
		return "FTP Server"
	default:
		return string(protocolType)
	}
}

// ScanHost scans the port on the given host
func (d *RemoteServiceDetector) ScanHost(host string, port int) bool {
	address := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", address, 1*time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// ScanRange scans a port range
func (d *RemoteServiceDetector) ScanRange(host string, startPort, endPort int) []int {
	var openPorts []int

	for port := startPort; port <= endPort; port++ {
		address := net.JoinHostPort(host, strconv.Itoa(port))
		conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
		if err == nil {
			openPorts = append(openPorts, port)
			conn.Close()
		}
	}

	return openPorts
}

// authMethodsRe extracts the auth method list from an SSH error message.
// Error format: "ssh: unable to authenticate, attempted methods [password publickey]"
var authMethodsRe = regexp.MustCompile(`attempted methods \[([^\]]*)\]`)

// probeSSHAuthMethods probes the auth methods supported by an SSH server.
// It attempts authentication with a fake username; the server returns its supported method list (e.g. password, publickey).
func probeSSHAuthMethods(host string, port int) ([]string, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	config := &ssh.ClientConfig{
		User:            "probe-auth-check",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}
	_, err := ssh.Dial("tcp", addr, config)
	if err == nil {
		return []string{"password", "publickey"}, nil
	}

	// parse the auth methods out of the error message
	// "ssh: unable to authenticate, attempted methods [password publickey]"
	if m := authMethodsRe.FindStringSubmatch(err.Error()); len(m) > 1 {
		methods := strings.Fields(m[1])
		if len(methods) > 0 {
			return methods, nil
		}
	}

	return nil, fmt.Errorf("cannot determine auth methods: %w", err)
}

// RemoteCapabilityInfo remote capability info (for external use)
type RemoteCapabilityInfo struct {
	SSH *SSHInfo `json:"ssh,omitempty"`
	RDP *RDPInfo `json:"rdp,omitempty"`
	VNC *VNCInfo `json:"vnc,omitempty"`
}

type SSHInfo struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
}

type RDPInfo struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
}

type VNCInfo struct {
	Enabled bool `json:"enabled"`
	Display int  `json:"display"` // VNC display number
	Port    int  `json:"port"`
}

// GetRemoteCapability extracts remote capability info from a capability
func GetRemoteCapability(cap protocol.Capability) *RemoteCapabilityInfo {
	if cap.Type != "remote-services" {
		return nil
	}

	info := &RemoteCapabilityInfo{}

	// walk the metadata
	for key, value := range cap.Metadata {
		if svcMap, ok := value.(map[string]interface{}); ok {
			running := false
			if r, ok := svcMap["running"].(bool); ok {
				running = r
			}

			host := ""
			if h, ok := svcMap["host"].(string); ok {
				host = h
			}

			port := 0
			if p, ok := svcMap["port"].(float64); ok {
				port = int(p)
			}

			if !running {
				continue
			}

			switch key {
			case "ssh":
				info.SSH = &SSHInfo{Enabled: true, Host: host, Port: port}
			case "rdp":
				info.RDP = &RDPInfo{Enabled: true, Host: host, Port: port}
			case "vnc":
				info.VNC = &VNCInfo{Enabled: true, Port: port}
			}
		}
	}

	return info
}
