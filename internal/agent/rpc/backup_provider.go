package rpc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ============ Backup Provider ============
//
// Local file backup on the agent host: packs the source path list into one tar.gz dropped into the
// destination directory (a second local disk / NAS mount point); the server only does scheduling and
// history records, the backup data flow never passes through the server (an agent's outbound WebSocket
// cannot carry large data, see backup-design.md D1). Packing takes minutes; reuses the stack provider's async task model to dodge the 30s RPC timeout.

var (
	// backupNameRe backup name (filename prefix) constraint, same as stackNameRe
	backupNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// backupFileNameRe backup.delete accepts only a file name (not a path), ruling out traversal at the root
	backupFileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.tar\.gz$`)
	// backupRemoteDestRe rclone remote target remote:path (M2 D22): the leading segment maps to
	// a rclone.conf section name (starts alphanumeric, syntactically cannot start with -,
	// preventing rclone from misreading it as a flag during exec); the path segment forbids whitespace and control characters
	backupRemoteDestRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*:[^\x00-\x20\x7f]+$`)
)

// File/random primitive injection points: production is the stdlib implementation, only so tests can cover the defensive
// branches (go1.26 crypto/rand never fails; stat/close of just-opened/created local files never fails).
var (
	randRead   = rand.Read
	fileStat   = func(f *os.File) (os.FileInfo, error) { return f.Stat() }
	fileClose  = func(f *os.File) error { return f.Close() }
	osReadlink = os.Readlink
)

const (
	backupLogLimit = 200 * 1024 // task log ring buffer cap
	// BackupMaxTasks concurrent backup task cap (IO intensive, more conservative than stack)
	BackupMaxTasks = 2
	// backupReadChunkLimit per-chunk byte cap for backup.read (server actually uses smaller chunks)
	backupReadChunkLimit = 1024 * 1024
	backupTimeFormat     = "20060102-150405"
	// backupHookMaxLen pre-hook command length cap (matches the BackupConfig.PreHook gorm size)
	backupHookMaxLen = 1024
)

// backupHookTimeout single pre-hook execution cap (M3 D29: dumping a large DB can take minutes,
// but packing + push still follow in the task); a var for easy test injection
var backupHookTimeout = 5 * time.Minute

const (
	backupTaskRunning = "running"
	backupTaskSuccess = "success"
	backupTaskFailed  = "failed"
)

// BackupConfig Backup Provider configuration
type BackupConfig struct {
	MaxTasks int              // concurrent task cap, defaults to BackupMaxTasks
	Now      func() time.Time // injectable clock
	NewID    func() string    // injectable task ID generator
}

// BackupProvider file backup Provider
type BackupProvider struct {
	now       func() time.Time
	newID     func() string
	rcloneBin string // rclone executable, tests inject a fake (M2 D18)

	mu    sync.Mutex
	tasks map[string]*backupTask
	locks map[string]*sync.Mutex // per-backup-name mutex: the same backup allows no concurrency (retention cleanup would trample each other)
	sem   chan struct{}
}

func NewBackupProvider(cfg BackupConfig) *BackupProvider {
	max := cfg.MaxTasks
	if max <= 0 {
		max = BackupMaxTasks
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	newID := cfg.NewID
	if newID == nil {
		newID = func() string {
			b := make([]byte, 8)
			if _, err := randRead(b); err != nil {
				return fmt.Sprintf("b%d", time.Now().UnixNano())
			}
			return "b" + hex.EncodeToString(b)
		}
	}
	return &BackupProvider{
		now:       now,
		newID:     newID,
		rcloneBin: "rclone",
		tasks:     make(map[string]*backupTask),
		locks:     make(map[string]*sync.Mutex),
		sem:       make(chan struct{}, max),
	}
}

func (p *BackupProvider) Type() string { return "backup" }

func (p *BackupProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "run":
		return p.RunBackup(params)
	case "restore":
		return p.RunRestore(params)
	case "task.get":
		return p.GetTask(paramString(params, "taskId"))
	case "read":
		return p.ReadChunk(params)
	case "list":
		return p.ListFiles(paramString(params, "dir"))
	case "delete":
		return p.DeleteFile(paramString(params, "dir"), paramString(params, "name"))
	case "remote.sync":
		return p.SyncRemote(params)
	default:
		return nil, fmt.Errorf("unknown backup action: %s", action)
	}
}

