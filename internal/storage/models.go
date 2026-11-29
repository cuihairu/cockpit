package storage

import (
	"time"

	"gorm.io/gorm"
)

// Agent Agent data model
type Agent struct {
	ID           string       `gorm:"primaryKey" json:"id"`
	Hostname     string       `gorm:"index" json:"hostname"`
	IP           string       `json:"ip"`
	LocalIPs     []string     `gorm:"serializer:json" json:"localIps,omitempty"`
	Region       string       `gorm:"index" json:"region"`
	Zone         string       `gorm:"index" json:"zone"`
	Version      string       `json:"version"`
	Capabilities []Capability `gorm:"serializer:capconf" json:"capabilities"`
	Status       string       `gorm:"index;default:offline" json:"status"` // online, offline
	LastSeen     time.Time    `json:"lastSeen"`
	FirstSeen    time.Time    `json:"firstSeen"`
	// StartedAt is when the agent process started this time (reported in agent heartbeats).
	// Unlike system uptime: it refreshes on process restart; the list's "online duration" is computed from it
	StartedAt time.Time `gorm:"index" json:"startedAt"`
	// Services is the set of services exposed on this machine (SSH/RDP/VNC/telnet + ports),
	// refreshed by agent probes and reported with heartbeats. Clients only get entries for protocols actually open
	Services  []AgentService `gorm:"serializer:json" json:"services"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`

	// Virtualization info
	VirtType string `gorm:"index" json:"virtType"` // kvm, vmware, docker, none
	VirtRole string `json:"virtRole"`              // guest, host

	// Labels (supports complex types)
	Labels map[string]interface{} `gorm:"serializer:json" json:"labels"`

	// Metadata: custom key-value store reported by the agent
	Metadata map[string]interface{} `gorm:"serializer:json" json:"metadata,omitempty"`

	// Auth: SecretHash stores the hash of the Agent authentication secret
	SecretHash string `gorm:"column:secret_hash" json:"-"`

	// Associated resources
	ComputeInstances []ComputeInstance `gorm:"foreignKey:AgentID" json:"-"`
	Domains          []Domain          `gorm:"foreignKey:AgentID" json:"-"`
	Certificates     []Certificate     `gorm:"foreignKey:AgentID" json:"-"`
	ServiceCatalog   []Service         `gorm:"foreignKey:AgentID" json:"-"`
	Gateways         []Gateway         `gorm:"foreignKey:AgentID" json:"-"`
	Storages         []Storage         `gorm:"foreignKey:AgentID" json:"-"`
}

// Capability capability definition
type Capability struct {
	Type    string `json:"type"`
	Version string `json:"version"`
	// Endpoint/Metadata align with the protocol.Capability and web Capability types —
	// the metadata/endpoint fields of the REST response (P0 frontend/backend protocol consistency, 2026-09-24).
	// Config is reserved for inventory-declared capability config (inventory/sync.go),
	// a different meaning from agent-reported metadata; both coexist without excluding each other.
	Endpoint string                 `json:"endpoint,omitempty"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
	// Access permission state (readonly|writable, P0 Agent contract first slice 2026-11-21):
	// a direct mapping of agent-reported protocol.Capability.Access. An empty string (old data/old agents)
	// is treated as readonly by consumers (fail-closed).
	Access string `json:"access,omitempty"`
	// Config inventory-declared capability configuration (inventory/sync.go): on persistence it is
	// serialized and encrypted into ConfigEnc (plaintext exists only in memory, vault-design.md V6 second wave)
	Config    map[string]interface{} `json:"config,omitempty"`
	ConfigEnc string                 `json:"config_enc,omitempty"`
}

// AgentService is the machine's exposed service surface reported by the agent (SSH/RDP/VNC/telnet...).
// Unlike the agent's self-reported Labels (free-form key-value): this is the platform-recognized
// "connectable entry", and clients decide which protocol buttons to show based on it.
type AgentService struct {
	Protocol    string   `json:"protocol"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Name        string   `json:"name,omitempty"`
	Running     bool     `json:"running"`
	AuthMethods []string `json:"authMethods,omitempty"`
	// DetectedAt is the time of this detection
	DetectedAt time.Time `json:"detectedAt"`
}

