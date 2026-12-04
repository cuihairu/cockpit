package audit

import (
	"encoding/json"
	"time"

	"github.com/cuihairu/cockpit/internal/storage"
)

// Action operation type
const (
	ActionLogin       = "login"
	ActionLogout      = "logout"
	ActionCreate      = "create"
	ActionUpdate      = "update"
	ActionDelete      = "delete"
	ActionView        = "view"
	ActionExport      = "export"
	ActionImport      = "import"
	ActionStart       = "start"
	ActionStop        = "stop"
	ActionRestart     = "restart"
	ActionTOTPEnable  = "totp_enable"
	ActionTOTPDisable = "totp_disable"
	ActionTOTPVerify  = "totp_verify"
	// ActionRemoteStart / ActionRemoteEnd remote control session start/end
	ActionRemoteStart = "remote_start"
	ActionRemoteEnd   = "remote_end"
	// ActionVaultVerify re-verification of the remote-control credential vault (Aliyun vault mode: re-verify identity
	// before using the management credential, issue a short-lived multi-use vault token)
	ActionVaultVerify = "vault_verify"
	// Compose Stack deployment (see docs/guide/stack-deploy-design.md)
	ActionStackCreate        = "stack_create"
	ActionStackUpdate        = "stack_update"
	ActionStackUp            = "stack_up"
	ActionStackDown          = "stack_down"
	ActionStackRemove        = "stack_remove"
	ActionStackRestart       = "stack_restart"
	ActionStackPull          = "stack_pull"
	ActionStackGitPull       = "stack_git_pull"       // P2 1 Git-to-deploy: pull/attach the stacks repo
	ActionStackWebhookDeploy = "stack_webhook_deploy" // P2 2 webhook-triggered pull+deploy (username=webhook)
	// service health probing and self-healing (see docs/guide/service-health-design.md D9)
	ActionServiceHealthConfig      = "service_health_config"       // probe/whitelist config saved
	ActionServiceHealthHeal        = "service_health_heal"         // self-healing restart succeeded (aggregated agent event, username=cockpit-agent)
	ActionServiceHealthHealFailed  = "service_health_heal_failed"  // self-healing restart failed
	ActionServiceHealthHealBlocked = "service_health_heal_blocked" // non-whitelisted interception (alert only, no action taken)
	// backup management (see docs/guide/backup-design.md)
	ActionBackupRun        = "backup_run"
	ActionBackupRestore    = "backup_restore"
	ActionBackupDeleteFile = "backup_delete_file"
	ActionBackupRemoteSync = "backup_remote_sync" // manually re-sync backup files to the rclone remote (M2 D24)
	// reverse proxy management (see docs/guide/proxy-design.md)
	ActionProxyApply  = "proxy_apply"
	ActionProxyDelete = "proxy_delete"
	// scheduled task management (see docs/guide/cron-design.md)
	ActionCronApply  = "cron_apply"
	ActionCronDelete = "cron_delete"
	// systemd service management (see docs/guide/service-design.md)
	ActionServiceAction = "service_action"
	// execute a Job (see docs/guide/jobs-design.md): runs on creation, terminal state written back to the same record
	ActionJobRun = "job_run"
	// Job cancel (workflow-design W2/W3: a pending not-yet-dispatched job can be cancelled)
	ActionJobCancel = "job_cancel"
	// Job manual retry (task-recovery-design section 6.2): create a new job (new id, retried_from
	// traceability), recording operator / original id / new id / reason
	ActionJobRetry = "job_retry"
	// Job upgrade artifact registration and upgrade intent (agent-upgrade-rollback section 3.4): artifact registration
	// records version/arch/os/sha256, intent records agent/from/to/terminal state
	ActionAgentArtifact = "agent_artifact"
	ActionAgentUpgrade  = "agent_upgrade"
	// Workflow definition changes and runs (see docs/guide/workflow-design.md)
	ActionWorkflowCreate = "workflow_create"
	ActionWorkflowUpdate = "workflow_update"
	ActionWorkflowDelete = "workflow_delete"
	ActionWorkflowRun    = "workflow_run"
	ActionWorkflowCancel = "workflow_cancel"
	// approval gate (workflow-design M2d): high-risk Job submissions awaiting approval and approve/reject. Submission and
	// execution (job_run) are accounted separately - who submitted, who approved, and who executed is distinguishable in the audit.
	ActionApprovalSubmit  = "approval_submit"
	ActionApprovalApprove = "approval_approve"
	ActionApprovalReject  = "approval_reject"
	// anti-drift detection: manually record a baseline "treat current as the source of truth" (see docs/guide/drift-design.md M4)
	ActionDriftRecord = "drift_record"
	// agent execution tracing aggregation (agent-core P5 exec_log; username=cockpit-agent,
	// resource=execution-surface provider). Same accounting as the service_health self-healing aggregation: the audit
	// is stored by the server, the source is tagged cockpit-agent.
	ActionExec = "exec"
	// out-of-band fallback action (see docs/design/oob-openwrt-bootstrap.md phase A): the WOL magic packet
	// is sent by the agent on the LAN, the server forwards it and records the target MAC and the actual send target.
	ActionOobWol = "oob_wol"
	// out-of-band fallback liveness (see same design, phase B): the three-source detection runs on the agent side, the server
	// forwards and records the target IP and port list (the three-state verdict is not stored in the audit, results are returned in the response).
	ActionOobProbe = "oob_probe"
	// read-only multi-Provider discovery negotiation: records the protocol paths attempted; capability conclusions are not stored in the audit,
	// returned to the caller in the discovery response.
	ActionOobDiscover = "oob_discover"
	// out-of-band fallback forwarding orchestration (see same design, phase C): the forwarding rule is written to ubus by the agent, the server
	// double-checks it (confirm_label must equal the rule label) then forwards, recording the spec and rule name.
	// the rule name carries the expiry instant, making it easy to audit when "this rule auto-expires".
	ActionOobRedirect = "oob_redirect"
	// manual forwarding-rule teardown: the same double-check applies before removal (confirm_name must equal the rule name),
	// a second exit path alongside TTL auto-expiry.
	ActionOobRedirectRemove = "oob_redirect_remove"
	// sweep all expired rules on the device: the TTL expiry ledger is in the rule name (cockpit_ prefix +
	// the expired Unix instant), the sweep only removes rules belonging to the prefix whose name instant has already passed.
	ActionOobRedirectSweep = "oob_redirect_sweep"
)

