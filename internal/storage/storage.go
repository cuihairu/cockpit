package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// ErrNotFound is the record-not-found error.
var ErrNotFound = errors.New("record not found")

// VacuumInto backs the database up online to a target file (compact complete copy, SQLite 3.27+).
// The target file must not exist; the artifact can be renamed back into place to restore (see
// docs/guide/server-backup-design.md).
func (d *DB) VacuumInto(path string) error {
	return d.db.Exec("VACUUM INTO ?", path).Error
}

// DB wraps the database.
type DB struct {
	db *gorm.DB
	mu sync.RWMutex
}

// Config is the database configuration.
type Config struct {
	Path     string          // database file path
	LogLevel logger.LogLevel // log level
}

// Open opens a database connection.
func Open(cfg Config) (*DB, error) {
	if cfg.Path == "" {
		cfg.Path = "cockpit.db"
	}

	// Ensure the directory exists
	dir := filepath.Dir(cfg.Path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("create directory: %w", err)
	}

	// Configure GORM
	logLevel := cfg.LogLevel
	if logLevel == 0 {
		logLevel = logger.Silent // silent by default
	}

	db, err := gorm.Open(sqlite.Open(cfg.Path), &gorm.Config{
		Logger: logger.Default.LogMode(logLevel),
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	// Configure the connection pool (after gorm.Open succeeds the handle is certainly ready; db.DB() has no failure path)
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1) // SQLite
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(time.Hour)

	d := &DB{db: db}

	// Auto-migrate
	if err := d.migrate(); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}

	return d, nil
}

// Close closes the database.
func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	sqlDB, err := d.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// Gorm exposes the underlying gorm handle (the vault package writes its vault_entries table to the same
// sqlite, vault-design.md V4; existing mu-lock semantics are not bypassed; initialization/read-only paths only).
func (d *DB) Gorm() *gorm.DB {
	return d.db
}

// migrate runs database migrations.
func (d *DB) migrate() error {
	if err := d.db.AutoMigrate(
		&User{},
		&Agent{},
		&Alert{},
		&ComputeInstance{},
		&Domain{},
		&Certificate{},
		&Service{},
		&Gateway{},
		&Storage{},
		&AuditLog{},
		&Proxy{},
		&SystemMetric{},
		&SystemInfoSnapshot{},
		&Stack{},
		&StackDeployment{},
		&Setting{},
		&BackupConfig{},
		&BackupRun{},
		&ProbeResult{},
		&ProbeTargetSnapshot{},
		&ProbeWindow{},
		&TerminalRecording{},
		&DDNSConfig{},
		&AcmeAccount{},
		&AcmeCert{},
		&CloudAccount{},
		&CloudInstance{},
		&CloudOperationRecord{},
		&AcmeDeployTarget{},
		&DomainBinding{},
		&Role{},
		&RemoteCredential{},
		&Job{},
		&Workflow{},
		&WorkflowRun{},
		&Approval{},
		&AgentTag{},
		&AgentTagAssignment{},
		&AgentArtifact{},
		&AgentUpgrade{},
	); err != nil {
		return err
	}

	// One-time migration of ACME single-target bindings → deployment target table (D-2026-10-12-3, idempotent)
	if err := backfillAcmeDeployTargets(d); err != nil {
		return err
	}

	// Idempotent seed of built-in roles + D9 legacy migration (role=user → viewer),
	// see docs/guide/rbac-design.md
	return d.SeedRoles()
}

// Session creates a new session.
func (d *DB) Session() *gorm.DB {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.db.Session(&gorm.Session{})
}

// ============ Agent operations ============

// UpsertAgent inserts or updates an Agent.
// Existing rows get non-zero fields via explicit Updates: GORM's Assign(struct) does not
// persist to an existing record (it only applies on create), which long masked "reconnect updates"; zero
// fields are skipped; caller-unconstructed fields (FirstSeen/SecretHash, etc.) keep stored values.
func (d *DB) UpsertAgent(agent *Agent) error {
	if _, err := d.GetAgent(agent.ID); err != nil {
		return d.db.Create(agent).Error
	}
	fields, err := agentUpdateFields(agent)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		return nil
	}
	return d.db.Model(&Agent{}).
		Where("id = ?", agent.ID).
		Updates(fields).Error
}

