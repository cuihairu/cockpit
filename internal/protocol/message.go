package protocol

import "time"

// MessageType message type
type MessageType string

const (
	// Agent → Server
	MessageTypeRegister    MessageType = "register"
	MessageTypeHeartbeat   MessageType = "heartbeat"
	MessageTypeRPCResponse MessageType = "rpc_response"
	MessageTypeProxyClose  MessageType = "proxy_close"  // close proxy connection
	MessageTypeProxyError  MessageType = "proxy_error"  // proxy error
	MessageTypeProbeReport MessageType = "probe_report" // probe agent observability report (service detection agent B5)
	// out-of-band liveness report (OpenWrt bootstrap node slice B, docs/design/oob-openwrt-bootstrap.md):
	// the network-layer three-source verdict (ARP/ICMP/TCP) is independent of probe_report's service-surface semantics,
	// not mixed with probe_report — the two sources answer different questions; mixing streams misleads consumers about the in-place semantics.
	MessageTypeLivenessReport MessageType = "liveness_report"
	MessageTypeExecLog        MessageType = "exec_log" // agent execution audit report (agent-core P5)

	// Server → Agent
	MessageTypeRPCRequest MessageType = "rpc_request"
	MessageTypePing       MessageType = "ping"
	MessageTypeProxyNew   MessageType = "proxy_new" // new proxy connection

	// bidirectional
	MessageTypeError     MessageType = "error"
	MessageTypeProxyData MessageType = "proxy_data" // proxy data forwarding
)

// Message WebSocket message
type Message struct {
	ID        string                 `json:"id"`
	Type      MessageType            `json:"type"`
	Timestamp int64                  `json:"timestamp"`
	Payload   map[string]interface{} `json:"payload"`
}

// NewMessage creates a new message
func NewMessage(typ MessageType, payload map[string]interface{}) *Message {
	return &Message{
		ID:        GenerateID(),
		Type:      typ,
		Timestamp: time.Now().Unix(),
		Payload:   payload,
	}
}

// Location location info
type Location struct {
	Region string `json:"region"`
	Zone   string `json:"zone"`
}

// CapabilityAccess capability access state (P0 Agent contract first slice, 2026-11-21;
// see docs/design/agent-capability-contract.md §4).
//
// fail-closed semantics: a missing field (empty string, old agent not reporting) is always treated as readonly,
// write actions are refused and logged — old nodes are not misjudged as supporting new actions (decision item 23).
type CapabilityAccess string

const (
	// CapabilityReadonly read-only: the capability can be queried/observed, write actions forbidden.
	CapabilityReadonly CapabilityAccess = "readonly"
	// CapabilityWritable writable: the capability can perform side-effecting write actions.
	CapabilityWritable CapabilityAccess = "writable"
)

// Capability capability declaration
type Capability struct {
	Type     string                 `json:"type"`
	Endpoint string                 `json:"endpoint,omitempty"`
	Version  string                 `json:"version,omitempty"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
	// Access access state (readonly|writable). Default (old agent not reporting), the consumer side
	// treats it as readonly (fail-closed); see CapabilityAccess.
	Access CapabilityAccess `json:"access,omitempty"`
}

// RemoteServicePayload remote-control service-surface report item: the host's open services the agent detected
// (SSH/RDP/VNC/telnet…). The server uses this to persist "what this machine actually has open",
// and the client only shows protocol entries that are truly usable — no longer unconditionally laying out SSH/RDP/VNC buttons.
type RemoteServicePayload struct {
	Protocol    string   `json:"protocol"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Name        string   `json:"name,omitempty"`
	Running     bool     `json:"running"`
	AuthMethods []string `json:"authMethods,omitempty"`
	// DetectedAt this probe moment (Unix seconds). The service surface refreshes with heartbeats,
	// the timestamp lets the client judge "how long ago it was probed".
	DetectedAt int64 `json:"detectedAt,omitempty"`
}

// RegisterPayload registration message payload
type RegisterPayload struct {
	AgentID      string       `json:"agentId"`
	Secret       string       `json:"secret,omitempty"` // Agent auth secret
	Location     Location     `json:"location"`
	Capabilities []Capability `json:"capabilities"`
	Hostname     string       `json:"hostname,omitempty"`
	IP           string       `json:"ip,omitempty"`
	LocalIPs     []string     `json:"localIps,omitempty"`
	// virtualization info
	Virtualization *VirtualizationInfo `json:"virtualization,omitempty"`
	// labels (support key-value pairs, arrays, strings, etc.)
	Labels map[string]interface{} `json:"labels,omitempty"`
	// metadata: custom key-value storage
	Metadata map[string]interface{} `json:"metadata,omitempty"`

	// Version Agent binary version (the value injected by cmd/cockpit-agent's version)
	Version string `json:"version,omitempty"`
	// StartedAt agent process start time (Unix seconds). Unlike system uptime:
	// the server uses this to compute "this run's duration"; it refreshes on agent restart
	StartedAt int64 `json:"startedAt,omitempty"`
	// Services the host's open service surface (probe result; a baseline given at registration)
	Services []RemoteServicePayload `json:"services,omitempty"`
}

// VirtualizationInfo virtualization info
type VirtualizationInfo struct {
	Type     string `json:"type"`               // kvm, vmware, qemu, xen, docker, none
	Role     string `json:"role"`               // guest (virtual machine), host (physical machine)
	Platform string `json:"platform,omitempty"` // specific platform info
}