// backupTask in-memory state of one backup/restore task
type backupTask struct {
	ID           string
	Action       string // backup / restore
	Name         string
	ConfigID     int64
	Status       string
	Error        string
	File         string // backup file name on success (no directory)
	Size         int64
	RemoteDest   string // rclone remote target, empty = no push (M2 D20)
	RemoteStatus string // ok / failed (when RemoteDest is set; failure does not change the task's terminal status, D21)
	RemoteError  string
	Log          *cappedBuffer
	StartedAt    time.Time
	FinishedAt   time.Time
}

// ============ action implementations ============

// RunBackup validates params then starts the packing task asynchronously, returning taskId immediately
func (p *BackupProvider) RunBackup(params map[string]interface{}) (interface{}, error) {
	name := paramString(params, "name")
	if !backupNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid backup name: %q", name)
	}
	destDir := paramString(params, "destDir")
	if !filepath.IsAbs(filepath.Clean(destDir)) {
		return nil, fmt.Errorf("destDir must be absolute: %q", destDir)
	}
	sources, err := backupSources(params)
	if err != nil {
		return nil, err
	}
	retention := int(paramFloat(params, "retention"))
	configID := int64(paramFloat(params, "configId"))
	remoteDest := paramString(params, "remoteDest")
	if remoteDest != "" && !backupRemoteDestRe.MatchString(remoteDest) {
		return nil, fmt.Errorf("invalid remoteDest: %q", remoteDest)
	}
	preHook := paramString(params, "preHook")
	if len(preHook) > backupHookMaxLen {
		return nil, fmt.Errorf("preHook too long: %d bytes (max %d)", len(preHook), backupHookMaxLen)
	}

	lock, ok := p.nameLock(name)
	if !ok {
		return nil, fmt.Errorf("backup %s busy", name)
	}
	select {
	case p.sem <- struct{}{}:
	default:
		lock.Unlock()
		return nil, fmt.Errorf("too many concurrent backup tasks")
	}

	task := &backupTask{
		ID:         p.newID(),
		Action:     "backup",
		Name:       name,
		ConfigID:   configID,
		Status:     backupTaskRunning,
		RemoteDest: remoteDest,
		Log:        &cappedBuffer{limit: backupLogLimit},
		StartedAt:  p.now(),
	}
	p.mu.Lock()
	p.tasks[task.ID] = task
	p.pruneTasksLocked()
	p.mu.Unlock()

	go func() {
		defer func() { <-p.sem }()
		defer lock.Unlock()

		// M3 D26-D28: run the database hot-backup command before packing; failure aborts (an inconsistent
		// snapshot is worse than none), no pack, no remote push, retention untouched
		err := p.runHook(task, preHook)
		var file string
		var size int64
		if err == nil {
			file, size, err = p.pack(task, name, sources, destDir, retention)
		}
		// M2 D18: when local packing succeeds and an offsite target exists, append the rclone push;
		// push failure does not change the task's terminal status (D21), only records RemoteStatus for server notification
		remoteStatus, remoteErr := "", error(nil)
		if err == nil && remoteDest != "" {
			remoteStatus, remoteErr = p.pushRemote(task, filepath.Join(destDir, file), remoteDest)
		}
		// terminal-status fields are updated under the lock: GetTask polling (server side) reads them concurrently
		p.mu.Lock()
		task.FinishedAt = p.now()
		task.File = file
		task.Size = size
		task.RemoteStatus = remoteStatus
		if remoteErr != nil {
			task.RemoteError = remoteErr.Error()
		}
		if err != nil {
			task.Status = backupTaskFailed
			task.Error = err.Error()
			fmt.Fprintf(task.Log, "\n[error] %v\n", err)
		} else {
			task.Status = backupTaskSuccess
		}
		p.mu.Unlock()
	}()

	return map[string]interface{}{"taskId": task.ID, "status": "started"}, nil
}