// agentUpdateFields extracts non-zero fields; SecretHash is written only when the caller supplies it.
// Serializer fields (Capabilities/Labels) skip Updates(map)'s schema serialization; they must be
// JSON-marshaled manually and written as strings, else the driver errors on a raw struct.
// Capabilities first go through encryptCapabilityConfigs (capability_crypto.go, the same transformation
// as the Create path's capconf serializer); failures propagate, never silently skipped.
func agentUpdateFields(a *Agent) (map[string]interface{}, error) {
	u := map[string]interface{}{}
	if a.Hostname != "" {
		u["hostname"] = a.Hostname
	}
	if a.IP != "" {
		u["ip"] = a.IP
	}
	if a.Region != "" {
		u["region"] = a.Region
	}
	if a.Zone != "" {
		u["zone"] = a.Zone
	}
	if a.Version != "" {
		u["version"] = a.Version
	}
	if len(a.Capabilities) > 0 {
		enc, err := encryptCapabilityConfigs(a.Capabilities)
		if err != nil {
			return nil, err
		}
		if b, err := json.Marshal(enc); err == nil {
			u["capabilities"] = string(b)
		}
	}
	if a.Status != "" {
		u["status"] = a.Status
	}
	if !a.LastSeen.IsZero() {
		u["last_seen"] = a.LastSeen
	}
	if !a.StartedAt.IsZero() {
		u["started_at"] = a.StartedAt
	}
	// The service surface allows the meaningful empty set "all off": a re-probe finding
	// ssh/rdp/vnc gone reports an empty slice and the stale rows must be cleared (writing
	// only when len>0 would leave shut-down services hanging in the list forever)
	if a.Services != nil {
		if b, err := json.Marshal(a.Services); err == nil {
			u["services"] = string(b)
		}
	}
	if a.VirtType != "" {
		u["virt_type"] = a.VirtType
	}
	if a.VirtRole != "" {
		u["virt_role"] = a.VirtRole
	}
	if len(a.Labels) > 0 {
		if b, err := json.Marshal(a.Labels); err == nil {
			u["labels"] = string(b)
		}
	}
	if len(a.LocalIPs) > 0 {
		if b, err := json.Marshal(a.LocalIPs); err == nil {
			u["local_ips"] = string(b)
		}
	}
	if len(a.Metadata) > 0 {
		if b, err := json.Marshal(a.Metadata); err == nil {
			u["metadata"] = string(b)
		}
	}
	if a.SecretHash != "" {
		u["secret_hash"] = a.SecretHash
	}
	return u, nil
}