// ResourceStack Compose Stack resource type
const ResourceStack = "stack"

// ResourceBackup backup configuration resource type
const ResourceBackup = "backup"

// ResourceRemoteSession remote control session resource type
const ResourceRemoteSession = "remote_session"

// ResourceRemoteCredential remote-control credential vault resource type (credential save/delete/list)
const ResourceRemoteCredential = "remote_credential"

// ResourceProbe probe configuration resource type
const ResourceProbe = "probe"

// ResourceNotification notification channel resource type
const ResourceNotification = "notification"

// file management actions (only change-class operations recorded; browse/read/download are not)
const (
	ActionFileWrite  = "file_write"
	ActionFileMkdir  = "file_mkdir"
	ActionFileDelete = "file_delete"
	ActionFileRename = "file_rename"
	ActionFileChmod  = "file_chmod"
	ActionFileChown  = "file_chown"
)

// ResourceFile remote file resource type
const ResourceFile = "file"

// ResourceProxySite reverse-proxy site resource type (see docs/guide/proxy-design.md)
const ResourceProxySite = "proxy_site"

// ResourceCronJob scheduled task resource type (see docs/guide/cron-design.md)
const ResourceCronJob = "cron_job"

// ResourceJob execute-a-Job resource type (see docs/guide/jobs-design.md)
const ResourceJob = "job"

