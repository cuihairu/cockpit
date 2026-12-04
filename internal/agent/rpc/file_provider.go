package rpc

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ============ File Provider ============
//
// Remote file management on the agent host: browse / chunked read / write (overwrite and append) / mkdir / delete /
// rename. Whole filesystem visible (the agent has a terminal, an equivalent capability; see file-manager-design.md D1),
// safety via path validation and symlink refusal (D7). All synchronous RPC — the ≤1MB chunk model keeps
// each call within the 30s timeout; large files are pulled chunk-by-chunk in a server loop (download relay).

const (
	// fileReadChunkLimit file.read per-chunk byte limit (server pulls in 256KB chunks)
	fileReadChunkLimit = 1024 * 1024
	// fileWriteChunkLimit file.write per-chunk byte limit (after base64 decoding)
	fileWriteChunkLimit = 1024 * 1024
)

// FileReadChunkLimit / FileWriteChunkLimit shared by capability metadata and server-side validation
func FileReadChunkLimit() int  { return fileReadChunkLimit }
func FileWriteChunkLimit() int { return fileWriteChunkLimit }

// fileNameRe rename target: plain file name, no path separators
var fileNameRe = regexp.MustCompile(`^[^/\x00]{1,255}$`)

// FileProvider remote file management Provider (stateless, registered on all platforms)
type FileProvider struct{}

func NewFileProvider() *FileProvider { return &FileProvider{} }

func (p *FileProvider) Type() string { return "file" }

func (p *FileProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "list":
		return p.List(paramString(params, "dir"))
	case "read":
		return p.Read(params)
	case "write":
		return p.Write(params)
	case "mkdir":
		return p.Mkdir(paramString(params, "path"))
	case "delete":
		return p.Delete(paramString(params, "path"))
	case "rename":
		return p.Rename(paramString(params, "path"), paramString(params, "name"))
	case "chmod":
		return p.Chmod(params)
	case "chown":
		return p.Chown(params)
	case "search":
		return p.Search(params)
	default:
		return nil, fmt.Errorf("unknown file action: %s", action)
	}
}

// cleanAbsPath path safety check: after Clean it must be absolute and not the root directory.
// Rejects relative paths and `..` forms (Clean already dissolves inner `..`; anything left is necessarily non-absolute).
func cleanAbsPath(path, what string) (string, error) {
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("%s must be an absolute path: %q", what, path)
	}
	if cleaned == string(filepath.Separator) {
		return "", fmt.Errorf("%s must not be the filesystem root", what)
	}
	return cleaned, nil
}

// lstatEntry gets entry info; for symlinks returns the link target (does not follow)
func lstatEntry(path string) (os.FileInfo, bool, string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false, "", err
	}
	isSymlink := info.Mode()&os.ModeSymlink != 0
	target := ""
	if isSymlink {
		if t, err := os.Readlink(path); err == nil {
			target = t
		}
	}
	return info, isSymlink, target, nil
}

// List lists the direct entries of a directory (no recursion), directories first + name sort
func (p *FileProvider) List(dir string) (interface{}, error) {
	cleaned, err := cleanAbsPath(dir, "dir")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(cleaned)
	if err != nil {
		return nil, fmt.Errorf("read dir: %w", err)
	}
	out := make([]map[string]interface{}, 0, len(entries))
	for _, e := range entries {
		full := filepath.Join(cleaned, e.Name())
		info, isSymlink, target, err := lstatEntry(full)
		if err != nil {
			continue // skip transient errors such as removal by a race
		}
		isDir := info.IsDir()
		uid, gid := fileStatOwner(full)
		out = append(out, map[string]interface{}{
			"name":      e.Name(),
			"size":      info.Size(),
			"mode":      fmt.Sprintf("%04o", uint32(info.Mode().Perm())),
			"mtime":     info.ModTime().Unix(),
			"uid":       uid,
			"gid":       gid,
			"isDir":     isDir,
			"isSymlink": isSymlink,
			"target":    target,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i]["isDir"] != out[j]["isDir"] {
			return out[i]["isDir"].(bool) // directories first
		}
		return out[i]["name"].(string) < out[j]["name"].(string)
	})
	return map[string]interface{}{
		"dir":     cleaned,
		"entries": out,
	}, nil
}

