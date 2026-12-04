package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Remote file management API (see docs/guide/file-manager-design.md for the design).
// Mounted under /api/agents/{id}/files/... (the /agents/ branch of serveAPI forwards here).
//
//	POST /api/agents/{id}/files/list     {dir}
//	POST /api/agents/{id}/files/read     {path, offset, length} (editor only)
//	POST /api/agents/{id}/files/write    {path, data, truncate} (audited)
//	POST /api/agents/{id}/files/mkdir    {path} (audited)
//	POST /api/agents/{id}/files/delete   {path} (audited)
//	POST /api/agents/{id}/files/rename   {path, name} (audited)
//	POST /api/agents/{id}/files/chmod    {path, mode} (audited, M4/D22)
//	POST /api/agents/{id}/files/chown    {path, uid, gid} (audited, M4/D22)
//	POST /api/agents/{id}/files/search   {dir, query, caseSensitive} (text search, not audited)
//	GET  /api/agents/{id}/files/download?path=   chunked streaming forward
//
// Only change-type operations are audited (D9); file contents never enter audit or logs.

// filesDownloadChunk is the download chunk size (agent cap 1MB, same as backup download)
const filesDownloadChunk = 256 * 1024

// filesDownloadTimeout is the overall download timeout
const filesDownloadTimeout = 15 * time.Minute

// handleAgentFilesAPI dispatches /api/agents/{id}/files/{action}
// rest is the part after "/agents/" (of the form "{agentID}/files/list")
func (s *Server) handleAgentFilesAPI(w http.ResponseWriter, r *http.Request, rest string) {
	const suffix = "/files/"
	idx := strings.Index(rest, suffix)
	if idx <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	agentID := rest[:idx]
	action := rest[idx+len(suffix):]
	if agentID == "" || action == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if _, ok := s.registry.Get(agentID); !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, "agent offline")
		return
	}

	switch action {
	case "list", "read", "write", "mkdir", "delete", "rename", "chmod", "chown", "search":
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.forwardFileRPC(w, r, agentID, "file."+action, action)
	case "download":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleFileDownload(w, r, agentID)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// fileRPRequest is the generic forwarding request body: path-type actions + read/write/search/chmod/chown specific fields
type fileRPRequest struct {
	Dir           string   `json:"dir"`
	Path          string   `json:"path"`
	Name          string   `json:"name"`
	Offset        *int64   `json:"offset"`
	Length        *int64   `json:"length"`
	Data          string   `json:"data"`
	Truncate      *bool    `json:"truncate"`
	Query         string   `json:"query"`
	CaseSensitive *bool    `json:"caseSensitive"`
	Mode          *float64 `json:"mode"` // chmod: permission bits 0-0o777
	UID           *float64 `json:"uid"`  // chown: 0-uint32
	GID           *float64 `json:"gid"`
}

// validFileNumber validates numeric parameters with the same rules on both ends (D20): non-negative integer and <= max
func validFileNumber(v *float64, max float64) bool {
	return v != nil && *v == math.Trunc(*v) && *v >= 0 && *v <= max
}

// cleanServerPath validates paths on the server side, with rules matching the agent's cleanAbsPath (defense on both ends):
// after Clean it must be an absolute path and not the root directory
func cleanServerPath(path, what string) (string, bool) {
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) || cleaned == string(filepath.Separator) {
		return "", false
	}
	return cleaned, true
}