// HeartbeatPayload heartbeat message payload
type HeartbeatPayload struct {
	AgentID    string                 `json:"agentId"`
	Status     string                 `json:"status"`
	Metrics    map[string]interface{} `json:"metrics,omitempty"`
	SystemInfo *SystemInfoPayload     `json:"systemInfo,omitempty"` // system resource info

	// StartedAt agent process start time (Unix seconds), carried back with every heartbeat:
	// the server refreshes start time and run duration; it naturally zeroes on restart
	StartedAt int64 `json:"startedAt,omitempty"`
	// Services service-surface refresh (re-probed roughly every 5 minutes by default):
	// opening/closing SSH/RDP/VNC syncs to the server within at most one cycle
	Services []RemoteServicePayload `json:"services,omitempty"`
}

// SystemInfoPayload system info payload
type SystemInfoPayload struct {
	// CPU info
	CPUUsage   float64 `json:"cpuUsage"`   // CPU usage (0-100)
	CPUCores   int     `json:"cpuCores"`   // CPU core count
	CPUFreqMHz float64 `json:"cpuFreqMhz"` // CPU frequency

	// memory info
	MemTotal        uint64  `json:"memTotal"`        // total memory (bytes)
	MemUsed         uint64  `json:"memUsed"`         // used memory (bytes)
	MemAvailable    uint64  `json:"memAvailable"`    // available memory (bytes)
	MemUsagePercent float64 `json:"memUsagePercent"` // memory usage

	// disk info
	DiskTotal        uint64  `json:"diskTotal"`        // total disk space (bytes)
	DiskUsed         uint64  `json:"diskUsed"`         // used disk space (bytes)
	DiskFree         uint64  `json:"diskFree"`         // free disk space (bytes)
	DiskUsagePercent float64 `json:"diskUsagePercent"` // disk usage

	// network info
	NetBytesSent uint64 `json:"netBytesSent"` // bytes sent
	NetBytesRecv uint64 `json:"netBytesRecv"` // bytes received

	// system info
	OSName    string `json:"osName"`    // OS name
	OSVersion string `json:"osVersion"` // OS version
	Arch      string `json:"arch"`      // architecture (amd64, arm64, etc.)
	Uptime    uint64 `json:"uptime"`    // system uptime (seconds)
	Hostname  string `json:"hostname"`  // hostname

	// load info (Unix-like)
	Load1  float64 `json:"load1"`  // 1-minute load
	Load5  float64 `json:"load5"`  // 5-minute load
	Load15 float64 `json:"load15"` // 15-minute load
}

// RPCRequestPayload RPC request payload
type RPCRequestPayload struct {
	Method string                 `json:"method"`
	Params map[string]interface{} `json:"params"`
}

// RPCResponsePayload RPC response payload
type RPCResponsePayload struct {
	Status string      `json:"status"` // success / error
	Data   interface{} `json:"data,omitempty"`
	Error  string      `json:"error,omitempty"`
}

// RegisterResponse registration response payload
type RegisterResponse struct {
	Status            string `json:"status"`
	ServerTime        int64  `json:"serverTime"`
	HeartbeatInterval int    `json:"heartbeatInterval"`
}

// ========== proxy-related message types ==========

// ProxyNewPayload new proxy connection payload
type ProxyNewPayload struct {
	ProxyID   string `json:"proxyId"`            // proxy ID
	ProxyType string `json:"proxyType"`          // tcp only (udp reserved unimplemented, API rejects, see D-2026-10-08-2)
	Target    string `json:"target"`             // target address, e.g. 192.168.31.1:80
	ConnID    string `json:"connId,omitempty"`   // connection ID (attached at runtime)
	Terminal  bool   `json:"terminal,omitempty"` // terminal session flag
	Protocol  string `json:"protocol,omitempty"` // remote protocol (ssh/telnet/rdp/vnc…)

	// SSH auth credentials (effective when protocol=ssh; bare TCP protocols like telnet ignore).
	// password and private key are delivered to the agent only over the encrypted WS channel, never written to disk or into logs/audit.
	Username   string `json:"username,omitempty"`   // login username
	Password   string `json:"password,omitempty"`   // password auth (choose one with PrivateKey)
	PrivateKey string `json:"privateKey,omitempty"` // PEM-format private key (takes precedence over Password)
}

// ProxyDataPayload proxy data forwarding payload
type ProxyDataPayload struct {
	ProxyID string `json:"proxyId"` // proxy ID
	ConnID  string `json:"connId"`  // connection ID
	Data    []byte `json:"data"`    // data

	// when Server -> Agent, indicates a new-connection request
	NewConn bool `json:"newConn,omitempty"` // is it a new connection

	// runtime-added: marks special channels like terminal/vnc, avoiding reliance on the proxyId prefix
	Terminal bool `json:"terminal,omitempty"` // terminal session flag

	// terminal window-size change (terminal sessions only; Data empty).
	// the server already forwards the browser's {type:"resize",rows,cols}; the agent calls PTY WindowChange.
	Resize bool `json:"resize,omitempty"` // is it a window-size change
	Rows   int  `json:"rows,omitempty"`   // row count
	Cols   int  `json:"cols,omitempty"`   // column count
}

// ProxyClosePayload close proxy connection payload
type ProxyClosePayload struct {
	ProxyID  string `json:"proxyId"`            // proxy ID
	ConnID   string `json:"connId"`             // connection ID
	Reason   string `json:"reason,omitempty"`   // close reason
	Terminal bool   `json:"terminal,omitempty"` // terminal session flag
}

// ProxyErrorPayload proxy error payload
type ProxyErrorPayload struct {
	ProxyID string `json:"proxyId"`          // proxy ID
	ConnID  string `json:"connId,omitempty"` // connection ID
	Error   string `json:"error"`            // error message
}