// Read reads a chunk of a regular file (symlink refusal, D7). Same shape as backup.read.
func (p *FileProvider) Read(params map[string]interface{}) (interface{}, error) {
	path, err := cleanAbsPath(paramString(params, "path"), "path")
	if err != nil {
		return nil, err
	}
	offset := int64(paramFloat(params, "offset"))
	length := int64(paramFloat(params, "length"))
	if length <= 0 || length > fileReadChunkLimit {
		length = fileReadChunkLimit
	}
	info, isSymlink, _, err := lstatEntry(path)
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	if isSymlink {
		return nil, fmt.Errorf("refusing to read symlink: %s", path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	total := info.Size()
	if offset >= total {
		return map[string]interface{}{"data": "", "size": total, "eof": true}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer f.Close()
	if _, err := f.Seek(offset, 0); err != nil {
		return nil, fmt.Errorf("seek: %w", err)
	}
	if remaining := total - offset; length > remaining {
		length = remaining
	}
	buf := make([]byte, length)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, fmt.Errorf("read: %w", err)
	}
	return map[string]interface{}{
		"data": base64.StdEncoding.EncodeToString(buf[:n]),
		"size": total,
		"eof":  offset+int64(n) >= total,
	}, nil
}

// Write writes a file: truncate=true overwrite/create, false append (chunked upload resume, file must exist).
// Symlink refusal (prevents writing through the link); returns the total file size after writing.
func (p *FileProvider) Write(params map[string]interface{}) (interface{}, error) {
	path, err := cleanAbsPath(paramString(params, "path"), "path")
	if err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(paramString(params, "data"))
	if err != nil {
		return nil, fmt.Errorf("data must be base64")
	}
	if len(data) > fileWriteChunkLimit {
		return nil, fmt.Errorf("chunk too large: %d > %d bytes", len(data), fileWriteChunkLimit)
	}
	truncate, _ := params["truncate"].(bool)

	if info, isSymlink, _, err := lstatEntry(path); err == nil {
		if isSymlink {
			return nil, fmt.Errorf("refusing to write through symlink: %s", path)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("path is a directory: %s", path)
		}
	} else if os.IsNotExist(err) {
		// Append mode requires the file to exist: the first chunk of a chunked upload creates
		// the file; if later chunks find the target gone (deleted/moved), appending would yield corrupt fragments
		if !truncate {
			return nil, fmt.Errorf("append target does not exist: %s", path)
		}
	} else {
		return nil, fmt.Errorf("stat: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create parent dir: %w", err)
	}
	// mode optional: 0/omitted = 0644 (existing behavior); the whitelist allows only private-key 0600 and regular 0644,
	// preventing accidental 0777 and the like (ACME deployment uses it to write private keys, see acme-design.md D14)
	perm := os.FileMode(0o644)
	explicit := false
	if raw, ok := params["mode"]; ok && raw != nil && raw != float64(0) {
		mode, ok := raw.(float64)
		if !ok {
			return nil, fmt.Errorf("mode must be a number")
		}
		switch os.FileMode(mode) {
		case 0o600, 0o644:
			perm = os.FileMode(mode)
			explicit = mode == 0o600
		default:
			return nil, fmt.Errorf("mode must be 0600 or 0644")
		}
	}
	flags := os.O_CREATE | os.O_WRONLY
	if truncate {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(path, flags, perm)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	// Permissions of an existing file ignore the OpenFile perm: explicit 0600 (private-key deployment overwrite)
	// needs a follow-up chmod to land; the default path skips chmod, preserving existing behavior (device files, other special targets)
	if explicit {
		if err := f.Chmod(perm); err != nil {
			f.Close()
			return nil, fmt.Errorf("chmod: %w", err)
		}
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}
	info, err := fileStat(f)
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	return map[string]interface{}{"size": info.Size()}, nil
}

// Mkdir creates a directory (multi-level supported); errors if it already exists, preventing mistaking an existing directory for a new one
func (p *FileProvider) Mkdir(path string) (interface{}, error) {
	cleaned, err := cleanAbsPath(path, "path")
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(cleaned); err == nil {
		return nil, fmt.Errorf("path already exists: %s", cleaned)
	}
	if err := os.MkdirAll(cleaned, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir: %w", err)
	}
	return map[string]interface{}{}, nil
}

// Delete removes a file or recursively removes a directory; for symlinks only the link itself is removed (Remove does not follow)
func (p *FileProvider) Delete(path string) (interface{}, error) {
	cleaned, err := cleanAbsPath(path, "path")
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(cleaned); err != nil {
		return nil, fmt.Errorf("remove: %w", err)
	}
	return map[string]interface{}{}, nil
}

// Rename renames within the same directory: name must be a plain file name; existing target rejected (no silent overwrite)
func (p *FileProvider) Rename(path, name string) (interface{}, error) {
	cleaned, err := cleanAbsPath(path, "path")
	if err != nil {
		return nil, err
	}
	if !fileNameRe.MatchString(name) || name == "." || name == ".." {
		return nil, fmt.Errorf("invalid name: %q", name)
	}
	target := filepath.Join(filepath.Dir(cleaned), name)
	if _, err := os.Lstat(target); err == nil {
		return nil, fmt.Errorf("target already exists: %s", name)
	}
	if err := os.Rename(cleaned, target); err != nil {
		return nil, fmt.Errorf("rename: %w", err)
	}
	return map[string]interface{}{"path": target}, nil
}

// ============ Permission editing (see file-manager-design.md M4, D20-D21) ============

// fileMaxID uid/gid upper bound (uint32 semantics)
const fileMaxID = 1<<32 - 1

// chmodChownTarget validates the path and refuses symlinks (D7 extension: chmod/chown on
// a link would act on its target, making an exception to the "do not follow" discipline)
func chmodChownTarget(path string) (string, os.FileInfo, error) {
	cleaned, err := cleanAbsPath(path, "path")
	if err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(cleaned)
	if err != nil {
		return "", nil, fmt.Errorf("path not found: %s", cleaned)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("refusing to operate on a symlink: %s", cleaned)
	}
	return cleaned, info, nil
}

// numParam takes a numeric param (JSON numbers are always float64), requiring a non-negative integer
func numParam(params map[string]interface{}, key string, max float64) (float64, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return 0, fmt.Errorf("%s is required", key)
	}
	v, ok := raw.(float64)
	if !ok || v != float64(int64(v)) || v < 0 || v > max {
		return 0, fmt.Errorf("%s must be an integer in [0, %d]", key, int64(max))
	}
	return v, nil
}

// Chmod changes permission bits (0-0o777, does not touch setuid/sticky)
func (p *FileProvider) Chmod(params map[string]interface{}) (interface{}, error) {
	cleaned, _, err := chmodChownTarget(paramString(params, "path"))
	if err != nil {
		return nil, err
	}
	mode, err := numParam(params, "mode", 0o777)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(cleaned, os.FileMode(mode)); err != nil {
		return nil, fmt.Errorf("chmod: %w", err)
	}
	return map[string]interface{}{"mode": fmt.Sprintf("%04o", int(mode))}, nil
}

// Chown changes owner uid/gid (no username resolution — username namespaces are unreliable across machines)
func (p *FileProvider) Chown(params map[string]interface{}) (interface{}, error) {
	cleaned, _, err := chmodChownTarget(paramString(params, "path"))
	if err != nil {
		return nil, err
	}
	uid, err := numParam(params, "uid", fileMaxID)
	if err != nil {
		return nil, err
	}
	gid, err := numParam(params, "gid", fileMaxID)
	if err != nil {
		return nil, err
	}
	if err := os.Chown(cleaned, int(uid), int(gid)); err != nil {
		return nil, fmt.Errorf("chown: %w", err)
	}
	return map[string]interface{}{"uid": int(uid), "gid": int(gid)}, nil
}

// ============ Text search (see file-manager-design.md M2, D10-D11) ============

const (
	// fileSearchMaxDepth recursion depth limit
	fileSearchMaxDepth = 8
	// fileSearchMaxFiles total scanned file limit (guards against large directory trees)
	fileSearchMaxFiles = 5000
	// fileSearchMaxMatches match count limit (stop once reached)
	fileSearchMaxMatches = 200
	// fileSearchMaxFileSize per-file size limit for participating in search (aligned with the editor read limit)
	fileSearchMaxFileSize = 1024 * 1024
	// fileSearchMaxQuery keyword length limit
	fileSearchMaxQuery = 256
	// fileSearchLineMaxChars truncation length for matched line text
	fileSearchLineMaxChars = 200
)

// fileSearchTimeout total timeout for a single search (var: tests inject a short timeout to cover the deadline branch)
var fileSearchTimeout = 15 * time.Second

// Search recursive text search within a directory: plain-text contains (D10, ReDoS-proof, same discipline as logs grep),
// case-insensitive by default; skips symlink/binary/large files (D11), setting truncated at each limit.
// Stops at the match cap and returns what it has — search is a browsing-type operation; partial results are equally usable.
func (p *FileProvider) Search(params map[string]interface{}) (interface{}, error) {
	dir, err := cleanAbsPath(paramString(params, "dir"), "dir")
	if err != nil {
		return nil, err
	}
	query := paramString(params, "query")
	if query == "" {
		return nil, fmt.Errorf("query required")
	}
	if len(query) > fileSearchMaxQuery {
		return nil, fmt.Errorf("query too long (max %d bytes)", fileSearchMaxQuery)
	}
	caseSensitive, _ := params["caseSensitive"].(bool)
	maxResults := fileSearchMaxMatches
	if n := int(paramFloat(params, "maxResults")); n > 0 && n < fileSearchMaxMatches {
		maxResults = n
	}
	needle := query
	if !caseSensitive {
		needle = strings.ToLower(query)
	}

	type searchState struct {
		matches   []map[string]interface{}
		scanned   int
		skipped   int
		truncated bool
	}
	st := &searchState{matches: []map[string]interface{}{}}
	rootDepth := strings.Count(dir, string(filepath.Separator))
	deadline := time.Now().Add(fileSearchTimeout)

	// walkFn only returns nil/SkipAll/SkipDir, so the WalkDir result needs no further checking
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // skip transient errors like unreadable directories, do not abort the whole search
		}
		if time.Now().After(deadline) {
			st.truncated = true
			return filepath.SkipAll
		}
		// WalkDir's path is always under dir, so Rel cannot fail
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			base := d.Name()
			if rel != "." && (base == ".git" || base == "node_modules") {
				return filepath.SkipDir
			}
			// depth is counted from the root directory's level; over-limit subtrees are pruned
			if rel != "." && strings.Count(path, string(filepath.Separator))-rootDepth > fileSearchMaxDepth {
				st.truncated = true
				return filepath.SkipDir
			}
			return nil
		}
		// only search regular files: symlinks (WalkDir Lstat semantics), devices, etc. are all skipped (D7 extension)
		if !d.Type().IsRegular() {
			return nil
		}
		st.scanned++
		if st.scanned > fileSearchMaxFiles {
			st.truncated = true
			return filepath.SkipAll
		}
		info, err := d.Info()
		if err != nil || info.Size() > fileSearchMaxFileSize {
			st.skipped++
			return nil
		}
		matches, scannedLine := searchInFile(path, needle, caseSensitive, maxResults-len(st.matches))
		for _, m := range matches {
			m["path"] = rel // presented relative to dir
		}
		st.matches = append(st.matches, matches...)
		if scannedLine {
			st.skipped++
		}
		if len(st.matches) >= maxResults {
			st.truncated = true
			return filepath.SkipAll
		}
		return nil
	})
	return map[string]interface{}{
		"matches":   st.matches,
		"truncated": st.truncated,
		"scanned":   st.scanned,
		"skipped":   st.skipped,
	}, nil
}

// searchInFile scans one file line by line, returning matches (caller fills in the relative info) and whether it was skipped as binary
func searchInFile(path, needle string, caseSensitive bool, budget int) (matches []map[string]interface{}, binarySkipped bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	// binary detection: skip if the first 512 bytes contain NUL (same heuristic as git)
	head := make([]byte, 512)
	n, _ := f.Read(head)
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return nil, true
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, false
	}

	matches = nil
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), fileSearchMaxFileSize)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Text()
		hay := line
		if !caseSensitive {
			hay = strings.ToLower(line)
		}
		if !strings.Contains(hay, needle) {
			continue
		}
		text := line
		if len(text) > fileSearchLineMaxChars {
			text = text[:fileSearchLineMaxChars]
		}
		matches = append(matches, map[string]interface{}{
			"path": path,
			"line": lineNo,
			"text": text,
		})
		if len(matches) >= budget {
			break
		}
	}
	return matches, false
}
