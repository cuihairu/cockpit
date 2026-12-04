package rpc

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
)

// ============ NAS M2: DSM (Synology) Provider ============
//
// Reach the DSM webapi over agent internal-network HTTP (see nas-design.md D2/D3b): login to get
// sid -> load_info (pools+volumes) -> list_share (shares) -> logout (best-effort).
// Read-only, never writes; credentials come from the agent env var COCKPIT_NAS_TARGETS and never
// enter snapshots/logs/error messages; one target's failure degrades gracefully without taking down the snapshot.

// NasTarget connection config for one network NAS (an element of the COCKPIT_NAS_TARGETS array)
type NasTarget struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // dsm (truenas/omv to follow)
	Addr        string `json:"addr"` // must carry the scheme, e.g. https://192.168.1.10:5001
	Username    string `json:"username"`
	Password    string `json:"password"`
	InsecureTLS bool   `json:"insecureTls"` // self-signed certs are the norm, true recommended by default
}

// nasTargetsEnv credential source for network NAS (D2: not persisted to the DB, not in config.yaml)
const nasTargetsEnv = "COCKPIT_NAS_TARGETS"

// parseNasTargets parses the targets JSON: invalid input is ignored as a whole (logged), an entry missing fields is dropped
// ParseNasTargetsJSON exported wrapper: the vault delivery path (registration response/nas.set_targets
// RPC) reuses the same-shaped env JSON parsing and validation (vault-design.md V6).
func ParseNasTargetsJSON(raw string) []NasTarget {
	return parseNasTargets(raw)
}

func parseNasTargets(raw string) []NasTarget {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var targets []NasTarget
	if err := json.Unmarshal([]byte(raw), &targets); err != nil {
		log.Printf("nas targets: invalid JSON in %s, ignored", nasTargetsEnv)
		return nil
	}
	out := make([]NasTarget, 0, len(targets))
	for _, t := range targets {
		if t.Name == "" || t.Addr == "" || t.Username == "" || t.Password == "" {
			log.Printf("nas target: drop incomplete entry (need name/addr/username/password)")
			continue
		}
		if !strings.HasPrefix(t.Addr, "http://") && !strings.HasPrefix(t.Addr, "https://") {
			log.Printf("nas target %s: addr must start with http(s)://, dropped", t.Name)
			continue
		}
		out = append(out, t)
	}
	return out
}

// nasHTTPClientFactory HTTP client factory (shared by M2 network NAS, skips verification for self-signed certs)
var nasHTTPClientFactory = func(insecure bool) *http.Client {
	transport := &http.Transport{}
	if insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // self-signed is the norm for home NAS, stated explicitly in D2
	}
	return &http.Client{Timeout: nasCmdTimeout, Transport: transport}
}