// forwardFileRPC validates paths, then forwards the RPC and passes the result through
func (s *Server) forwardFileRPC(w http.ResponseWriter, r *http.Request, agentID, method, action string) {
	var req fileRPRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	params := map[string]interface{}{}
	switch action {
	case "list":
		dir, ok := cleanServerPath(req.Dir, "dir")
		if !ok {
			s.handleError(w, r, http.StatusBadRequest, "dir must be an absolute path")
			return
		}
		params["dir"] = dir
	case "read", "write", "mkdir", "delete":
		path, ok := cleanServerPath(req.Path, "path")
		if !ok {
			s.handleError(w, r, http.StatusBadRequest, "path must be an absolute path")
			return
		}
		params["path"] = path
	case "chmod":
		path, ok := cleanServerPath(req.Path, "path")
		if !ok {
			s.handleError(w, r, http.StatusBadRequest, "path must be an absolute path")
			return
		}
		if !validFileNumber(req.Mode, 0o777) {
			s.handleError(w, r, http.StatusBadRequest, "mode must be an integer in [0, 0777]")
			return
		}
		params["path"] = path
		params["mode"] = *req.Mode
	case "chown":
		path, ok := cleanServerPath(req.Path, "path")
		if !ok {
			s.handleError(w, r, http.StatusBadRequest, "path must be an absolute path")
			return
		}
		if !validFileNumber(req.UID, 1<<32-1) || !validFileNumber(req.GID, 1<<32-1) {
			s.handleError(w, r, http.StatusBadRequest, "uid/gid must be integers in [0, 4294967295]")
			return
		}
		params["path"] = path
		params["uid"] = *req.UID
		params["gid"] = *req.GID
	case "rename":
		path, ok := cleanServerPath(req.Path, "path")
		if !ok {
			s.handleError(w, r, http.StatusBadRequest, "path must be an absolute path")
			return
		}
		if !validFileName(req.Name) {
			s.handleError(w, r, http.StatusBadRequest, "invalid name")
			return
		}
		params["path"] = path
		params["name"] = req.Name
	case "search":
		// Same rules on both ends (D12): dir path validation + non-empty query <=256; browse in nature, not audited
		dir, ok := cleanServerPath(req.Dir, "dir")
		if !ok {
			s.handleError(w, r, http.StatusBadRequest, "dir must be an absolute path")
			return
		}
		if req.Query == "" || len(req.Query) > 256 {
			s.handleError(w, r, http.StatusBadRequest, "query must be 1-256 bytes")
			return
		}
		params["dir"] = dir
		params["query"] = req.Query
		if req.CaseSensitive != nil {
			params["caseSensitive"] = *req.CaseSensitive
		}
	}

	if action == "read" {
		offset, length := int64(0), int64(filesDownloadChunk)
		if req.Offset != nil {
			offset = *req.Offset
		}
		if req.Length != nil && *req.Length > 0 {
			length = *req.Length
			// Same 1MB cap as the write side (see the comment below): without a pre-check an oversized
			// length makes the agent's response frame exceed the /ws single-frame limit (wsReadLimit)
			if length > 1024*1024 {
				s.handleError(w, r, http.StatusBadRequest, "length too large (max 1MB)")
				return
			}
		}
		params["offset"] = float64(offset)
		params["length"] = float64(length)
	}
	if action == "write" {
		raw, err := base64.StdEncoding.DecodeString(req.Data)
		if err != nil {
			s.handleError(w, r, http.StatusBadRequest, "data must be base64")
			return
		}
		// Cap pre-check matching the agent's limit (rejects oversized request bodies from blowing through memory by default)
		if len(raw) > 1024*1024 {
			s.handleError(w, r, http.StatusBadRequest, "chunk too large (max 1MB)")
			return
		}
		truncate := true
		if req.Truncate != nil {
			truncate = *req.Truncate
		}
		params["data"] = req.Data
		params["truncate"] = truncate
	}

	resp, err := s.CallAgent(agentID, method, params)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to reach agent: "+err.Error())
		return
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil || rpcResp.Status == "error" {
		s.handleError(w, r, http.StatusBadGateway, "agent rejected the operation")
		return
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	if data == nil {
		data = map[string]interface{}{}
	}

	switch action {
	case "write":
		// Audit records only new write sessions (truncate=true: editor save/chunked first chunk/overwrite upload);
		// append continuation chunks (chunked upload's truncate=false) are not recorded - otherwise a large-file chunked
		// upload would spam one file_write per chunk (file-manager-design M3/D18)
		if req.Truncate == nil || *req.Truncate {
			s.auditFile(r, agentID, audit.ActionFileWrite, req.Path, nil)
		}
	case "mkdir":
		s.auditFile(r, agentID, audit.ActionFileMkdir, req.Path, nil)
	case "delete":
		s.auditFile(r, agentID, audit.ActionFileDelete, req.Path, nil)
	case "rename":
		s.auditFile(r, agentID, audit.ActionFileRename, req.Path,
			map[string]interface{}{"new_name": req.Name})
	case "chmod":
		s.auditFile(r, agentID, audit.ActionFileChmod, req.Path,
			map[string]interface{}{"mode": fmt.Sprintf("%04o", int(*req.Mode))})
	case "chown":
		s.auditFile(r, agentID, audit.ActionFileChown, req.Path,
			map[string]interface{}{"uid": int(*req.UID), "gid": int(*req.GID)})
	}
	s.writeJSON(w, http.StatusOK, data)
}

// validFileName is the rename target: a pure file name, no path separators (both platform spellings rejected)
func validFileName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\") && !strings.ContainsRune(name, 0)
}

// handleFileDownload pulls the file in chunks and streams it through (same skeleton as backup download, the server never stores to disk)
func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request, agentID string) {
	rawPath := r.URL.Query().Get("path")
	cleaned, ok := cleanServerPath(rawPath, "path")
	if !ok {
		s.handleError(w, r, http.StatusBadRequest, "path must be an absolute path")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), filesDownloadTimeout)
	defer cancel()

	name := filepath.Base(cleaned)
	readChunk := func(offset int64) (data []byte, total int64, eof bool, err error) {
		resp, err := s.CallAgent(agentID, "file.read", map[string]interface{}{
			"path": cleaned, "offset": float64(offset), "length": float64(filesDownloadChunk),
		})
		if err != nil {
			return nil, 0, false, err
		}
		rpcResp, err := protocol.DecodeRPCResponse(resp)
		if err != nil || rpcResp.Status == "error" {
			return nil, 0, false, fmt.Errorf("agent read error")
		}
		m, _ := rpcResp.Data.(map[string]interface{})
		b64, _ := m["data"].(string)
		data, err = base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, 0, false, fmt.Errorf("bad chunk data")
		}
		if v, ok := m["size"].(float64); ok {
			total = int64(v)
		}
		eof, _ = m["eof"].(bool)
		return data, total, eof, nil
	}

	offset := int64(0)
	chunk, total, eof, err := readChunk(0)
	if err != nil {
		s.handleError(w, r, http.StatusBadGateway, "failed to read file: "+err.Error())
		return
	}
	if total > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	for {
		select {
		case <-ctx.Done():
			return // client disconnected or timed out
		default:
		}
		if _, err := w.Write(chunk); err != nil {
			return
		}
		if eof || len(chunk) == 0 {
			break
		}
		offset += int64(len(chunk))
		if chunk, _, eof, err = readChunk(offset); err != nil {
			return // mid-stream failure: Content-Length is incomplete, the client can detect the anomaly
		}
	}
}

// auditFile audits file changes (paths are operational info and may be recorded; contents never enter audit)
func (s *Server) auditFile(r *http.Request, agentID, action, path string, details map[string]interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	if details == nil {
		details = map[string]interface{}{}
	}
	details["agent"] = agentID
	s.audit.LogResource(username, action, audit.ResourceFile, path,
		details, s.getClientIP(r), r.UserAgent())
}