// GetTask queries task status (used by server polling)
func (p *BackupProvider) GetTask(taskID string) (map[string]interface{}, error) {
	if taskID == "" {
		return nil, fmt.Errorf("taskId required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	task, ok := p.tasks[taskID]
	if !ok {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}
	// task fields are read under the lock: the worker goroutine writes the terminal status concurrently (cappedBuffer's own
	// lock protects only the log buffer itself)
	return map[string]interface{}{
		"taskId":       task.ID,
		"action":       task.Action,
		"name":         task.Name,
		"configId":     task.ConfigID,
		"status":       task.Status,
		"error":        task.Error,
		"file":         task.File,
		"size":         task.Size,
		"remoteStatus": task.RemoteStatus,
		"remoteError":  task.RemoteError,
		"log":          task.Log.String(),
		"startedAt":    task.StartedAt.Unix(),
		"finishedAt":   task.FinishedAt.Unix(),
	}, nil
}

// BackupFile a backup artifact in the destination directory
type BackupFile struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

// ListFiles lists regular *.tar.gz files in the directory (backup artifact browsing)
func (p *BackupProvider) ListFiles(dir string) (map[string]interface{}, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("dir must be absolute: %q", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read dir: %w", err)
	}
	var files []BackupFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, BackupFile{Name: e.Name(), Size: info.Size(), Mtime: info.ModTime().Unix()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Mtime > files[j].Mtime })
	return map[string]interface{}{"files": files}, nil
}

// DeleteFile deletes the specified backup file in the directory; name must be a pure file name
// pushRemote rclone copy pushes a local file to the remote (shared by M2 D18/D24).
// rclone's failure reason is on stderr; a summary goes into the log and error message (exit status is uninformative).
func (p *BackupProvider) pushRemote(task *backupTask, localPath, remoteDest string) (string, error) {
	fmt.Fprintf(task.Log, "[remote] rclone copy → %s\n", remoteDest)
	out, err := exec.Command(p.rcloneBin, "copy", "--transfers", "2", localPath, remoteDest).CombinedOutput()
	if summary := strings.TrimSpace(string(out)); summary != "" {
		if len(summary) > 2048 {
			summary = summary[:2048] + "…"
		}
		fmt.Fprintf(task.Log, "[remote] %s\n", summary)
	}
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if len(detail) > 512 {
			detail = detail[:512]
		}
		if detail != "" {
			return "failed", fmt.Errorf("rclone copy: %v: %s", err, detail)
		}
		return "failed", fmt.Errorf("rclone copy: %v", err)
	}
	fmt.Fprintf(task.Log, "[remote] done\n")
	return "ok", nil
}

// runHook runs the pre-packing database hot-backup command (M3 D26-D29). sh -c preserves redirect and
// quoting semantics (cron write-back is precedent, the agent is a trusted control plane anyway); an empty command returns fast.
// Non-zero exit/timeout returns an error and the caller short-circuits this task (D28: an inconsistent snapshot is worse than none).
func (p *BackupProvider) runHook(task *backupTask, command string) error {
	if command == "" {
		return nil
	}
	fmt.Fprintf(task.Log, "[hook] %s\n", command)
	ctx, cancel := context.WithTimeout(context.Background(), backupHookTimeout)
	defer cancel()

	cmd := hookCmd(command)
	out := &bytes.Buffer{}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pre-hook start: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		killHookGroup(cmd) // kill the whole group: CommandContext only kills sh, the dump grandchild would become an orphan
		<-done
		return fmt.Errorf("pre-hook timed out after %s", backupHookTimeout)
	}
	if summary := strings.TrimSpace(out.String()); summary != "" {
		if len(summary) > 2048 {
			summary = summary[:2048] + "…"
		}
		fmt.Fprintf(task.Log, "[hook] %s\n", summary)
	}
	if err != nil {
		detail := strings.TrimSpace(out.String())
		if len(detail) > 512 {
			detail = detail[:512]
		}
		if detail != "" {
			return fmt.Errorf("pre-hook failed: %v: %s", err, detail)
		}
		return fmt.Errorf("pre-hook failed: %v", err)
	}
	return nil
}