// ResourceApproval approval-gate resource type (see docs/guide/workflow-design.md M2d)
const ResourceApproval = "approval"

// ResourceWorkflow Workflow orchestration resource type (definition and run share it, see workflow-design.md)
const ResourceWorkflow = "workflow"

// ResourceService systemd service resource type (see docs/guide/service-design.md)
const ResourceService = "service"

// ResourceRecording session recording resource type (see recording-design.md)
const ResourceRecording = "recording"

// ResourceServerBackup server self database backup resource type (see server-backup-design.md)
const ResourceServerBackup = "server_backup"

// ResourceDriftBaseline drift baseline resource type (manually recorded to treat current as source of truth, drift-design M4)
const ResourceDriftBaseline = "drift_baseline"

// ResourceDNSRecord DNS record resource type (see dns-design.md)
const ResourceDNSRecord = "dns_record"

// ResourceDomain Domain registry resource type (registered/removed alongside DNS writes, dns-design M3)
const ResourceDomain = "domain"

// ResourceAcmeCert ACME certificate issuance resource type (see acme-design.md)
const ResourceAcmeCert = "acme_cert"

// ResourceOverlayMember overlay cloud management plane member/device resource type (see overlay-design.md M2 D14)
const ResourceOverlayMember = "overlay_member"

// ResourceOverlayNetwork overlay host-side network join/leave resource type (see overlay-design.md M3 D29)

// ResourceAgentArtifact agent upgrade artifact resource type (agent-upgrade-rollback section 3.4)
const ResourceAgentArtifact = "agent_artifact"

// ResourceAgentUpgrade agent upgrade intent resource type (agent-upgrade-rollback section 3.4)
const ResourceAgentUpgrade = "agent_upgrade"
const ResourceOverlayNetwork = "overlay_network"

// ResourceDomainBinding service domain binding resource type (see domain-binding-design.md)
const ResourceDomainBinding = "domain_binding"

// ResourceOob out-of-band fallback action resource type (WOL wake etc., see oob-openwrt-bootstrap.md)
const ResourceOob = "oob"

// ResourceCloudAccount multi-cloud account resource type (registry and secret maintenance)
const ResourceCloudAccount = "cloud_account"

// ResourceCloudInstance multi-cloud instance resource type (discovery/lifecycle operations)
const ResourceCloudInstance = "cloud_instance"

// Status status
const (
	StatusSuccess = "success"
	StatusFailure = "failure"
)

// LogEntry log entry
type LogEntry struct {
	UserID     string
	Username   string
	Action     string
	Resource   string
	ResourceID string
	Details    interface{}
	IP         string
	UserAgent  string
	Status     string
}

// Logger audit log recorder
type Logger struct {
	db *storage.DB
}

// NewLogger creates a new log recorder
func NewLogger(db *storage.DB) *Logger {
	return &Logger{db: db}
}

// Log records an audit log
func (l *Logger) Log(entry *LogEntry) error {
	detailsJSON := ""
	if entry.Details != nil {
		bytes, err := json.Marshal(entry.Details)
		if err == nil {
			detailsJSON = string(bytes)
		}
	}

	log := &storage.AuditLog{
		UserID:     entry.UserID,
		Username:   entry.Username,
		Action:     entry.Action,
		Resource:   entry.Resource,
		ResourceID: entry.ResourceID,
		Details:    detailsJSON,
		IP:         entry.IP,
		UserAgent:  entry.UserAgent,
		Status:     entry.Status,
		CreatedAt:  time.Now(),
	}

	return l.db.CreateAuditLog(log)
}

// LogSuccess records a successful operation
func (l *Logger) LogSuccess(username, action, resource, resourceID string, details interface{}, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:   username,
		Action:     action,
		Resource:   resource,
		ResourceID: resourceID,
		Details:    details,
		IP:         ip,
		UserAgent:  userAgent,
		Status:     StatusSuccess,
	})
}