// GetAgent returns a single Agent.
func (d *DB) GetAgent(id string) (*Agent, error) {
	var agent Agent
	err := d.db.First(&agent, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &agent, err
}

// ListAgents returns the Agent list.
func (d *DB) ListAgents() ([]*Agent, error) {
	var agents []*Agent
	err := d.db.Order("hostname").Find(&agents).Error
	return agents, err
}

// ListAgentsByRegion returns Agents by region.
func (d *DB) ListAgentsByRegion(region string) ([]*Agent, error) {
	var agents []*Agent
	err := d.db.Where("region = ?", region).Order("zone, hostname").Find(&agents).Error
	return agents, err
}

// DeleteAgent deletes an Agent (also clearing tag associations to avoid dangling rows).
func (d *DB) DeleteAgent(id string) error {
	if err := d.ClearAgentTags(id); err != nil {
		return err
	}
	return d.db.Delete(&Agent{}, "id = ?", id).Error
}

// UpdateAgentStatus updates the Agent status.
func (d *DB) UpdateAgentStatus(id string, status string, lastSeen time.Time) error {
	return d.db.Model(&Agent{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"status":    status,
			"last_seen": lastSeen,
		}).Error
}

// UpdateAgentPresence refreshes the agent's start time and service surface (heartbeat path).
// Zero startedAt is skipped (old agents lack the field); services is skipped when nil,
// while an empty slice clears it (all services off is a meaningful state).
func (d *DB) UpdateAgentPresence(id string, startedAt time.Time, services []AgentService) error {
	updates := map[string]interface{}{}
	if !startedAt.IsZero() {
		updates["started_at"] = startedAt
	}
	if services != nil {
		if b, err := json.Marshal(services); err == nil {
			updates["services"] = string(b)
		}
	}
	if len(updates) == 0 {
		return nil
	}
	return d.db.Model(&Agent{}).Where("id = ?", id).Updates(updates).Error
}

// TouchAgentLastSeen writes DB last_seen back on the heartbeat path. last_seen used to be persisted only on
// register/disconnect, so any non-graceful restart left the row fake-online, robbing staleness detection of its
// basis (D-2026-10-08-3 root cause 1); a 30s single-row UPDATE is no load for SQLite.
func (d *DB) TouchAgentLastSeen(id string, ts time.Time) error {
	return d.db.Model(&Agent{}).Where("id = ?", id).
		Update("last_seen", ts).Error
}

// MarkStaleAgentsOffline batch-flips rows whose last_seen is older than cutoff and still marked online
// to offline (D-2026-10-08-3: fake-online rows from restarts / non-graceful disconnects). Select first, then update,
// returning the changed IDs so callers release in-memory registry resources and log; already-offline rows are untouched.
func (d *DB) MarkStaleAgentsOffline(cutoff time.Time) ([]string, error) {
	var ids []string
	if err := d.db.Model(&Agent{}).
		Where("status = ? AND last_seen < ?", "online", cutoff).
		Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if err := d.db.Model(&Agent{}).
		Where("id IN ?", ids).
		Update("status", "offline").Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// ListSystemInfoSnapshotsByAgent fetches system info snapshots in bulk (the
// Agent list page shows OS/arch columns; avoids one query per machine).
func (d *DB) ListSystemInfoSnapshotsByAgent(agentIDs []string) (map[string]*SystemInfoSnapshot, error) {
	result := make(map[string]*SystemInfoSnapshot, len(agentIDs))
	if len(agentIDs) == 0 {
		return result, nil
	}
	var snapshots []*SystemInfoSnapshot
	if err := d.db.Where("agent_id IN ?", agentIDs).Find(&snapshots).Error; err != nil {
		return nil, err
	}
	for _, s := range snapshots {
		result[s.AgentID] = s
	}
	return result, nil
}

// DeleteAgents batch-deletes agent records while clearing their tag associations and fed-in resources.
// It returns the IDs actually deleted. Used by "one-click cleanup of offline agents".
func (d *DB) DeleteAgents(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	var removed []string
	err := d.db.Transaction(func(tx *gorm.DB) error {
		for _, id := range ids {
			var agent Agent
			if err := tx.First(&agent, "id = ?", id).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return err
			}
			// Detach tag associations first: AgentTagAssignment has no foreign-key constraint,
			// and leftover dangling rows inflate a tag's server count (the single-row DeleteAgent path does the same)
			if err := tx.Where("agent_id = ?", id).Delete(&AgentTagAssignment{}).Error; err != nil {
				return err
			}
			if err := tx.Delete(&agent).Error; err != nil {
				return err
			}
			removed = append(removed, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// CleanupOfflineAgents cleans up offline Agents.
// timeout > 0: clean agents whose last_seen is older than timeout (no status condition stacked on —
// after a non-graceful restart the DB keeps dead status=online rows; last_seen is the hard evidence);
// timeout == 0: clean every agent with status=offline.
func (d *DB) CleanupOfflineAgents(timeout time.Duration) ([]string, error) {
	query := d.db.Where("status = ?", "offline")
	if timeout > 0 {
		cutoff := time.Now().Add(-timeout)
		query = d.db.Where("last_seen < ?", cutoff)
	}

	var agents []*Agent
	if err := query.Find(&agents).Error; err != nil {
		return nil, err
	}

	var removed []string
	for _, agent := range agents {
		if err := d.ClearAgentTags(agent.ID); err != nil {
			return nil, err
		}
		if err := d.db.Delete(agent).Error; err == nil {
			removed = append(removed, agent.ID)
		}
	}

	return removed, nil
}

// UpdateAgentSecret updates the Agent secret hash.
func (d *DB) UpdateAgentSecret(agentID, secretHash string) error {
	return d.db.Model(&Agent{}).
		Where("id = ?", agentID).
		Update("secret_hash", secretHash).Error
}

// hashAgentSecret is an injection point: bcrypt does not fail on valid input, so the error branch exists only for test coverage.
var hashAgentSecret = HashAgentSecret

// RegenerateAgentSecret regenerates the Agent secret (returns the new plaintext secret and its hash).
func (d *DB) RegenerateAgentSecret(agentID string) (string, error) {
	secret, err := GenerateAgentSecret()
	if err != nil {
		return "", err
	}
	hash, err := hashAgentSecret(secret)
	if err != nil {
		return "", err
	}
	if err := d.UpdateAgentSecret(agentID, hash); err != nil {
		return "", err
	}
	return secret, nil
}

// ============ ComputeInstance operations ============

// UpsertComputeInstance inserts or updates a compute instance.
func (d *DB) UpsertComputeInstance(inst *ComputeInstance) error {
	var existing ComputeInstance
	if err := d.db.First(&existing, "id = ?", inst.ID).Error; err != nil {
		// Not found: create
		return d.db.Create(inst).Error
	}
	// Found: update all fields
	inst.CreatedAt = existing.CreatedAt
	return d.db.Save(inst).Error
}

// GetComputeInstance returns a single compute instance.
func (d *DB) GetComputeInstance(id string) (*ComputeInstance, error) {
	var inst ComputeInstance
	err := d.db.Preload("Agent").First(&inst, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &inst, err
}

// ListComputeInstances returns the compute instance list.
func (d *DB) ListComputeInstances(filter *ComputeInstanceFilter) ([]*ComputeInstance, error) {
	query := d.db.Model(&ComputeInstance{})

	if filter != nil {
		if filter.Region != "" {
			query = query.Where("region = ?", filter.Region)
		}
		if filter.Zone != "" {
			query = query.Where("zone = ?", filter.Zone)
		}
		if filter.Type != "" {
			query = query.Where("type = ?", filter.Type)
		}
		if filter.Status != "" {
			query = query.Where("status = ?", filter.Status)
		}
	}

	var instances []*ComputeInstance
	err := query.Preload("Agent").Order("name").Find(&instances).Error
	return instances, err
}

// DeleteComputeInstance deletes a compute instance.
func (d *DB) DeleteComputeInstance(id string) error {
	return d.db.Delete(&ComputeInstance{}, "id = ?", id).Error
}

// ============ Domain operations ============

// UpsertDomain inserts or updates a domain (same as UpsertAgent: Assign(struct) does not
// persist to an existing record, so non-zero fields go through explicit Updates). Note that
// the bool AutoRenew cannot distinguish "unset" from false — false is not written, keeping the
// stored value; AgentID rebinding goes through UpdateDomainAgentID.
func (d *DB) UpsertDomain(domain *Domain) error {
	if _, err := d.GetDomain(domain.ID); err != nil {
		return d.db.Create(domain).Error
	}
	fields := domainUpdateFields(domain)
	if len(fields) == 0 {
		return nil
	}
	return d.db.Model(&Domain{}).
		Where("id = ?", domain.ID).
		Updates(fields).Error
}

// domainUpdateFields extracts non-zero fields (serializer fields use manual JSON, as in agentUpdateFields).
func domainUpdateFields(dm *Domain) map[string]interface{} {
	u := map[string]interface{}{}
	if dm.Domain != "" {
		u["domain"] = dm.Domain
	}
	if dm.AgentID != nil {
		u["agent_id"] = *dm.AgentID
	}
	if dm.Provider != "" {
		u["provider"] = dm.Provider
	}
	if dm.Status != "" {
		u["status"] = dm.Status
	}
	if dm.ExpiresAt != nil {
		u["expires_at"] = *dm.ExpiresAt
	}
	if len(dm.Tags) > 0 {
		if b, err := json.Marshal(dm.Tags); err == nil {
			u["tags"] = string(b)
		}
	}
	if len(dm.Labels) > 0 {
		if b, err := json.Marshal(dm.Labels); err == nil {
			u["labels"] = string(b)
		}
	}
	return u
}

// UpdateDomainAgentID corrects domain monitoring-item ownership (domain-binding D5 rebinding).
// Explicit Updates map: GORM's Assign(struct) does not persist when the record already exists,
// so it cannot carry rebinding semantics.
func (d *DB) UpdateDomainAgentID(id, agentID string) error {
	return d.db.Model(&Domain{}).
		Where("id = ?", id).
		Update("agent_id", agentID).Error
}

// UpdateDomainStatus updates the domain probe status.
func (d *DB) UpdateDomainStatus(id, status string) error {
	return d.db.Model(&Domain{}).Where("id = ?", id).Update("status", status).Error
}

// GetDomain returns a single domain.
func (d *DB) GetDomain(id string) (*Domain, error) {
	var domain Domain
	err := d.db.Preload("Agent").Preload("Certificates").First(&domain, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &domain, err
}

// GetDomainByName returns a domain by name.
func (d *DB) GetDomainByName(domain string) (*Domain, error) {
	var dom Domain
	err := d.db.Preload("Agent").First(&dom, "domain = ?", domain).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &dom, err
}

// ListDomains returns the domain list.
func (d *DB) ListDomains() ([]*Domain, error) {
	var domains []*Domain
	err := d.db.Preload("Certificates").Order("domain").Find(&domains).Error
	return domains, err
}

// DeleteDomain deletes a domain.
func (d *DB) DeleteDomain(id string) error {
	return d.db.Delete(&Domain{}, "id = ?", id).Error
}

// ============ Certificate operations ============

// UpsertCertificate inserts or updates a certificate.
func (d *DB) UpsertCertificate(cert *Certificate) error {
	return d.db.Where("id = ?", cert.ID).
		Assign(cert).
		FirstOrCreate(cert).Error
}

// UpdateCertificateStatus updates the certificate probe status.
func (d *DB) UpdateCertificateStatus(id, status string, expiresAt time.Time) error {
	updates := map[string]interface{}{
		"status": status,
	}
	if !expiresAt.IsZero() {
		updates["expires_at"] = expiresAt
	}
	return d.db.Model(&Certificate{}).Where("id = ?", id).Updates(updates).Error
}

// GetCertificate returns a single certificate.
func (d *DB) GetCertificate(id string) (*Certificate, error) {
	var cert Certificate
	err := d.db.Preload("Domain").Preload("Agent").First(&cert, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &cert, err
}

// ListCertificates returns the certificate list.
func (d *DB) ListCertificates() ([]*Certificate, error) {
	var certs []*Certificate
	err := d.db.Preload("Domain").Order("expires_at").Find(&certs).Error
	return certs, err
}

// ListExpiringCertificates returns certificates that are about to expire.
func (d *DB) ListExpiringCertificates(within time.Duration) ([]*Certificate, error) {
	var certs []*Certificate
	cutoff := time.Now().Add(within)
	err := d.db.Where("status = ? AND expires_at <= ?", "valid", cutoff).
		Preload("Domain").
		Order("expires_at").
		Find(&certs).Error
	return certs, err
}

// DeleteCertificate deletes a certificate.
func (d *DB) DeleteCertificate(id string) error {
	return d.db.Delete(&Certificate{}, "id = ?", id).Error
}

// ============ Service operations ============

// UpsertService inserts or updates a service.
func (d *DB) UpsertService(service *Service) error {
	return d.db.Where("id = ?", service.ID).
		Assign(service).
		FirstOrCreate(service).Error
}

// UpdateServiceStatus updates the service probe status.
func (d *DB) UpdateServiceStatus(id, status string, responseTimeMs int, lastCheck time.Time) error {
	return d.db.Model(&Service{}).Where("id = ?", id).Updates(map[string]interface{}{
		"status":           status,
		"response_time_ms": responseTimeMs,
		"last_check":       lastCheck,
	}).Error
}

// GetService returns a single service.
func (d *DB) GetService(id string) (*Service, error) {
	var service Service
	err := d.db.Preload("Agent").First(&service, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &service, err
}

// ListServices returns the service list.
func (d *DB) ListServices() ([]*Service, error) {
	var services []*Service
	err := d.db.Preload("Agent").Order("name").Find(&services).Error
	return services, err
}

// DeleteService deletes a service.
func (d *DB) DeleteService(id string) error {
	return d.db.Delete(&Service{}, "id = ?", id).Error
}

// UpsertServiceTarget synchronizes a service entry's addressing fields (name/ownership/type/URL/labels).
// Probe status fields (status/responseTimeMs/lastCheck) are maintained exclusively by probe and
// are never touched here. labels cannot be cleared through this path (struct Updates skips zero
// values); removal goes through DeleteService. Updates before create: UpsertService's FirstOrCreate
// backfills the input with stored values, so reversing the order makes Updates write stale backfilled values to no effect.
func (d *DB) UpsertServiceTarget(service *Service) error {
	if err := d.db.Model(&Service{}).Where("id = ?", service.ID).Updates(service).Error; err != nil {
		return err
	}
	cp := *service
	return d.UpsertService(&cp)
}

// ============ Gateway operations ============

// UpsertGateway inserts or updates a gateway.
func (d *DB) UpsertGateway(gateway *Gateway) error {
	return d.db.Where("id = ?", gateway.ID).
		Assign(gateway).
		FirstOrCreate(gateway).Error
}

// GetGateway returns a single gateway.
func (d *DB) GetGateway(id string) (*Gateway, error) {
	var gateway Gateway
	err := d.db.Preload("Agent").First(&gateway, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &gateway, err
}

// ListGateways returns the gateway list.
func (d *DB) ListGateways() ([]*Gateway, error) {
	var gateways []*Gateway
	err := d.db.Preload("Agent").Order("name").Find(&gateways).Error
	return gateways, err
}

// DeleteGateway deletes a gateway.
func (d *DB) DeleteGateway(id string) error {
	return d.db.Delete(&Gateway{}, "id = ?", id).Error
}

// ============ Storage operations ============

// UpsertStorage inserts or updates a storage.
func (d *DB) UpsertStorage(storage *Storage) error {
	return d.db.Where("id = ?", storage.ID).
		Assign(storage).
		FirstOrCreate(storage).Error
}

// GetStorage returns a single storage.
func (d *DB) GetStorage(id string) (*Storage, error) {
	var storage Storage
	err := d.db.Preload("Agent").First(&storage, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &storage, err
}

// ListStorages returns the storage list.
func (d *DB) ListStorages() ([]*Storage, error) {
	var storages []*Storage
	err := d.db.Preload("Agent").Order("name").Find(&storages).Error
	return storages, err
}

// DeleteStorage deletes a storage.
func (d *DB) DeleteStorage(id string) error {
	return d.db.Delete(&Storage{}, "id = ?", id).Error
}

// ============ Statistics operations ============

// Stats holds aggregate statistics.
type Stats struct {
	// Agents
	AgentsOnline int64 `json:"agentsOnline"`
	AgentsTotal  int64 `json:"agentsTotal"`

	// Compute Instances
	ComputeInstancesRunning int64 `json:"computeInstancesRunning"`
	ComputeInstancesTotal   int64 `json:"computeInstancesTotal"`

	// Domains
	DomainsActive int64 `json:"domainsActive"`

	// Certificates
	CertificatesValid    int64 `json:"certificatesValid"`
	CertificatesExpiring int64 `json:"certificatesExpiring"`

	// Services
	ServicesUp   int64 `json:"servicesUp"`
	ServicesDown int64 `json:"servicesDown"`
}

// GetStats collects statistics (each Count's error is ignored; it always returns the partially filled result and has no failing path).
func (d *DB) GetStats() *Stats {
	stats := &Stats{}

	// Agent statistics
	d.db.Model(&Agent{}).Where("status = ?", "online").Count(&stats.AgentsOnline)
	d.db.Model(&Agent{}).Count(&stats.AgentsTotal)

	// Compute instance statistics
	d.db.Model(&ComputeInstance{}).Where("status = ?", "running").Count(&stats.ComputeInstancesRunning)
	d.db.Model(&ComputeInstance{}).Count(&stats.ComputeInstancesTotal)

	// Domain statistics
	d.db.Model(&Domain{}).Where("status = ?", "active").Count(&stats.DomainsActive)

	// Certificate statistics
	d.db.Model(&Certificate{}).Where("status = ? AND expires_at > ?", "valid", time.Now().Add(30*24*time.Hour)).Count(&stats.CertificatesValid)
	d.db.Model(&Certificate{}).Where("expires_at <= ? AND expires_at > ?", time.Now().Add(30*24*time.Hour), time.Now()).Count(&stats.CertificatesExpiring)

	// Service statistics
	d.db.Model(&Service{}).Where("status = ?", "up").Count(&stats.ServicesUp)
	d.db.Model(&Service{}).Where("status = ?", "down").Count(&stats.ServicesDown)

	return stats
}

// ============ System metric operations ============

// SaveSystemMetric saves a system metric.
func (d *DB) SaveSystemMetric(metric *SystemMetric) error {
	return d.db.Create(metric).Error
}

// UpdateSystemInfoSnapshot updates the system info snapshot.
func (d *DB) UpdateSystemInfoSnapshot(snapshot *SystemInfoSnapshot) error {
	return d.db.Where("agent_id = ?", snapshot.AgentID).
		Assign(snapshot).
		FirstOrCreate(snapshot).Error
}

// GetSystemInfoSnapshot returns the system info snapshot.
func (d *DB) GetSystemInfoSnapshot(agentID string) (*SystemInfoSnapshot, error) {
	var snapshot SystemInfoSnapshot
	err := d.db.Where("agent_id = ?", agentID).First(&snapshot).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &snapshot, err
}

// ListSystemInfoSnapshots returns all system info snapshots.
func (d *DB) ListSystemInfoSnapshots() ([]*SystemInfoSnapshot, error) {
	var snapshots []*SystemInfoSnapshot
	err := d.db.Find(&snapshots).Error
	return snapshots, err
}

// GetSystemMetrics returns the system metric history.
func (d *DB) GetSystemMetrics(agentID string, limit int, offset int) ([]*SystemMetric, error) {
	var metrics []*SystemMetric
	query := d.db.Where("agent_id = ?", agentID).Order("timestamp DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if offset > 0 {
		query = query.Offset(offset)
	}
	err := query.Find(&metrics).Error
	return metrics, err
}

// GetSystemMetricsByTimeRange returns system metrics in the given time range.
func (d *DB) GetSystemMetricsByTimeRange(agentID string, start, end time.Time) ([]*SystemMetric, error) {
	var metrics []*SystemMetric
	err := d.db.Where("agent_id = ? AND timestamp BETWEEN ? AND ?", agentID, start, end).
		Order("timestamp ASC").
		Find(&metrics).Error
	return metrics, err
}

// CleanupOldMetrics cleans up old system metric records.
func (d *DB) CleanupOldMetrics(retention time.Duration) (int64, error) {
	cutoff := time.Now().Add(-retention)
	result := d.db.Where("timestamp < ?", cutoff).Delete(&SystemMetric{})
	return result.RowsAffected, result.Error
}

// ============ Transaction support ============

// Transaction runs a transaction.
func (d *DB) Transaction(fn func(*DB) error) error {
	return d.db.Transaction(func(tx *gorm.DB) error {
		return fn(&DB{db: tx})
	})
}