// SyncRemote manual re-push: pushes an existing local backup file to the remote (M2 D24). Runs synchronously,
// a single-file copy fits in the RPC timeout window; idempotent (rclone skips already-present same-size files).
func (p *BackupProvider) SyncRemote(params map[string]interface{}) (interface{}, error) {
	dir := paramString(params, "dir")
	if !filepath.IsAbs(filepath.Clean(dir)) {
		return nil, fmt.Errorf("dir must be absolute: %q", dir)
	}
	name := paramString(params, "name")
	if !backupFileNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid backup file name: %q", name)
	}
	remoteDest := paramString(params, "remoteDest")
	if !backupRemoteDestRe.MatchString(remoteDest) {
		return nil, fmt.Errorf("invalid remoteDest: %q", remoteDest)
	}
	local := filepath.Join(filepath.Clean(dir), name)
	if info, err := os.Stat(local); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("backup file not found: %s", name)
	}
	task := &backupTask{Log: &cappedBuffer{limit: backupLogLimit}}
	if _, err := p.pushRemote(task, local, remoteDest); err != nil {
		return nil, err
	}
	return map[string]interface{}{"synced": true}, nil
}

// RcloneAvailable execution prerequisite for offsite push (capability metadata awareness, M2 D23)
func RcloneAvailable() bool {
	_, err := exec.LookPath("rclone")
	return err == nil
}

// DeleteFile deletes the specified backup file inside the directory
func (p *BackupProvider) DeleteFile(dir, name string) (map[string]interface{}, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("dir must be absolute: %q", dir)
	}
	if !backupFileNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid backup file name: %q", name)
	}
	// name is anchored by backupFileNameRe (no separators), so after Join it always stays inside dir
	path := filepath.Join(dir, name)
	if err := os.Remove(path); err != nil {
		return nil, fmt.Errorf("remove %s: %w", name, err)
	}
	return map[string]interface{}{"deleted": name}, nil
}

// ============ restore ============

// RunRestore validates params then asynchronously unpacks the backup file into a separate directory (M1.5, see backup-design.md D9/D11).
// destDir must not exist or be an empty directory — restore never overwrites existing data; moving back into place is an explicit user action.
func (p *BackupProvider) RunRestore(params map[string]interface{}) (interface{}, error) {
	dir := paramString(params, "dir")
	name := paramString(params, "name")
	destDir := filepath.Clean(paramString(params, "destDir"))
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("dir must be absolute: %q", dir)
	}
	if !backupFileNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid backup file name: %q", name)
	}
	if !filepath.IsAbs(destDir) || destDir == string(filepath.Separator) {
		return nil, fmt.Errorf("destDir must be an absolute path other than /")
	}
	archive := filepath.Join(dir, name)
	info, err := os.Stat(archive)
	if err != nil {
		return nil, fmt.Errorf("backup file not found: %s", name)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("backup file is not a regular file")
	}
	if entries, err := os.ReadDir(destDir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("destDir %s exists and is not empty; restore must target an empty directory", destDir)
	}

	// restore and backup lock by name separately (same name prefix); semantics do not affect each other
	lock, ok := p.nameLock("restore:" + name)
	if !ok {
		return nil, fmt.Errorf("restore %s busy", name)
	}
	select {
	case p.sem <- struct{}{}:
	default:
		lock.Unlock()
		return nil, fmt.Errorf("too many concurrent backup tasks")
	}

	task := &backupTask{
		ID:        p.newID(),
		Action:    "restore",
		Name:      name,
		Status:    backupTaskRunning,
		Log:       &cappedBuffer{limit: backupLogLimit},
		StartedAt: p.now(),
	}
	p.mu.Lock()
	p.tasks[task.ID] = task
	p.pruneTasksLocked()
	p.mu.Unlock()

	go func() {
		defer func() { <-p.sem }()
		defer lock.Unlock()

		err := p.unpack(task, dir, name, destDir)
		// terminal-status fields are updated under the lock: GetTask polling reads them concurrently
		p.mu.Lock()
		task.Size = info.Size()
		task.FinishedAt = p.now()
		task.File = name
		if err != nil {
			task.Status = backupTaskFailed
			task.Error = err.Error()
			fmt.Fprintf(task.Log, "\n[error] %v\n", err)
		} else {
			task.Status = backupTaskSuccess
		}
		p.mu.Unlock()
	}()

	return map[string]interface{}{"taskId": task.ID, "status": "started"}, nil
}