// LogFailure records a failed operation
func (l *Logger) LogFailure(username, action, resource, resourceID string, details interface{}, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:   username,
		Action:     action,
		Resource:   resource,
		ResourceID: resourceID,
		Details:    details,
		IP:         ip,
		UserAgent:  userAgent,
		Status:     StatusFailure,
	})
}

// LogLogin records a login
func (l *Logger) LogLogin(username string, success bool, ip, userAgent string) error {
	status := StatusSuccess
	if !success {
		status = StatusFailure
	}
	return l.Log(&LogEntry{
		Username:  username,
		Action:    ActionLogin,
		Resource:  "user",
		Details:   map[string]interface{}{"login_type": "password"},
		IP:        ip,
		UserAgent: userAgent,
		Status:    status,
	})
}

// LogLogout records a logout
func (l *Logger) LogLogout(username string, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:  username,
		Action:    ActionLogout,
		Resource:  "user",
		IP:        ip,
		UserAgent: userAgent,
		Status:    StatusSuccess,
	})
}

// LogResource records a resource operation
func (l *Logger) LogResource(username, action, resource, resourceID string, details interface{}, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:   username,
		Action:     action,
		Resource:   resource,
		ResourceID: resourceID,
		Details:    details,
		IP:         ip,
		UserAgent:  userAgent,
		Status:     StatusSuccess,
	})
}

// LogTOTPEnabled records a TOTP enable
func (l *Logger) LogTOTPEnabled(userID, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:  userID,
		Action:    ActionTOTPEnable,
		Resource:  "totp",
		IP:        ip,
		UserAgent: userAgent,
		Status:    StatusSuccess,
	})
}

// LogTOTPDisabled records a TOTP disable
func (l *Logger) LogTOTPDisabled(userID, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:  userID,
		Action:    ActionTOTPDisable,
		Resource:  "totp",
		IP:        ip,
		UserAgent: userAgent,
		Status:    StatusSuccess,
	})
}

// LogTOTPVerified records a TOTP verification
func (l *Logger) LogTOTPVerified(userID, ip, userAgent string, usedBackup bool) error {
	details := map[string]interface{}{"used_backup": usedBackup}
	return l.Log(&LogEntry{
		Username:  userID,
		Action:    ActionTOTPVerify,
		Resource:  "totp",
		Details:   details,
		IP:        ip,
		UserAgent: userAgent,
		Status:    StatusSuccess,
	})
}

// LogTOTPFailed records a TOTP verification failure
func (l *Logger) LogTOTPFailed(userID, ip, userAgent string) error {
	return l.Log(&LogEntry{
		Username:  userID,
		Action:    ActionTOTPVerify,
		Resource:  "totp",
		IP:        ip,
		UserAgent: userAgent,
		Status:    StatusFailure,
	})
}

// RemoteSessionDetails remote control session audit details
//
// sensitive fields (password/private key) are guaranteed by the caller not to be written.
type RemoteSessionDetails struct {
	Protocol   string `json:"protocol"`
	AgentID    string `json:"agent_id"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Session    string `json:"session_id"`
	Egress     string `json:"egress,omitempty"`      // summary of the egress policy matched
	Duration   string `json:"duration,omitempty"`    // end event only
	Reason     string `json:"reason,omitempty"`      // end event only
	AuthSource string `json:"auth_source,omitempty"` // credential source: saved (vault) / user (entered live); empty = no credential (e.g. VNC anonymous, agent default key)
}

// LogRemoteSession records an audit log for a remote control session
//
// action takes ActionRemoteStart or ActionRemoteEnd; status takes StatusSuccess/StatusFailure.
func (l *Logger) LogRemoteSession(action, userID, username, status, ip, userAgent string, details *RemoteSessionDetails) error {
	return l.Log(&LogEntry{
		UserID:     userID,
		Username:   username,
		Action:     action,
		Resource:   ResourceRemoteSession,
		ResourceID: details.Session,
		Details:    details,
		IP:         ip,
		UserAgent:  userAgent,
		Status:     status,
	})
}
