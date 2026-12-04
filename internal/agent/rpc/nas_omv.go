package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// ============ NAS M2: OMV (OpenMediaVault) Provider ============
//
// Reach the OMV JSON-RPC over the agent internal network (see nas-design.md D3d): POST rpc.php,
// body {"service","method","params"}, response wrapper {"response":...,"error":...};
// authentication goes through the X-Openmediavault-Sessionid request header (not Cookie, not body). Credentials come
// from COCKPIT_NAS_TARGETS and never enter snapshots/logs/error messages; a single target failure degrades.

// omvEntry calls rpc.php once and decodes the response section (a non-empty error returns an error,
// the message is truncated to keep long traces out of logs)
func omvEntry(ctx context.Context, client *http.Client, addr, sid, service, method string, params interface{}) (json.RawMessage, error) {
	body, err := json.Marshal(map[string]interface{}{
		"service": service, "method": method, "params": params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(addr, "/")+"/rpc.php", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if sid != "" {
		req.Header.Set("X-Openmediavault-Sessionid", sid)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Response json.RawMessage `json:"response"`
		Error    *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if parsed.Error != nil {
		msg := parsed.Error.Message
		if len(msg) > 100 {
			msg = msg[:100]
		}
		return nil, fmt.Errorf("omv error %d: %s", parsed.Error.Code, msg)
	}
	return parsed.Response, nil
}

// omvLogin logs in to obtain the sessionid (the password stays in the request body only, never enters error messages)
func omvLogin(ctx context.Context, t NasTarget, client *http.Client) (string, error) {
	resp, err := omvEntry(ctx, client, t.Addr, "", "session", "login",
		map[string]string{"username": t.Username, "password": t.Password})
	if err != nil {
		return "", err
	}
	var d struct {
		SessionID string `json:"sessionid"`
	}
	if err := json.Unmarshal(resp, &d); err != nil || d.SessionID == "" {
		// an account with 2FA enabled returns challengeRequired without a sessionid, treated as failure (D3d)
		return "", fmt.Errorf("login response missing sessionid")
	}
	return d.SessionID, nil
}

// omvFilesystem one enumerateFilesystems entry: the capacity fields are binary_format
// strings ("1.50 GiB", "-1" when not mounted), see parseBinarySize
type omvFilesystem struct {
	Devicefile string `json:"devicefile"`
	Type       string `json:"type"`
	Mounted    bool   `json:"mounted"`
	Mountpoint string `json:"mountpoint"`
	Size       string `json:"size"`
	Used       string `json:"used"`
}

// omvShareList the {total, data} wrapper of getShareList; the SMB/NFS entries share
// overlapping fields, so one struct lets each side take what it needs (NFS has no enable and stays false, SMB has no client)
type omvShareList struct {
	Data []struct {
		Sharedfoldername string `json:"sharedfoldername"`
		Comment          string `json:"comment"`
		Enable           bool   `json:"enable"`
		Client           string `json:"client"`
		Hostsallow       string `json:"hostsallow"`
	} `json:"data"`
}

// omvBinaryUnits binary_format unit -> number of bytes (IEC binary units)
var omvBinaryUnits = map[string]float64{
	"B":   1,
	"KIB": 1024,
	"MIB": 1024 * 1024,
	"GIB": 1024 * 1024 * 1024,
	"TIB": 1024 * 1024 * 1024 * 1024,
	"PIB": 1024 * 1024 * 1024 * 1024 * 1024,
}

// parseBinarySize parses OMV binary_format output ("1.50 GiB") into decimal GB
// (consistent with the df side); invalid/negative value or unknown unit -> 0 (frontend shows -)
func parseBinarySize(s string) float64 {
	fields := strings.Fields(strings.TrimSpace(s))
	if len(fields) != 2 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0
	}
	unit, ok := omvBinaryUnits[strings.ToUpper(fields[1])]
	if !ok {
		return 0
	}
	return v * unit / 1e9
}

// omvSnapshot fetches one OMV's filesystems/shares (caller handles Host tagging and failure degradation).
// Pools is left empty: OMV has no unified storage-pool concept (D3d), the underlying mdadm is surfaced by the OS layer
func omvSnapshot(ctx context.Context, t NasTarget) ([]NasMount, []NasShare, error) {
	client := nasHTTPClientFactory(t.InsecureTLS)
	sid, err := omvLogin(ctx, t, client)
	if err != nil {
		return nil, nil, fmt.Errorf("target %s login failed: %w", t.Name, err)
	}
	defer func() {
		_, _ = omvEntry(context.Background(), client, t.Addr, sid, "session", "logout", struct{}{})
	}()

	fsData, err := omvEntry(ctx, client, t.Addr, sid, "filesystemmgmt", "enumerateFilesystems", struct{}{})
	if err != nil {
		return nil, nil, fmt.Errorf("target %s enumerateFilesystems failed: %w", t.Name, err)
	}
	var fss []omvFilesystem
	if err := json.Unmarshal(fsData, &fss); err != nil {
		return nil, nil, fmt.Errorf("target %s enumerateFilesystems decode failed: %w", t.Name, err)
	}

	mounts := make([]NasMount, 0, len(fss))
	for _, fs := range fss {
		// mounted + mountpoint as a fallback filter for swap/unmounted entries (enumerateFilesystems has no type filter)
		if !fs.Mounted || fs.Mountpoint == "" {
			continue
		}
		mounts = append(mounts, NasMount{
			Device:    fs.Devicefile,
			MountPath: fs.Mountpoint,
			FsType:    fs.Type,
			TotalGB:   parseBinarySize(fs.Size),
			UsedGB:    parseBinarySize(fs.Used),
			Host:      t.Name,
		})
	}

	shares := make([]NasShare, 0)
	for _, spec := range []struct {
		service, method string
		protocol        string
	}{
		{"smb", "getShareList", "smb"},
		{"nfs", "getShareList", "nfs"},
	} {
		shareData, err := omvEntry(ctx, client, t.Addr, sid, spec.service, spec.method,
			map[string]int{"start": 0, "limit": -1})
		if err != nil {
			// failing to fetch shares is not fatal: filesystems are enough for observation
			log.Printf("nas omv target %s %s.%s failed: %v", t.Name, spec.service, spec.method, err)
			continue
		}
		var list omvShareList
		if err := json.Unmarshal(shareData, &list); err != nil {
			log.Printf("nas omv target %s %s decode failed: %v", t.Name, spec.service, err)
			continue
		}
		for _, sh := range list.Data {
			if spec.protocol == "smb" && !sh.Enable {
				continue // SMB keeps only enabled entries; the NFS schema has no enable field so all are kept
			}
			hosts := sh.Hostsallow
			if spec.protocol == "nfs" {
				hosts = sh.Client
			}
			shares = append(shares, NasShare{
				Protocol: spec.protocol,
				Name:     sh.Sharedfoldername,
				Comment:  sh.Comment,
				Hosts:    hosts,
				Host:     t.Name,
			})
		}
	}
	return mounts, shares, nil
}