// ComputeInstance compute instance
type ComputeInstance struct {
	ID        string            `gorm:"primaryKey" json:"id"`
	Name      string            `gorm:"index" json:"name"`
	AgentID   string            `gorm:"index;not null" json:"agentId"`
	Type      string            `gorm:"index" json:"type"` // vm, container, baremetal
	Provider  string            `json:"provider"`          // pve, docker, etc
	Region    string            `gorm:"index" json:"region"`
	Zone      string            `gorm:"index" json:"zone"`
	Status    string            `gorm:"index" json:"status"` // running, stopped, error
	CPUCores  int               `json:"cpuCores"`
	MemoryMB  int               `json:"memoryMb"`
	DiskGB    int               `json:"diskGb"`
	IPv4      string            `json:"ipv4"`
	IPv6      string            `json:"ipv6"`
	Tags      []string          `gorm:"serializer:json" json:"tags"`
	Labels    map[string]string `gorm:"serializer:json" json:"labels"`
	CreatedAt time.Time         `json:"createdAt"`
	UpdatedAt time.Time         `json:"updatedAt"`

	Agent *Agent `gorm:"foreignKey:AgentID" json:"-"`
}

// Domain domain
type Domain struct {
	ID        string            `gorm:"primaryKey" json:"id"`
	Domain    string            `gorm:"uniqueIndex;not null" json:"domain"`
	AgentID   *string           `gorm:"index" json:"agentId"`
	Provider  string            `json:"provider"`
	Status    string            `gorm:"index" json:"status"` // active, expired, pending
	ExpiresAt *time.Time        `json:"expiresAt"`
	AutoRenew bool              `gorm:"default:false" json:"autoRenew"`
	Tags      []string          `gorm:"serializer:json" json:"tags"`
	Labels    map[string]string `gorm:"serializer:json" json:"labels"`
	CreatedAt time.Time         `json:"createdAt"`
	UpdatedAt time.Time         `json:"updatedAt"`

	Agent        *Agent        `gorm:"foreignKey:AgentID" json:"-"`
	Certificates []Certificate `gorm:"foreignKey:DomainID" json:"-"`
}

// Certificate SSL certificate
type Certificate struct {
	ID              string            `gorm:"primaryKey" json:"id"`
	DomainID        *string           `gorm:"index" json:"domainId"`
	AgentID         *string           `gorm:"index" json:"agentId"`
	DomainName      string            `gorm:"not null;index" json:"domainName"`
	Issuer          string            `json:"issuer"`
	Status          string            `gorm:"index" json:"status"` // valid, expiring, expired
	ExpiresAt       time.Time         `gorm:"index" json:"expiresAt"`
	AutoRenew       bool              `gorm:"default:false" json:"autoRenew"`
	RenewBeforeDays int               `gorm:"default:30" json:"renewBeforeDays"`
	Tags            []string          `gorm:"serializer:json" json:"tags"`
	Labels          map[string]string `gorm:"serializer:json" json:"labels"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`

	Domain *Domain `gorm:"foreignKey:DomainID" json:"-"`
	Agent  *Agent  `gorm:"foreignKey:AgentID" json:"-"`
}

// Service service
type Service struct {
	ID             string            `gorm:"primaryKey" json:"id"`
	Name           string            `gorm:"index" json:"name"`
	AgentID        *string           `gorm:"index" json:"agentId"`
	Type           string            `json:"type"` // http, tcp, database
	URL            string            `json:"url"`
	Status         string            `gorm:"index" json:"status"` // up, down, degraded
	ResponseTimeMs int               `json:"responseTimeMs"`
	LastCheck      *time.Time        `json:"lastCheck"`
	Tags           []string          `gorm:"serializer:json" json:"tags"`
	Labels         map[string]string `gorm:"serializer:json" json:"labels"`
	CreatedAt      time.Time         `json:"createdAt"`
	UpdatedAt      time.Time         `json:"updatedAt"`

	Agent *Agent `gorm:"foreignKey:AgentID" json:"-"`
}

