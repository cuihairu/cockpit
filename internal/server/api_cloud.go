package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/cloud"
	"github.com/cuihairu/cockpit/internal/cloud/aliyun"
	"github.com/cuihairu/cockpit/internal/cloud/tencent"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/cuihairu/cockpit/internal/vault"
)

// Multi-cloud account access API (cloud-provider.md part 2). The ledger only stores and returns ${VAR} references;
// secrets go through the existing vault provider via cloud/{vendor}/{alias}; credential plaintext never enters
// the database, API responses, or audit.
type cloudAccountRequest struct {
	Vendor     string   `json:"vendor"`
	Alias      string   `json:"alias"`
	Secret     string   `json:"secret"`
	Username   string   `json:"username,omitempty"`
	Region     string   `json:"region,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
	Enabled    *bool    `json:"enabled,omitempty"`
	ConfirmKey string   `json:"confirm_key,omitempty"`
}

type cloudAccountView struct {
	ID            string   `json:"id"`
	Vendor        string   `json:"vendor"`
	Alias         string   `json:"alias"`
	CredentialRef string   `json:"credentialRef"`
	Region        string   `json:"region,omitempty"`
	Scopes        []string `json:"scopes"`
	Enabled       bool     `json:"enabled"`
	CreatedAt     string   `json:"createdAt"`
	UpdatedAt     string   `json:"updatedAt"`
}

// cloudInstanceView is the external view of the instances endpoint, same scope as the accounts endpoint:
// timestamps are uniformly serialized as "2006-01-02T15:04:05Z07:00" (no sub-second), avoiding inconsistency
// with storage.CloudInstance's time.Time (with sub-second) format.
type cloudInstanceView struct {
	ID               string `json:"id"`
	AccountID        string `json:"accountId"`
	NativeID         string `json:"nativeId"`
	Name             string `json:"name"`
	Region           string `json:"region"`
	Zone             string `json:"zone,omitempty"`
	Spec             string `json:"spec,omitempty"`
	Status           string `json:"status"`
	BillingMode      string `json:"billingMode"`
	BillingContinues bool   `json:"billingContinues"`
	RawVendorStatus  string `json:"rawVendorStatus,omitempty"`
	CreatedAt        string `json:"createdAt"`
	UpdatedAt        string `json:"updatedAt"`
}

var cloudAccountKeyRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)

func cloudVaultPath(vendor, alias string) string {
	return "cloud/" + vendor + "/" + alias
}

func (req *cloudAccountRequest) validate() (string, bool) {
	if !cloudAccountKeyRe.MatchString(req.Vendor) || !cloudAccountKeyRe.MatchString(req.Alias) {
		return "vendor and alias must be lowercase identifiers", false
	}
	if strings.TrimSpace(req.Region) == "" {
		return "region required", false
	}
	if req.Secret == "" {
		return "secret required", false
	}
	if req.Enabled == nil {
		enabled := true
		req.Enabled = &enabled
	}
	return "", true
}

func cloudAccountToView(account *storage.CloudAccount) cloudAccountView {
	if account.Scopes == nil {
		account.Scopes = []string{}
	}
	return cloudAccountView{
		ID:            account.ID,
		Vendor:        account.Vendor,
		Alias:         account.Alias,
		CredentialRef: account.CredentialRef,
		Region:        account.Region,
		Scopes:        account.Scopes,
		Enabled:       account.Enabled,
		CreatedAt:     account.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		UpdatedAt:     account.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
}

func cloudInstanceToView(inst *storage.CloudInstance) cloudInstanceView {
	return cloudInstanceView{
		ID:               inst.ID,
		AccountID:        inst.AccountID,
		NativeID:         inst.NativeID,
		Name:             inst.Name,
		Region:           inst.Region,
		Zone:             inst.Zone,
		Spec:             inst.Spec,
		Status:           inst.Status,
		BillingMode:      inst.BillingMode,
		BillingContinues: inst.BillingContinues,
		RawVendorStatus:  inst.RawVendorStatus,
		CreatedAt:        inst.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		UpdatedAt:        inst.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
}

// cloudVaultCredentials reads the cloud/{vendor}/{alias} credential pair: Username=AccessKey/ID,
// Value=SecretKey. A nil return from the adapter's New is uniformly treated as not configured.
func (s *Server) cloudVaultCredentials(account *storage.CloudAccount) (string, string, error) {
	if s.vaultProvider == nil {
		return "", "", vault.ErrNotFound
	}
	entry, err := s.vaultProvider.Read(cloudVaultPath(account.Vendor, account.Alias))
	if err != nil {
		return "", "", err
	}
	if entry.Username == "" || entry.Value == "" {
		return "", "", fmt.Errorf("vault cloud credential %s incomplete", cloudVaultPath(account.Vendor, account.Alias))
	}
	return entry.Username, entry.Value, nil
}

// cloudProvider builds the account adapter; currently the two P0 vendors are fail-closed (unknown vendor -> 501).
func (s *Server) cloudProvider(account *storage.CloudAccount) (cloud.Provider, error) {
	if s.cloudProviderFn != nil {
		return s.cloudProviderFn(account)
	}
	if !account.Enabled {
		return nil, cloud.ErrNotSupported
	}
	switch account.Vendor {
	case "aliyun", "tencent":
	default:
		return nil, cloud.ErrNotSupported
	}
	id, secret, err := s.cloudVaultCredentials(account)
	if err != nil {
		return nil, err
	}
	if account.Vendor == "aliyun" {
		provider := aliyun.New(id, secret, account.Region)
		if provider == nil {
			return nil, fmt.Errorf("cloud provider %s not configured", account.Vendor)
		}
		return provider, nil
	}
	provider := tencent.New(id, secret, account.Region)
	if provider == nil {
		return nil, fmt.Errorf("cloud provider %s not configured", account.Vendor)
	}
	return provider, nil
}

// cloudProviderForAccount loads the account by ID and builds the adapter.
func (s *Server) cloudProviderForAccount(id string) (*storage.CloudAccount, cloud.Provider, error) {
	account, err := s.db.GetCloudAccount(id)
	if err != nil {
		return nil, nil, err
	}
	provider, err := s.cloudProviderWithRegion(&account, account.Region)
	if err != nil {
		return nil, nil, err
	}
	return &account, provider, nil
}

// cloudProviderWithRegion builds the account adapter (region override: the lifecycle
// and polling of a cross-region instance must use the instance's own region, not the account's default region; review finding :270).
func (s *Server) cloudProviderWithRegion(account *storage.CloudAccount, region string) (cloud.Provider, error) {
	if s.cloudProviderFn != nil {
		// The test injection point likewise receives the overridden region (a copy of the account).
		withRegion := *account
		withRegion.Region = region
		return s.cloudProviderFn(&withRegion)
	}
	if !account.Enabled {
		return nil, cloud.ErrNotSupported
	}
	switch account.Vendor {
	case "aliyun", "tencent":
	default:
		return nil, cloud.ErrNotSupported
	}
	id, secret, err := s.cloudVaultCredentials(account)
	if err != nil {
		return nil, err
	}
	if account.Vendor == "aliyun" {
		provider := aliyun.New(id, secret, region)
		if provider == nil {
			return nil, fmt.Errorf("cloud provider %s not configured", account.Vendor)
		}
		return provider, nil
	}
	provider := tencent.New(id, secret, region)
	if provider == nil {
		return nil, fmt.Errorf("cloud provider %s not configured", account.Vendor)
	}
	return provider, nil
}

// syncCloudInstances calls the vendor's ListInstances and fully syncs into the cloud_instances ledger.
// Overwrite semantics: local rows absent from the vendor's current list are kept (deletion breaks left for manual review), not auto-deleted.
func (s *Server) syncCloudInstances(ctx context.Context, account *storage.CloudAccount, provider cloud.Provider) error {
	compute, ok := provider.(cloud.ComputeProvider)
	if !ok {
		return cloud.ErrNotSupported
	}
	instances, err := compute.ListInstances(ctx)
	if err != nil {
		return err
	}
	for i := range instances {
		it := instances[i]
		if err := s.db.UpsertCloudInstance(&storage.CloudInstanceInput{
			AccountID:        account.ID,
			NativeID:         it.NativeID,
			Name:             it.Name,
			Region:           it.Region,
			Zone:             it.Zone,
			Spec:             it.Spec,
			Status:           string(it.Status),
			BillingMode:      string(it.BillingMode),
			BillingContinues: it.BillingContinues,
			RawVendorStatus:  it.RawVendorStatus,
		}); err != nil {
			return err
		}
	}
	return nil
}

// cloudSyncEntry records an account's last successful discovery-sync time, used to reduce read-path frequency via TTL.
type cloudSyncEntry struct {
	syncedAt time.Time
}

// cloudSyncTTLCache prevents GET instances from synchronously calling the vendor on every read (review finding :261).
// Within the TTL the ledger is read directly; the first failed sync is not cached, guaranteeing the next read retries after a failure.
type cloudSyncTTLCache struct {
	mu      sync.Mutex
	entries map[string]cloudSyncEntry
	ttl     time.Duration
	now     func() time.Time
}

func newCloudSyncTTLCache(ttl time.Duration) *cloudSyncTTLCache {
	return &cloudSyncTTLCache{entries: map[string]cloudSyncEntry{}, ttl: ttl, now: time.Now}
}

func (c *cloudSyncTTLCache) fresh(accountID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[accountID]
	if !ok {
		return false
	}
	return c.now().Sub(e.syncedAt) < c.ttl
}

func (c *cloudSyncTTLCache) mark(accountID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[accountID] = cloudSyncEntry{syncedAt: c.now()}
}

// cloudInstanceRequest is the lifecycle/create/operation-polling request.
type cloudInstanceRequest struct {
	InstanceID      string `json:"instance_id,omitempty"`
	OperationID     string `json:"operation_id,omitempty"`
	Name            string `json:"name"`
	Region          string `json:"region,omitempty"`
	Zone            string `json:"zone,omitempty"`
	Spec            string `json:"spec"`
	ImageID         string `json:"image_id"`
	SecurityGroupID string `json:"security_group_id,omitempty"`
	BillingMode     string `json:"billing_mode,omitempty"`
	Action          string `json:"action,omitempty"`
	ConfirmKey      string `json:"confirm_key,omitempty"`
}

// handleCloudInstancesRoot handles /api/cloud/instances/{id}/actions|operations.
func (s *Server) handleCloudInstancesRoot(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/cloud/instances/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		s.handleError(w, r, http.StatusBadRequest, "cloud instance route required")
		return
	}
	switch parts[1] {
	case "actions":
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		s.handleCloudInstanceAction(w, r, parts[0])
	case "operations":
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		s.handleCloudOperation(w, r, parts[0])
	default:
		s.handleError(w, r, http.StatusNotFound, "Not found")
	}
}

func (s *Server) handleCloudInstanceAction(w http.ResponseWriter, r *http.Request, accountID string) {
	var req cloudInstanceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	account, err := s.db.GetCloudAccount(accountID)
	if err != nil {
		s.handleCloudProviderError(w, r, err)
		return
	}
	// Cross-region create/operate (review finding :270): the lifecycle uses the instance's region, not the account default.
	region := account.Region
	if req.InstanceID != "" {
		if inst, ierr := s.db.GetCloudInstance(req.InstanceID); ierr == nil && inst.Region != "" {
			region = inst.Region
		}
	}
	if req.Region != "" {
		region = req.Region
	}
	provider, err := s.cloudProviderWithRegion(&account, region)
	if err != nil {
		s.handleCloudProviderError(w, r, err)
		return
	}
	compute, ok := provider.(cloud.ComputeProvider)
	if !ok {
		s.handleCloudProviderError(w, r, cloud.ErrNotSupported)
		return
	}
	switch req.Action {
	case "start", "stop", "delete":
		s.runCloudLifecycleAction(w, r, &account, compute, req)
	case "create":
		s.runCloudCreateAction(w, r, &account, compute, req)
	default:
		s.handleError(w, r, http.StatusBadRequest, "action must be create/start/stop/delete")
	}
}

func (s *Server) runCloudLifecycleAction(w http.ResponseWriter, r *http.Request, account *storage.CloudAccount, compute cloud.ComputeProvider, req cloudInstanceRequest) {
	if req.InstanceID == "" || req.ConfirmKey != req.InstanceID {
		s.handleError(w, r, http.StatusBadRequest, "instance_id required and confirm_key must exactly match instance_id")
		return
	}
	inst, err := s.db.GetCloudInstance(req.InstanceID)
	if err != nil {
		s.handleCloudProviderError(w, r, err)
		return
	}
	// Privilege-escalation guard: the instance must belong to the requesting account (hard check on the ledger row's account_id).
	if inst.AccountID != account.ID {
		s.handleError(w, r, http.StatusNotFound, "Cloud instance not found")
		return
	}
	var op cloud.Operation
	switch req.Action {
	case "start":
		op, err = compute.StartInstance(r.Context(), inst.NativeID)
	case "stop":
		op, err = compute.StopInstance(r.Context(), inst.NativeID)
	default:
		op, err = compute.DeleteInstance(r.Context(), inst.NativeID)
	}
	if err != nil {
		s.auditCloudInstance(r, "cloud_instance_action", account.Vendor+"/"+req.InstanceID, false, map[string]string{"reason": "vendor rejected"})
		s.handleError(w, r, http.StatusBadGateway, "Failed to call cloud provider")
		return
	}
	s.storeCloudOperation(account.ID, &op)
	s.auditCloudInstance(r, "cloud_instance_action", account.Vendor+"/"+req.InstanceID, true, map[string]string{"action": req.Action})
	s.writeJSON(w, http.StatusAccepted, op)
}

func (s *Server) runCloudCreateAction(w http.ResponseWriter, r *http.Request, account *storage.CloudAccount, compute cloud.ComputeProvider, req cloudInstanceRequest) {
	if req.SecurityGroupID == "" {
		s.handleError(w, r, http.StatusBadRequest, "security_group_id required")
		return
	}
	billing := cloud.BillingOnDemand
	switch req.BillingMode {
	case "":
	case string(cloud.BillingOnDemand):
	case string(cloud.BillingPrepaid):
		billing = cloud.BillingPrepaid
	case string(cloud.BillingSpot):
		billing = cloud.BillingSpot
	default:
		s.handleError(w, r, http.StatusBadRequest, "billing_mode must be on-demand/prepaid/spot")
		return
	}
	op, err := compute.CreateInstance(r.Context(), cloud.InstanceSpec{
		Name: req.Name, Region: req.Region, Zone: req.Zone,
		Spec: req.Spec, ImageID: req.ImageID,
		SecurityGroupID: req.SecurityGroupID, BillingMode: billing,
	})
	if err != nil {
		s.auditCloudInstance(r, "cloud_instance_create", account.Vendor+"/"+req.Name, false, map[string]string{"reason": "vendor rejected"})
		s.handleError(w, r, http.StatusBadGateway, "Failed to call cloud provider")
		return
	}
	s.storeCloudOperation(account.ID, &op)
	if err := s.db.UpsertCloudInstance(&storage.CloudInstanceInput{
		AccountID: account.ID, NativeID: op.NativeID, Name: req.Name,
		Region: req.Region, Zone: req.Zone, Spec: req.Spec,
		Status: string(cloud.InstanceCreating), BillingMode: string(billing),
	}); err != nil {
		log.Printf("cloud create ledger account=%s native=%s upsert failed: %v", account.ID, op.NativeID, err)
	}
	s.auditCloudInstance(r, "cloud_instance_create", account.Vendor+"/"+req.Name, true, nil)
	s.writeJSON(w, http.StatusAccepted, op)
}

func (s *Server) handleCloudOperation(w http.ResponseWriter, r *http.Request, accountID string) {
	var req cloudInstanceRequest
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	if req.OperationID == "" {
		ops := s.listCloudOperations(accountID)
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": ops})
		return
	}
	op, err := s.getCloudOperation(accountID, req.OperationID)
	if errors.Is(err, storage.ErrNotFound) {
		s.handleError(w, r, http.StatusNotFound, "Operation not found")
		return
	}
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load cloud operation")
		return
	}
	if op.IsTerminal() {
		if err := s.applyTerminalCloudOperation(accountID, &op); err != nil {
			log.Printf("cloud operation terminal ledger account=%s op=%s apply failed: %v", accountID, op.ID, err)
		}
		s.writeJSON(w, http.StatusOK, op)
		return
	}
	account, err := s.db.GetCloudAccount(accountID)
	if err != nil {
		s.handleCloudProviderError(w, r, err)
		return
	}
	region := account.Region
	if op.NativeID != "" {
		if insts, ierr := s.db.ListCloudInstances(accountID); ierr == nil {
			for i := range insts {
				if insts[i].NativeID == op.NativeID && insts[i].Region != "" {
					region = insts[i].Region
					break
				}
			}
		}
	}
	provider, err := s.cloudProviderWithRegion(&account, region)
	if err != nil {
		s.handleCloudProviderError(w, r, err)
		return
	}
	compute, ok := provider.(cloud.ComputeProvider)
	if !ok {
		s.handleCloudProviderError(w, r, cloud.ErrNotSupported)
		return
	}
	advanced, err := compute.GetOperation(r.Context(), op)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "Failed to poll cloud provider")
		return
	}
	s.storeCloudOperation(accountID, &advanced)
	if advanced.IsTerminal() {
		if err := s.applyTerminalCloudOperation(accountID, &advanced); err != nil {
			log.Printf("cloud operation terminal ledger account=%s op=%s apply failed: %v", accountID, advanced.ID, err)
		}
	}
	s.writeJSON(w, http.StatusOK, advanced)
}

func (s *Server) storeCloudOperation(accountID string, op *cloud.Operation) {
	_ = s.db.UpsertCloudOperation(&storage.CloudOperationInput{
		AccountID: accountID, Kind: string(op.Kind), NativeID: op.NativeID,
		VendorRequestID: op.VendorRequestID, Status: string(op.Status),
		Error: op.Error, UpdatedAt: op.UpdatedAt,
	})
}

func (s *Server) getCloudOperation(accountID, operationID string) (cloud.Operation, error) {
	rec, err := s.db.GetCloudOperation(accountID, operationID)
	if err != nil {
		return cloud.Operation{}, err
	}
	return cloud.Operation{
		ID: rec.ID, Kind: cloud.OperationKind(rec.Kind), NativeID: rec.NativeID,
		VendorRequestID: rec.VendorRequestID, Status: cloud.OperationStatus(rec.Status),
		Error: rec.Error, UpdatedAt: rec.UpdatedAt,
	}, nil
}

func (s *Server) listCloudOperations(accountID string) []cloud.Operation {
	recs, err := s.db.ListCloudOperations(accountID)
	if err != nil {
		return nil
	}
	out := make([]cloud.Operation, 0, len(recs))
	for i := range recs {
		out = append(out, cloud.Operation{
			ID: recs[i].ID, Kind: cloud.OperationKind(recs[i].Kind), NativeID: recs[i].NativeID,
			VendorRequestID: recs[i].VendorRequestID, Status: cloud.OperationStatus(recs[i].Status),
			Error: recs[i].Error, UpdatedAt: recs[i].UpdatedAt,
		})
	}
	return out
}

// applyTerminalCloudOperation reflects the result into the instance ledger when an operation becomes terminal
// (review finding :271: after a successful release the page still showed the old state and allowed further operations).
func (s *Server) applyTerminalCloudOperation(accountID string, op *cloud.Operation) error {
	if op.Status != cloud.OperationSucceeded {
		return nil
	}
	switch op.Kind {
	case cloud.OperationDelete:
		insts, err := s.db.ListCloudInstances(accountID)
		if err != nil {
			return err
		}
		for i := range insts {
			if insts[i].NativeID == op.NativeID {
				return s.db.DeleteCloudInstance(insts[i].ID)
			}
		}
	case cloud.OperationStart, cloud.OperationStop:
		insts, err := s.db.ListCloudInstances(accountID)
		if err != nil {
			return err
		}
		for i := range insts {
			if insts[i].NativeID == op.NativeID {
				status := "running"
				if op.Kind == cloud.OperationStop {
					status = "stopped"
				}
				return s.db.UpsertCloudInstance(&storage.CloudInstanceInput{
					AccountID: insts[i].AccountID, NativeID: insts[i].NativeID,
					Name: insts[i].Name, Region: insts[i].Region, Zone: insts[i].Zone,
					Spec: insts[i].Spec, Status: status, BillingMode: insts[i].BillingMode,
					BillingContinues: insts[i].BillingContinues, RawVendorStatus: insts[i].RawVendorStatus,
				})
			}
		}
	case cloud.OperationCreate:
		// On create success the native ID is already in the ledger (runCloudCreateAction already created the creating row);
		// here it advances to running (the adapter's GetOperation already carries the instance state back with the NativeID).
		return nil
	}
	return nil
}

func (s *Server) handleCloudProviderError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		s.handleError(w, r, http.StatusNotFound, "Cloud resource not found")
	case errors.Is(err, vault.ErrLocked):
		s.handleError(w, r, http.StatusServiceUnavailable, "Vault is locked")
	case errors.Is(err, vault.ErrNotFound):
		s.handleError(w, r, http.StatusServiceUnavailable, "Cloud credential not configured")
	case errors.Is(err, cloud.ErrNotSupported):
		s.handleError(w, r, http.StatusNotImplemented, "Cloud provider capability not supported")
	default:
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load cloud provider")
	}
}

func (s *Server) auditCloudInstance(r *http.Request, action, key string, success bool, details map[string]string) {
	if s.audit == nil {
		return
	}
	status := audit.StatusSuccess
	if !success {
		status = audit.StatusFailure
	}
	userID, username := "", ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		userID, username = userInfo.UserID, userInfo.Username
	}
	_ = s.audit.Log(&audit.LogEntry{
		UserID: userID, Username: username, Action: action, Status: status,
		Resource: audit.ResourceCloudInstance, ResourceID: key, Details: details,
		IP: s.getClientIP(r), UserAgent: r.UserAgent(),
	})
}

func (s *Server) registerCloudAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/cloud/accounts", s.authService().Middleware(s.handleCloudAccounts))
	mux.HandleFunc("/api/cloud/accounts/", s.authService().Middleware(s.handleCloudAccount))
	mux.HandleFunc("/api/cloud/instances/", s.authService().Middleware(s.handleCloudInstancesRoot))
}

// handleCloudInstances GET /api/cloud/accounts/{id}/instances
// Discovery wiring: when the account exists and credentials/region are complete, call the vendor's ListInstances to fully sync
// the cloud_instances ledger, then read it back for display; when credentials are not configured or the vendor API fails, degrade to a
// read-only ledger (no 5xx, preserving the progressive onboarding of "account first, credentials later"). Never reads secret plaintext.
func (s *Server) handleCloudInstances(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/cloud/accounts/")
	// Uniform normalization: strip the "/instances" suffix and leading/trailing "/", so the trailing-slash path
	// /api/cloud/accounts/{id}/instances/ is equivalent to the one without.
	id := strings.Trim(strings.TrimSuffix(strings.TrimSuffix(rest, "/"), "/instances"), "/")
	if id == "" || strings.Contains(id, "/") {
		s.handleError(w, r, http.StatusBadRequest, "cloud account id required")
		return
	}

	account, err := s.db.GetCloudAccount(id)
	if errors.Is(err, storage.ErrNotFound) {
		s.handleError(w, r, http.StatusNotFound, "Cloud account not found")
		return
	}
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load cloud account")
		return
	}

	if s.cloudSyncTTL == nil {
		s.cloudSyncTTL = newCloudSyncTTLCache(30 * time.Second)
	}
	if !s.cloudSyncTTL.fresh(account.ID) {
		if provider, perr := s.cloudProvider(&account); perr == nil {
			if serr := s.syncCloudInstances(r.Context(), &account, provider); serr != nil {
				log.Printf("cloud discovery sync account=%s failed: %v", account.ID, serr)
			} else {
				s.cloudSyncTTL.mark(account.ID)
			}
		} else {
			log.Printf("cloud discovery provider account=%s failed: %v", account.ID, perr)
		}
	}

	instances, err := s.db.ListCloudInstances(id)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list cloud instances")
		return
	}
	views := make([]cloudInstanceView, 0, len(instances))
	for i := range instances {
		views = append(views, cloudInstanceToView(&instances[i]))
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": views})
}

// handleCloudAccounts: GET the ledger / PUT saves the account and secret reference.
func (s *Server) handleCloudAccounts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		accounts, err := s.db.ListCloudAccounts()
		if err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to list cloud accounts")
			return
		}
		views := make([]cloudAccountView, 0, len(accounts))
		for i := range accounts {
			views = append(views, cloudAccountToView(&accounts[i]))
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": views})

	case http.MethodPut:
		var req cloudAccountRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		if message, ok := req.validate(); !ok {
			s.handleError(w, r, http.StatusBadRequest, message)
			return
		}
		if req.ConfirmKey != req.Vendor+"/"+req.Alias {
			s.handleError(w, r, http.StatusBadRequest, "confirm_key must exactly match vendor/alias")
			return
		}
		if err := s.writeCloudSecret(r, &req); err != nil {
			s.handleCloudSecretError(w, r, req.Vendor+"/"+req.Alias, err, "write")
			return
		}
		ref := "${CLOUD_" + strings.ToUpper(req.Vendor) + "_" + strings.ToUpper(req.Alias) + "}"
		input := &storage.CloudAccountInput{
			Vendor: req.Vendor, Alias: req.Alias, CredentialRef: ref,
			Region: req.Region, Scopes: req.Scopes, Enabled: *req.Enabled,
		}
		if err := s.db.UpsertCloudAccount(input); err != nil {
			s.auditCloudAccount(r, "cloud_account_update", req.Vendor+"/"+req.Alias, false, map[string]string{"reason": "persist failed"})
			s.handleError(w, r, http.StatusInternalServerError, "Failed to save cloud account")
			return
		}
		accounts, err := s.db.ListCloudAccounts()
		if err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "Failed to load cloud account")
			return
		}
		for i := range accounts {
			if accounts[i].Vendor == req.Vendor && accounts[i].Alias == req.Alias {
				s.auditCloudAccount(r, "cloud_account_update", req.Vendor+"/"+req.Alias, true, map[string]string{"credential_ref": ref})
				s.writeJSON(w, http.StatusOK, cloudAccountToView(&accounts[i]))
				return
			}
		}
		s.handleError(w, r, http.StatusInternalServerError, "Saved cloud account not found")

	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleCloudAccount handles DELETE /api/cloud/accounts/{id}; confirm_id must match verbatim.
func (s *Server) handleCloudAccount(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(strings.Trim(r.URL.Path, "/"), "/instances") {
		s.handleCloudInstances(w, r)
		return
	}
	if r.Method != http.MethodDelete {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/cloud/accounts/"), "/")
	if id == "" || strings.Contains(id, "/") {
		s.handleError(w, r, http.StatusBadRequest, "cloud account id required")
		return
	}
	var req struct {
		ConfirmID string `json:"confirm_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ConfirmID != id {
		s.handleError(w, r, http.StatusBadRequest, "confirm_id must exactly match account id")
		return
	}

	accounts, err := s.db.ListCloudAccounts()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to load cloud account")
		return
	}
	var found *storage.CloudAccount
	for i := range accounts {
		if accounts[i].ID == id {
			found = &accounts[i]
			break
		}
	}
	if found == nil {
		s.handleError(w, r, http.StatusNotFound, "Cloud account not found")
		return
	}
	if err := s.db.DeleteCloudAccount(id); err != nil {
		s.auditCloudAccount(r, "cloud_account_delete", found.Vendor+"/"+found.Alias, false, map[string]string{"reason": "persist failed"})
		s.handleError(w, r, http.StatusInternalServerError, "Failed to delete cloud account")
		return
	}
	if s.vaultProvider != nil {
		if err := s.vaultProvider.Delete(cloudVaultPath(found.Vendor, found.Alias)); err != nil &&
			!errors.Is(err, vault.ErrNotFound) && !errors.Is(err, vault.ErrUnsupported) {
			s.auditCloudAccount(r, "cloud_account_delete", found.Vendor+"/"+found.Alias, false, map[string]string{"reason": "secret delete failed"})
			s.handleError(w, r, http.StatusInternalServerError, "Failed to delete cloud secret")
			return
		}
	}
	s.auditCloudAccount(r, "cloud_account_delete", found.Vendor+"/"+found.Alias, true, nil)
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) writeCloudSecret(r *http.Request, req *cloudAccountRequest) error {
	if s.vaultProvider == nil {
		return vault.ErrNotFound
	}
	entry := &vault.Entry{
		Path:     cloudVaultPath(req.Vendor, req.Alias),
		Kind:     "api_token",
		Username: req.Username,
		Value:    req.Secret,
		Meta:     map[string]string{"vendor": req.Vendor, "alias": req.Alias},
	}
	return s.vaultProvider.Write(entry.Path, entry)
}

func (s *Server) handleCloudSecretError(w http.ResponseWriter, r *http.Request, key string, err error, action string) {
	details := map[string]string{"reason": action + " failed"}
	status := http.StatusInternalServerError
	if errors.Is(err, vault.ErrUnsupported) {
		status = http.StatusNotImplemented
		details["reason"] = "unsupported by vault provider"
	}
	s.auditCloudAccount(r, "cloud_account_update", key, false, details)
	s.handleError(w, r, status, "Failed to store cloud secret")
}

func (s *Server) auditCloudAccount(r *http.Request, action, key string, success bool, details map[string]string) {
	if s.audit == nil {
		return
	}
	status := audit.StatusSuccess
	if !success {
		status = audit.StatusFailure
	}
	userID, username := "", ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		userID, username = userInfo.UserID, userInfo.Username
	}
	_ = s.audit.Log(&audit.LogEntry{
		UserID: userID, Username: username, Action: action, Status: status,
		Resource: audit.ResourceCloudAccount, ResourceID: key, Details: details,
		IP: s.getClientIP(r), UserAgent: r.UserAgent(),
	})
}
