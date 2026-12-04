package protocol

// RemoteProtocol remote protocol type
type RemoteProtocol string

const (
	RemoteProtocolSSH    RemoteProtocol = "ssh"    // SSH
	RemoteProtocolRDP    RemoteProtocol = "rdp"    // RDP (Remote Desktop Protocol)
	RemoteProtocolVNC    RemoteProtocol = "vnc"    // VNC
	RemoteProtocolTelnet RemoteProtocol = "telnet" // Telnet
	RemoteProtocolFTP    RemoteProtocol = "ftp"    // FTP
)

// RemoteConnectionInfo remote connection information
type RemoteConnectionInfo struct {
	Protocol RemoteProtocol `json:"protocol"` // Protocol type
	Host     string         `json:"host"`     // Target host
	Port     int            `json:"port"`     // Port
	Username string         `json:"username"` // Username (optional)
	Password string         `json:"password"` // Password (optional, normally not stored)
	AuthType string         `json:"authType"` // Authentication type: password, key
	Name     string         `json:"name"`     // Connection name
}

// RemoteServiceInfo remote service information (returned by capability detection)
type RemoteServiceInfo struct {
	Protocol RemoteProtocol `json:"protocol"`
	Host     string         `json:"host"`    // Listen address (0.0.0.0, 127.0.0.1)
	Port     int            `json:"port"`    // Listen port
	Name     string         `json:"name"`    // Service name
	Running  bool           `json:"running"` // Whether it is running
}

// RemoteProxyStartPayload payload for starting a remote agent
type RemoteProxyStartPayload struct {
	ConnectionID string         `json:"connectionId"` // Connection ID
	Protocol     RemoteProtocol `json:"protocol"`     // Protocol type
	Target       string         `json:"target"`       // Target address host:port
	Timeout      int            `json:"timeout"`      // Timeout (seconds)
}

// RemoteProxyDataPayload payload for remote agent data
type RemoteProxyDataPayload struct {
	ConnectionID string `json:"connectionId"` // Connection ID
	Data         []byte `json:"data"`         // Data
}

// RemoteProxyClosePayload payload for closing a remote agent
type RemoteProxyClosePayload struct {
	ConnectionID string `json:"connectionId"` // Connection ID
	Reason       string `json:"reason"`       // Reason for closing
}