// Gateway gateway
type Gateway struct {
	ID        string            `gorm:"primaryKey" json:"id"`
	Name      string            `gorm:"index" json:"name"`
	AgentID   string            `gorm:"index;not null" json:"agentId"`
	Type      string            `json:"type"` // openwrt, pfsense, etc
	IPv4      string            `json:"ipv4"`
	IPv6      string            `json:"ipv6"`
	Upstream  string            `json:"upstream"`
	Status    string            `gorm:"index" json:"status"`
	Tags      []string          `gorm:"serializer:json" json:"tags"`
	Labels    map[string]string `gorm:"serializer:json" json:"labels"`
	CreatedAt time.Time         `json:"createdAt"`
	UpdatedAt time.Time         `json:"updatedAt"`

	Agent *Agent `gorm:"foreignKey:AgentID" json:"-"`
}

// Storage storage
type Storage struct {
	ID          string            `gorm:"primaryKey" json:"id"`
	Name        string            `gorm:"index" json:"name"`
	AgentID     string            `gorm:"index;not null" json:"agentId"`
	Type        string            `json:"type"` // nfs, iscsi, local, ceph
	Path        string            `json:"path"`
	TotalGB     int               `json:"totalGb"`
	UsedGB      int               `json:"usedGb"`
	AvailableGB int               `json:"availableGb"`
	Status      string            `gorm:"index" json:"status"`
	Tags        []string          `gorm:"serializer:json" json:"tags"`
	Labels      map[string]string `gorm:"serializer:json" json:"labels"`
	CreatedAt   time.Time         `json:"createdAt"`
	UpdatedAt   time.Time         `json:"updatedAt"`

	Agent *Agent `gorm:"foreignKey:AgentID" json:"-"`
}

// BeforeCreate GORM hook
func (a *Agent) BeforeCreate(tx *gorm.DB) error {
	now := time.Now()
	a.FirstSeen = now
	a.LastSeen = now
	if a.Status == "" {
		a.Status = "offline"
	}
	return nil
}

// ComputeInstanceFilter compute instance filter conditions
type ComputeInstanceFilter struct {
	Region string
	Zone   string
	Type   string
	Status string
}

// Stack Compose Stack index cache (the source of truth is the stack directory on the Agent host,
// see docs/guide/stack-deploy-design.md; this table exists only for cross-Agent aggregate views and
// grayed-out display when offline)
type Stack struct {
	ID             uint      `gorm:"primarykey" json:"id"`
	AgentID        string    `gorm:"index;uniqueIndex:idx_stack_agent_name" json:"agentId"`
	Name           string    `gorm:"uniqueIndex:idx_stack_agent_name" json:"name"`
	Running        int       `json:"running"`
	Total          int       `json:"total"`
	LastAction     string    `json:"lastAction"`
	LastStatus     string    `json:"lastStatus"`
	LastDeployedAt int64     `json:"lastDeployedAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// StackDeployment Compose Stack deployment history (server-side record, M1.5).
// A running record is inserted when a lifecycle action (up/down/restart/pull/remove) is dispatched,
// and filled in by the server's background polling task once it reaches a terminal state.
type StackDeployment struct {
	ID         uint   `gorm:"primarykey" json:"id"`
	AgentID    string `gorm:"index:idx_stack_deploy_agent_stack;size:64" json:"agentId"`
	StackName  string `gorm:"index:idx_stack_deploy_agent_stack;size:64" json:"stackName"`
	Action     string `gorm:"size:16" json:"action"`
	Status     string `gorm:"size:16" json:"status"` // running / success / failed
	TaskID     string `gorm:"index;size:64" json:"taskId"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"` // 0 = not yet finished
}