// unpack unpacks {dir}/{name} into destDir. Zip Slip protection: an entry's target must still be
// inside destDir; only directories/regular files/symlinks are handled, other types skipped; one entry's failure does not abort.
func (p *BackupProvider) unpack(task *backupTask, dir, name, destDir string) error {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	destClean := filepath.Clean(destDir)
	if err := os.MkdirAll(destClean, 0o700); err != nil {
		return fmt.Errorf("create dest dir: %w", err)
	}
	fmt.Fprintf(task.Log, "[restore] %s → %s\n", name, destClean)

	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		target := filepath.Join(destClean, hdr.Name)
		if target != destClean && !strings.HasPrefix(target, destClean+string(filepath.Separator)) {
			fmt.Fprintf(task.Log, "[warn] skip unsafe entry %q (outside destDir)\n", hdr.Name)
			continue
		}
		if err := p.unpackEntry(tr, hdr, target, destClean); err != nil {
			fmt.Fprintf(task.Log, "[warn] entry %q: %v\n", hdr.Name, err)
			continue
		}
		count++
	}
	fmt.Fprintf(task.Log, "[restore] done: %d entries\n", count)
	return nil
}

// unpackEntry writes a single tar entry
func (p *BackupProvider) unpackEntry(tr *tar.Reader, hdr *tar.Header, target, destClean string) error {
	switch hdr.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(target, os.FileMode(hdr.Mode)&0o777)
	case tar.TypeReg:
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(hdr.Mode)&0o777)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	case tar.TypeSymlink:
		// a symlink target must resolve back inside destDir (absolute paths and .. escapes rejected),
		// otherwise later entries writing through the link as parent path would place files outside the restore directory (CWE-59).
		if filepath.IsAbs(hdr.Linkname) {
			return fmt.Errorf("refuse absolute symlink %q", hdr.Linkname)
		}
		resolved := filepath.Clean(filepath.Join(filepath.Dir(target), hdr.Linkname))
		if resolved != destClean && !strings.HasPrefix(resolved, destClean+string(filepath.Separator)) {
			return fmt.Errorf("refuse symlink %q escaping destDir", hdr.Linkname)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		_ = os.Remove(target) // backstop for a duplicate link inside an empty directory (theoretically unreachable)
		return os.Symlink(hdr.Linkname, target)
	default:
		return fmt.Errorf("unsupported entry type %q, skipped", string(rune(hdr.Typeflag)))
	}
}

// ============ chunked read (download channel) ============