// nasHTTPGet generic GET: status code check + 8MB response cap (shared by M2 network NAS)
func nasHTTPGet(ctx context.Context, client *http.Client, fullURL string, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// nasDsmSession one DSM session: log in, fetch data in order, log out on exit
type nasDsmSession struct {
	target NasTarget
	client *http.Client
	sid    string
}

// dsmEntry calls entry.cgi once and decodes the data section (success:false returns an error)
func (s *nasDsmSession) dsmEntry(ctx context.Context, params url.Values) (json.RawMessage, error) {
	base := strings.TrimSuffix(s.target.Addr, "/") + "/webapi/entry.cgi"
	q := params
	q.Set("_sid", s.sid)
	body, err := nasHTTPGet(ctx, s.client, base+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if !parsed.Success {
		return nil, fmt.Errorf("dsm error code %d", parsed.Error.Code)
	}
	return parsed.Data, nil
}

// dsmLogin logs in to obtain the sid (the password only passes through url.Values encoding, never appears in errors)
func dsmLogin(ctx context.Context, t NasTarget, client *http.Client) (*nasDsmSession, error) {
	s := &nasDsmSession{target: t, client: client}
	q := url.Values{
		"api":     {"SYNO.API.Auth"},
		"version": {"6"},
		"method":  {"login"},
		"account": {t.Username},
		"passwd":  {t.Password},
		"session": {"StorageManager"},
		"format":  {"sid"},
	}
	// no _sid is sent until the sid is obtained (dsmEntry passes an empty value, DSM ignores an empty _sid)
	data, err := s.dsmEntry(ctx, q)
	if err != nil {
		return nil, err
	}
	var d struct {
		SID string `json:"sid"`
	}
	if err := json.Unmarshal(data, &d); err != nil || d.SID == "" {
		return nil, fmt.Errorf("login response missing sid")
	}
	s.sid = d.SID
	return s, nil
}

// dsmLogout logs out (best-effort, D3b)
func (s *nasDsmSession) dsmLogout() {
	q := url.Values{
		"api":     {"SYNO.API.Auth"},
		"version": {"6"},
		"method":  {"logout"},
		"session": {"StorageManager"},
	}
	_, _ = s.dsmEntry(context.Background(), q)
}

// dsmLoadInfo consumed fields of load_info (fields vary across DSM versions, unavailable ones stay zero-valued)
type dsmLoadInfo struct {
	Pools []struct {
		ID        string   `json:"id"`
		Status    string   `json:"status"`
		Devices   []string `json:"devices"`
		TotalSize int64    `json:"total_size"`
		UsedSize  int64    `json:"used_size"`
	} `json:"pools"`
	Volumes []struct {
		Volume    string `json:"volume"`
		Status    string `json:"status"`
		FsType    string `json:"fs_type"`
		TotalSize int64  `json:"total_size"`
		UsedSize  int64  `json:"used_size"`
		PoolID    string `json:"pool_id"`
	} `json:"volumes"`
}

// dsmListShare consumed fields of list_share
type dsmListShare struct {
	Shares []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"shares"`
}

// dsmPoolState DSM pool status -> unified State (D3b mapping table)
func dsmPoolState(status string) string {
	switch {
	case status == "Normal":
		return "healthy"
	case status == "Degrade" || status == "Degraded":
		return "degraded"
	case strings.HasPrefix(status, "Crash"):
		return "failed"
	case strings.HasPrefix(status, "Resync") || strings.HasPrefix(status, "Migrat"):
		return "resync"
	default:
		return "unknown"
	}
}

// bytesToGB bytes -> GB (decimal GB, consistent with the df side)
func bytesToGB(b int64) float64 {
	return float64(b) / 1e9
}

// dsmSnapshot fetches one DSM's pools/volumes/shares (caller handles Host tagging and failure degradation)
func dsmSnapshot(ctx context.Context, t NasTarget) ([]NasPool, []NasMount, []NasShare, error) {
	client := nasHTTPClientFactory(t.InsecureTLS)
	sess, err := dsmLogin(ctx, t, client)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("target %s login failed: %w", t.Name, err)
	}
	defer sess.dsmLogout()

	var info dsmLoadInfo
	infoData, err := sess.dsmEntry(ctx, url.Values{
		"api": {"SYNO.Storage.CGI.Storage"}, "version": {"2"}, "method": {"load_info"},
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("target %s load_info failed: %w", t.Name, err)
	}
	if err := json.Unmarshal(infoData, &info); err != nil {
		return nil, nil, nil, fmt.Errorf("target %s load_info decode failed: %w", t.Name, err)
	}

	var shareList dsmListShare
	shareData, err := sess.dsmEntry(ctx, url.Values{
		"api": {"SYNO.FileStation.List"}, "version": {"2"}, "method": {"list_share"},
	})
	if err != nil {
		// failing to fetch shares is not fatal: pools/volumes are enough for observation
		log.Printf("nas dsm target %s list_share failed: %v", t.Name, err)
	} else if err := json.Unmarshal(shareData, &shareList); err != nil {
		log.Printf("nas dsm target %s list_share decode failed: %v", t.Name, err)
	}

	pools := make([]NasPool, 0, len(info.Pools))
	for _, p := range info.Pools {
		pools = append(pools, NasPool{
			Name:    p.ID,
			Kind:    "dsm",
			State:   dsmPoolState(p.Status),
			TotalGB: bytesToGB(p.TotalSize),
			UsedGB:  bytesToGB(p.UsedSize),
			Devices: p.Devices,
			Detail:  p.Status,
			Host:    t.Name,
		})
	}
	mounts := make([]NasMount, 0, len(info.Volumes))
	for _, v := range info.Volumes {
		mounts = append(mounts, NasMount{
			Device:    v.PoolID,
			MountPath: v.Volume,
			FsType:    v.FsType,
			TotalGB:   bytesToGB(v.TotalSize),
			UsedGB:    bytesToGB(v.UsedSize),
			Host:      t.Name,
		})
	}
	shares := make([]NasShare, 0, len(shareList.Shares))
	for _, sh := range shareList.Shares {
		shares = append(shares, NasShare{
			Protocol: "smb",
			Name:     sh.Name,
			Path:     sh.Path,
			Hosts:    "",
			Host:     t.Name,
		})
	}
	return pools, mounts, shares, nil
}

// snapshotFromTargets merges all targets of implemented types (single target failure degrades)
// returning false means no target produced a successful result
func (p *NasProvider) snapshotFromTargets(ctx context.Context, snap *NasSnapshot, sources *[]string) bool {
	anyOK := false
	for _, t := range p.currentTargets() {
		var pools []NasPool
		var mounts []NasMount
		var shares []NasShare
		var err error
		switch t.Type {
		case "dsm":
			pools, mounts, shares, err = dsmSnapshot(ctx, t)
		case "truenas":
			pools, mounts, shares, err = truenasSnapshot(ctx, t)
		case "omv":
			// OMV has no unified storage-pool concept, it only produces mounts and shares (nas-design.md D3d)
			mounts, shares, err = omvSnapshot(ctx, t)
		default:
			continue
		}
		if err != nil {
			log.Printf("nas scan: %v", err) // error messages carry only the target name and error code, no credentials
			continue
		}
		anyOK = true
		*sources = append(*sources, t.Type)
		snap.Pools = append(snap.Pools, pools...)
		snap.Mounts = append(snap.Mounts, mounts...)
		snap.Shares = append(snap.Shares, shares...)
	}
	return anyOK
}