// BackupConfig backup job configuration (data source for server scheduling; backup files are generated locally on the Agent side,
// see docs/guide/backup-design.md)
type BackupConfig struct {
	ID         uint      `gorm:"primarykey" json:"id"`
	AgentID    string    `gorm:"index;size:64" json:"agentId"`
	Name       string    `gorm:"size:64" json:"name"`      // backup file name prefix
	Sources    string    `gorm:"type:text" json:"sources"` // JSON array string, list of source paths
	DestDir    string    `gorm:"size:512" json:"destDir"`
	Schedule   string    `gorm:"size:32" json:"schedule"`            // manual / daily@HH:mm / every:Nh
	Retention  int       `json:"retention"`                          // number of copies to keep, 0 = no cleanup
	RemoteDest string    `gorm:"size:512" json:"remoteDest"`         // rclone remote target remote:path, empty = off-site copy disabled (M2 D20)
	PreHook    string    `gorm:"size:1024" json:"preHook,omitempty"` // database hot-backup command run before packaging, empty = skip (M3 D26)
	Enabled    bool      `json:"enabled"`
	LastRunAt  int64     `json:"lastRunAt"`
	NextRunAt  int64     `json:"nextRunAt"`                 // always 0 for manual
	LastStatus string    `gorm:"size:16" json:"lastStatus"` // "" / running / success / failed
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// BackupRun record of a single backup run. A running row is inserted when backup.run is dispatched,
// and filled in by the server polling task once it reaches a terminal state (reuses the StackDeployment pattern).
type BackupRun struct {
	ID       uint   `gorm:"primarykey" json:"id"`
	ConfigID uint   `gorm:"index" json:"configId"`
	TaskID   string `gorm:"size:64" json:"taskId"`
	Status   string `gorm:"size:16" json:"status"` // running / success / failed / timeout
	File     string `gorm:"size:256" json:"file"`  // backup file name (without directory)
	Size     int64  `json:"size"`
	Error    string `gorm:"size:512" json:"error,omitempty"`
	// M2 D20: a successful local package counts as success; an rclone push failure is only recorded here (D21)
	RemoteStatus string `gorm:"size:16" json:"remoteStatus,omitempty"` // ""/ok/failed
	RemoteError  string `gorm:"size:512" json:"remoteError,omitempty"`
	StartedAt    int64  `json:"startedAt"`
	FinishedAt   int64  `json:"finishedAt"` // 0 = not yet finished
}

// RemoteCredential remote-control credential vault: each login user has at most one set of
// credentials per (agent, host, port, protocol) target (the Aliyun Workbench password-box mode).
// Password/PrivateKey are stored only as AES-GCM ciphertext (storage.Encrypt, key
// TOTP_ENCRYPTION_KEY). The list API only returns metadata; the plaintext is decrypted and used
// solely at connection injection (the use_saved path of handleTicketCreate) and never sent back to the browser.
type RemoteCredential struct {
	// Five columns form a joint unique key: one set per user per target; repeated saves are treated as updates
	ID       string `gorm:"primaryKey" json:"id"`
	UserID   string `gorm:"uniqueIndex:idx_remote_cred_target" json:"userId"`
	AgentID  string `gorm:"uniqueIndex:idx_remote_cred_target" json:"agentId"`
	Host     string `gorm:"uniqueIndex:idx_remote_cred_target" json:"host"`
	Port     int    `gorm:"uniqueIndex:idx_remote_cred_target" json:"port"`
	Protocol string `gorm:"size:16;uniqueIndex:idx_remote_cred_target" json:"protocol"` // ssh / rdp / vnc

	Username      string    `json:"username"`
	Domain        string    `json:"domain,omitempty"`
	PasswordEnc   string    `json:"-"` // ciphertext, never serialized to json
	PrivateKeyEnc string    `json:"-"` // ciphertext, never serialized to json
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}