// ReadChunk reads one byte chunk of the backup file and base64-encodes it for the server to stream-forward for download.
// Per-chunk cap backupReadChunkLimit; offset beyond the file length returns eof=true with empty data.
func (p *BackupProvider) ReadChunk(params map[string]interface{}) (interface{}, error) {
	dir := paramString(params, "dir")
	name := paramString(params, "name")
	offset := int64(paramFloat(params, "offset"))
	length := int64(paramFloat(params, "length"))
	if !filepath.IsAbs(filepath.Clean(dir)) {
		return nil, fmt.Errorf("dir must be absolute: %q", dir)
	}
	if !backupFileNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid backup file name: %q", name)
	}
	if length <= 0 || length > backupReadChunkLimit {
		length = backupReadChunkLimit
	}
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, fmt.Errorf("open backup file: %w", err)
	}
	defer f.Close()
	info, err := fileStat(f)
	if err != nil {
		return nil, fmt.Errorf("stat backup file: %w", err)
	}
	total := info.Size()
	if offset >= total {
		return map[string]interface{}{"data": "", "size": total, "eof": true}, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek: %w", err)
	}
	if remaining := total - offset; length > remaining {
		length = remaining
	}
	buf := make([]byte, length)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, fmt.Errorf("read: %w", err)
	}
	return map[string]interface{}{
		"data": base64.StdEncoding.EncodeToString(buf[:n]),
		"size": total,
		"eof":  offset+int64(n) >= total,
	}, nil
}

// ============ packing ============

// pack packs sources one by one into {destDir}/{name}-{timestamp}.tar.gz, then prunes old archives per retention.
// Returns the file name and size; on error it best-effort deletes the half-written artifact.
func (p *BackupProvider) pack(task *backupTask, name string, sources []string, destDir string, retention int) (string, int64, error) {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", 0, fmt.Errorf("create dest dir: %w", err)
	}
	fileName := fmt.Sprintf("%s-%s.tar.gz", name, p.now().Format(backupTimeFormat))
	outPath := filepath.Join(destDir, fileName)
	if _, err := os.Stat(outPath); err == nil {
		return "", 0, fmt.Errorf("backup file already exists: %s", fileName)
	}

	fmt.Fprintf(task.Log, "[backup] %s → %s (%d sources)\n", name, destDir, len(sources))
	f, err := os.Create(outPath)
	if err != nil {
		return "", 0, fmt.Errorf("create file: %w", err)
	}
	if _, packErr := writeArchive(task, f, sources); packErr != nil {
		f.Close()
		os.Remove(outPath) // keep no half-written artifact
		return "", 0, packErr
	}
	info, err := fileStat(f)
	if err != nil {
		f.Close()
		os.Remove(outPath)
		return "", 0, fmt.Errorf("stat file: %w", err)
	}
	if err := fileClose(f); err != nil {
		os.Remove(outPath)
		return "", 0, fmt.Errorf("close file: %w", err)
	}
	size := info.Size()
	fmt.Fprintf(task.Log, "[backup] done: %s (%d bytes)\n", fileName, size)

	if retention > 0 {
		p.pruneOldBackups(task, destDir, name, retention)
	}
	return fileName, size, nil
}

// writeArchive writes all sources into w. Each source uses its basename as the top-level directory,
// avoiding multiple sources overwriting each other; symlinks are recorded as links, not followed; one source's failure skips and continues.
// Returns the total number of written entries.
func writeArchive(task *backupTask, w io.Writer, sources []string) (int, error) {
	gz := gzip.NewWriter(w)
	gz.Name = "backup"
	tw := tar.NewWriter(gz)

	written := 0
	for _, src := range sources {
		n, err := addSource(tw, task.Log, src)
		if err != nil {
			fmt.Fprintf(task.Log, "[warn] skip %s: %v\n", src, err)
			continue
		}
		written += n
		fmt.Fprintf(task.Log, "[backup] %s: %d entries\n", src, n)
	}
	if written == 0 {
		tw.Close()
		gz.Close()
		return 0, fmt.Errorf("no source could be archived")
	}
	if err := tw.Close(); err != nil {
		gz.Close()
		return written, fmt.Errorf("finalize tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return written, fmt.Errorf("finalize gzip: %w", err)
	}
	return written, nil
}

// addSource recursively writes one source path into the tar, returning the number of written entries
func addSource(tw *tar.Writer, log io.Writer, src string) (int, error) {
	src = filepath.Clean(src)
	if !filepath.IsAbs(src) {
		return 0, fmt.Errorf("source must be absolute")
	}
	if _, err := os.Lstat(src); err != nil { // Lstat: do not follow the top-level symlink
		return 0, err
	}
	top := filepath.Base(src)
	count := 0

	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if path == src {
				return err // abort only on root failure, children failures are skipped
			}
			fmt.Fprintf(log, "[warn] %s: %v\n", path, err)
			return nil
		}
		// Walk starts from the src root, path is always inside the src tree, Rel cannot fail
		rel, _ := filepath.Rel(src, path)
		name := top
		if rel != "." {
			name = filepath.ToSlash(filepath.Join(top, rel))
		}
		// special types like sockets are unsupported by FileInfoHeader: log a warn and skip, do not abort packing
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			fmt.Fprintf(log, "[warn] header %s: %v\n", path, err)
			return nil
		}
		hdr.Name = name
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := osReadlink(path)
			if err != nil {
				return nil
			}
			hdr.Linkname = link
			hdr.Typeflag = tar.TypeSymlink
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(path)
			if err != nil {
				fmt.Fprintf(log, "[warn] open %s: %v\n", path, err)
				return nil
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return err
			}
		}
		count++
		return nil
	})
	return count, err
}

// pruneOldBackups keeps the newest retention {name}-*.tar.gz by mtime, deletes older ones
func (p *BackupProvider) pruneOldBackups(task *backupTask, destDir, name string, retention int) {
	matches, err := filepath.Glob(filepath.Join(destDir, name+"-*.tar.gz"))
	if err != nil || len(matches) <= retention {
		return
	}
	sort.Slice(matches, func(i, j int) bool {
		li, _ := os.Stat(matches[i])
		lj, _ := os.Stat(matches[j])
		if li == nil || lj == nil {
			return matches[i] < matches[j]
		}
		return li.ModTime().After(lj.ModTime())
	})
	for _, old := range matches[retention:] {
		if err := os.Remove(old); err != nil {
			fmt.Fprintf(task.Log, "[warn] prune %s: %v\n", filepath.Base(old), err)
			continue
		}
		fmt.Fprintf(task.Log, "[backup] pruned old: %s\n", filepath.Base(old))
	}
}

// ============ helpers ============

// backupSources parses and validates the sources array
func backupSources(params map[string]interface{}) ([]string, error) {
	raw, _ := params["sources"].([]interface{})
	if len(raw) == 0 {
		return nil, fmt.Errorf("sources required")
	}
	var out []string
	for _, v := range raw {
		s, _ := v.(string)
		s = filepath.Clean(s)
		if !filepath.IsAbs(s) {
			return nil, fmt.Errorf("source must be absolute: %q", v)
		}
		out = append(out, s)
	}
	return out, nil
}

func paramFloat(params map[string]interface{}, key string) float64 {
	v, _ := params[key].(float64)
	return v
}

func (p *BackupProvider) nameLock(name string) (*sync.Mutex, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.locks == nil {
		p.locks = make(map[string]*sync.Mutex)
	}
	lock, ok := p.locks[name]
	if !ok {
		lock = &sync.Mutex{}
		p.locks[name] = lock
	}
	if !lock.TryLock() {
		return nil, false
	}
	return lock, true
}

// pruneTasksLocked prunes the oldest finished tasks; the caller must hold p.mu
func (p *BackupProvider) pruneTasksLocked() {
	const keep = 50
	if len(p.tasks) <= keep {
		return
	}
	var finished []*backupTask
	for _, t := range p.tasks {
		if t.Status != backupTaskRunning {
			finished = append(finished, t)
		}
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].FinishedAt.Before(finished[j].FinishedAt)
	})
	for i := 0; i < len(finished) && len(p.tasks) > keep; i++ {
		delete(p.tasks, finished[i].ID)
	}
}
