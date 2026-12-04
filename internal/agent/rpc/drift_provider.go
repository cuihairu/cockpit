package rpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Drift detection (see docs/guide/drift-design.md):
// baseline = the content of the last successful write from the cockpit panel (hooked on the write path via Record);
// checks read the disk live and compare sha256. Stored as local JSON on the agent; the server just forwards, no DB.

// baseline file default path (overridden by COCKPIT_DRIFT_BASELINE)
const driftBaselineDefaultPath = "/var/lib/cockpit/drift-baseline.json"

// drift check per-command timeout (only one external call, crontab -l)
const driftCmdTimeout = 10 * time.Second

// Record content storage cap: beyond it only the hash is stored (diff reports "baseline too large, no content"), the baseline file does not bloat
const driftBaselineContentMax = 256 << 10

// drift.diff per-side content cap (rejected beyond it, avoiding huge RPC payloads and runaway frontend rendering)
const driftDiffMaxBytes = 256 << 10

// drift.diff name length cap (validated by the same rule on server, defense on both ends)
const driftMaxNameLen = 128

// BaselineEntry one baseline entry; Content is the verbatim content at write time (for the diff view; omitempty
// for compatibility with old baselines — old records have no content, drift.diff errors explicitly and guides re-saving)
type BaselineEntry struct {
	SHA256    string `json:"sha256"`
	UpdatedAt int64  `json:"updated_at"`
	Content   string `json:"content,omitempty"`
}

// baselineFile baseline file structure
type baselineFile struct {
	Version int                      `json:"version"`
	Entries map[string]BaselineEntry `json:"entries"`
}

// BaselineRecorder write-path hook interface: Record after a provider write succeeds, Forget after a
// delete succeeds. Implementations must be concurrency-safe and **must never make the business write path fail** (swallow errors internally and log).
type BaselineRecorder interface {
	Record(kind, name string, content []byte)
	Forget(kind, name string)
}

// DriftBaseline baseline store: mutex + atomic replacement via temp-file rename
type DriftBaseline struct {
	mu   sync.Mutex
	path string
}

// NewDriftBaseline uses the default path when path is empty (including env override)
func NewDriftBaseline(path string) *DriftBaseline {
	if path == "" {
		path = os.Getenv("COCKPIT_DRIFT_BASELINE")
		if path == "" {
			path = driftBaselineDefaultPath
		}
	}
	return &DriftBaseline{path: path}
}

// Record records/updates an entry; failure only logs (a successful write path must not be dragged down by baseline failure).
// Content is stored along with the hash (for the diff view, M3/D19); beyond the cap only the hash is stored.
func (b *DriftBaseline) Record(kind, name string, content []byte) {
	sum := sha256.Sum256(content)
	entry := BaselineEntry{
		SHA256:    hex.EncodeToString(sum[:]),
		UpdatedAt: time.Now().Unix(),
	}
	if len(content) <= driftBaselineContentMax {
		entry.Content = string(content)
	}
	if err := b.update(kind+"/"+name, entry); err != nil {
		log.Printf("drift baseline record %s/%s: %v", kind, name, err)
	}
}

// Forget deletes an entry; a missing entry is normal (idempotent)
func (b *DriftBaseline) Forget(kind, name string) {
	if err := b.update(kind+"/"+name, BaselineEntry{}, true); err != nil {
		log.Printf("drift baseline forget %s/%s: %v", kind, name, err)
	}
}

// snapshot copies all current entries
func (b *DriftBaseline) snapshot() map[string]BaselineEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	f, err := b.load()
	if err != nil {
		return map[string]BaselineEntry{}
	}
	out := make(map[string]BaselineEntry, len(f.Entries))
	for k, v := range f.Entries {
		out[k] = v
	}
	return out
}

func (b *DriftBaseline) update(key string, entry BaselineEntry, remove ...bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	f, err := b.load()
	if err != nil {
		f = baselineFile{Version: 1, Entries: map[string]BaselineEntry{}}
	}
	if len(remove) > 0 && remove[0] {
		delete(f.Entries, key)
	} else {
		f.Entries[key] = entry
	}
	return b.save(f)
}

func (b *DriftBaseline) load() (baselineFile, error) {
	raw, err := os.ReadFile(b.path)
	if err != nil {
		return baselineFile{}, err
	}
	var f baselineFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return baselineFile{}, fmt.Errorf("parse baseline: %w", err)
	}
	if f.Entries == nil {
		f.Entries = map[string]BaselineEntry{}
	}
	return f, nil
}

// save atomic write: ensure dir exists → temp file → rename (D3)
func (b *DriftBaseline) save(f baselineFile) error {
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return fmt.Errorf("create baseline dir: %w", err)
	}
	raw, _ := json.Marshal(f) // pure scalar struct, Marshal cannot fail
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write baseline temp: %w", err)
	}
	if err := os.Rename(tmp, b.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename baseline: %w", err)
	}
	return nil
}

// DriftConfig DriftProvider configuration (zero-value fields fall back to env / defaults)
type DriftConfig struct {
	ConfDir    string    // nginx snippet directory, default /etc/nginx/conf.d
	DynamicDir string    // traefik dynamic directory, default /etc/traefik/dynamic
	StacksDir  string    // stacks root directory, default /var/lib/cockpit/stacks
	CronRun    Commander // the cron segment is checked only when non-nil
}

// DriftProvider drift.check: enumerates current objects per kind and compares against the baseline into a four-state list
type DriftProvider struct {
	baseline   *DriftBaseline
	confDir    string
	dynamicDir string
	stacksDir  string
	cronRun    Commander
}

func NewDriftProvider(baseline *DriftBaseline, cfg DriftConfig) *DriftProvider {
	if cfg.ConfDir == "" {
		if v := os.Getenv("COCKPIT_NGINX_CONF_DIR"); v != "" {
			cfg.ConfDir = v
		} else {
			cfg.ConfDir = "/etc/nginx/conf.d"
		}
	}
	if cfg.DynamicDir == "" {
		if v := os.Getenv("COCKPIT_TRAEFIK_DIR"); v != "" {
			cfg.DynamicDir = v
		} else {
			cfg.DynamicDir = traefikDynamicDirDefault
		}
	}
	if cfg.StacksDir == "" {
		if v := os.Getenv("COCKPIT_STACKS_DIR"); v != "" {
			cfg.StacksDir = v
		} else {
			cfg.StacksDir = "/var/lib/cockpit/stacks"
		}
	}
	return &DriftProvider{
		baseline:   baseline,
		confDir:    cfg.ConfDir,
		dynamicDir: cfg.DynamicDir,
		stacksDir:  cfg.StacksDir,
		cronRun:    cfg.CronRun,
	}
}

func (p *DriftProvider) Type() string { return "drift" }

// SetCronRunner enables the cron segment check (called by providers.go when the crontab command is available;
// the default Commander is the package's exec implementation, so it is injected via this method rather than cfg)
func (p *DriftProvider) SetCronRunner() { p.cronRun = defaultCommander }

func (p *DriftProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "check":
		return p.Check()
	case "diff":
		return p.Diff(paramString(params, "kind"), paramString(params, "name"))
	case "record":
		return p.RecordCurrent(paramString(params, "kind"), paramString(params, "name"))
	default:
		return nil, fmt.Errorf("unknown action %q", action)
	}
}

// driftItem a single check result (status has four states, see design D5; read failure is error)
type driftItem struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	BaselineSHA string `json:"baseline_sha"`
	CurrentSHA  string `json:"current_sha"`
}

// Check full check: nginx snippet files / traefik dynamic snippets / cron cockpit segment /
// stack compose+.env. The check is read-only; any kind failing does not affect the others (that kind reports error entries).
func (p *DriftProvider) Check() (interface{}, error) {
	items := make([]driftItem, 0, 8)
	seen := map[string]bool{} // baseline keys already enumerated (used to backfill missing)

	// nginx: hash the snippet file's raw bytes — a corrupted meta comment is drift too (D6)
	matches, _ := filepath.Glob(filepath.Join(p.confDir, "cockpit-site-*.conf"))
	for _, m := range matches {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(m), "cockpit-site-"), ".conf")
		content, err := os.ReadFile(m)
		if err != nil {
			items = append(items, driftItem{Kind: "nginx", Name: name, Status: "error"})
			continue
		}
		items = append(items, p.compare("nginx", name, content, seen))
	}

	// traefik: hash dynamic-directory snippet raw bytes, same semantics as nginx (M2 D15)
	tfMatches, _ := filepath.Glob(filepath.Join(p.dynamicDir, "cockpit-site-*.yml"))
	for _, m := range tfMatches {
		base := filepath.Base(m)
		if traefikFileRe.FindStringSubmatch(base) == nil {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(base, "cockpit-site-"), ".yml")
		content, err := os.ReadFile(m)
		if err != nil {
			items = append(items, driftItem{Kind: "traefik", Name: name, Status: "error"})
			continue
		}
		items = append(items, p.compare("traefik", name, content, seen))
	}

	// cron: marshal hash of the cockpit job list; external entries are out of detection scope (D2)
	if p.cronRun != nil {
		content, err := p.readCrontab()
		if err != nil {
			items = append(items, driftItem{Kind: "cron", Name: "cockpit", Status: "error"})
		} else {
			_, jobs, _ := splitCockpit(content)
			encoded, _ := json.Marshal(jobs)
			items = append(items, p.compare("cron", "cockpit", encoded, seen))
		}
	}

	// stack: check compose.yml and .env per directory (absence is normal, no entry produced)
	if entries, err := os.ReadDir(p.stacksDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || e.Name() == stackReservedDir {
				continue
			}
			for _, f := range []string{"compose.yml", ".env"} {
				content, err := os.ReadFile(filepath.Join(p.stacksDir, e.Name(), f))
				if err != nil {
					continue
				}
				items = append(items, p.compare("stack", e.Name()+"/"+f, content, seen))
			}
		}
	}

	// backfill missing in reverse: present in the baseline but not enumerated this round (file manually deleted)
	for key, entry := range p.baseline.snapshot() {
		if seen[key] {
			continue
		}
		kind, name, ok := strings.Cut(key, "/")
		if !ok || (kind != "nginx" && kind != "traefik" && kind != "stack") {
			continue // the single cron entry has no missing state (drifted covers the all-deleted scenario)
		}
		items = append(items, driftItem{
			Kind: kind, Name: name, Status: "missing", BaselineSHA: entry.SHA256,
		})
	}

	return map[string]interface{}{
		"items":      items,
		"checked_at": time.Now().Unix(),
	}, nil
}

// compare compares a single object: registers the baseline key in seen, returns a status item
func (p *DriftProvider) compare(kind, name string, current []byte, seen map[string]bool) driftItem {
	sum := sha256.Sum256(current)
	item := driftItem{Kind: kind, Name: name, CurrentSHA: hex.EncodeToString(sum[:])}

	entry, has := p.baseline.snapshot()[kind+"/"+name]
	if !has {
		// cron never managed any job via the panel (empty segment and no baseline) produces no noise entry
		if kind == "cron" && string(current) == "[]" {
			return driftItem{Kind: kind, Name: name, Status: "none"}
		}
		item.Status = "no_baseline"
		return item
	}
	seen[kind+"/"+name] = true
	item.BaselineSHA = entry.SHA256
	if item.CurrentSHA == entry.SHA256 {
		item.Status = "ok"
	} else {
		item.Status = "drifted"
	}
	return item
}

// readCrontab crontab -l; no crontab is treated as empty (same semantics as CronProvider)
func (p *DriftProvider) readCrontab() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), driftCmdTimeout)
	defer cancel()
	out, stderr, err := p.cronRun(ctx, "crontab", "-l")
	if err != nil {
		if strings.Contains(strings.ToLower(commandErrSummary(stderr, err)), "no crontab for") {
			return "", nil
		}
		return "", fmt.Errorf("crontab -l: %s", commandErrSummary(stderr, err))
	}
	return string(out), nil
}

// Diff full text of both sides for one object (M3/D20): expected=baseline content, current=live disk read (taken exactly the
// same way as check/Record, guaranteeing diff agrees with the hash verdict). For cron both sides are prettified before
// returning (json.Indent, display layer only — the hash/baseline layer keeps compact marshal untouched).
func (p *DriftProvider) Diff(kind, name string) (interface{}, error) {
	if err := validDriftTarget(kind, name); err != nil {
		return nil, err
	}
	entry, has := p.baseline.snapshot()[kind+"/"+name]
	if !has {
		return nil, fmt.Errorf("no baseline for %s/%s (save it from the panel once)", kind, name)
	}
	if entry.Content == "" {
		return nil, fmt.Errorf("baseline has no content (recorded by an older version); re-save from the panel to refresh it")
	}
	expected := entry.Content
	current, err := p.currentContent(kind, name)
	if err != nil {
		return nil, err
	}
	if len(expected) > driftDiffMaxBytes {
		return nil, fmt.Errorf("baseline content too large (%d bytes, max %d)", len(expected), driftDiffMaxBytes)
	}
	if len(current) > driftDiffMaxBytes {
		return nil, fmt.Errorf("current content too large (%d bytes, max %d)", len(current), driftDiffMaxBytes)
	}
	if kind == "cron" {
		expected = driftIndentJSON(expected)
		current = []byte(driftIndentJSON(string(current)))
	}
	return map[string]interface{}{
		"expected":            expected,
		"current":             string(current),
		"baseline_updated_at": entry.UpdatedAt,
	}, nil
}

// currentContent reads current content live: nginx=snippet file raw bytes (a corrupted meta comment is visible too),
// stack=compose.yml/.env, cron=readCrontab→splitCockpit→json.Marshal (same source as
// check's hash input)
func (p *DriftProvider) currentContent(kind, name string) ([]byte, error) {
	switch kind {
	case "nginx":
		return os.ReadFile(filepath.Join(p.confDir, "cockpit-site-"+name+".conf"))
	case "traefik":
		return os.ReadFile(filepath.Join(p.dynamicDir, "cockpit-site-"+name+".yml"))
	case "stack":
		dirName, fileName, _ := strings.Cut(name, "/")
		return os.ReadFile(filepath.Join(p.stacksDir, dirName, fileName))
	case "cron":
		content, err := p.readCrontab()
		if err != nil {
			return nil, err
		}
		_, jobs, _ := splitCockpit(content)
		return json.Marshal(jobs)
	}
	return nil, fmt.Errorf("unknown kind %q", kind)
}

// RecordCurrent manually records the baseline "current is authoritative" (M4/D23): reads the current content live (the same
// source as check/diff), then records the content per Record semantics. In missing/error scenarios where current content
// cannot be read, it errors right here; >256KB stores only the hash per the Record rule.
func (p *DriftProvider) RecordCurrent(kind, name string) (interface{}, error) {
	if err := validDriftTarget(kind, name); err != nil {
		return nil, err
	}
	content, err := p.currentContent(kind, name)
	if err != nil {
		return nil, err
	}
	p.baseline.Record(kind, name, content)
	sum := sha256.Sum256(content)
	return map[string]interface{}{
		"recorded": true,
		"sha256":   hex.EncodeToString(sum[:]),
	}, nil
}

// validDriftTarget validates the diff target (D20): kind whitelist + name shape. The server validates with the same
// rule (defense on both ends); a stack name looks like "<dir>/compose.yml" or "<dir>/.env"; the file-name
// whitelist structurally excludes traversal (the dir segment forbids separators and . ..).
func validDriftTarget(kind, name string) error {
	switch kind {
	case "nginx", "traefik":
		if name == "" {
			return fmt.Errorf("name required")
		}
		if len(name) > driftMaxNameLen {
			return fmt.Errorf("name too long (max %d bytes)", driftMaxNameLen)
		}
		if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
			return fmt.Errorf("invalid %s site name", kind)
		}
	case "stack":
		if name == "" {
			return fmt.Errorf("name required")
		}
		if len(name) > driftMaxNameLen {
			return fmt.Errorf("name too long (max %d bytes)", driftMaxNameLen)
		}
		dirName, fileName, ok := strings.Cut(name, "/")
		if !ok || dirName == "" || dirName == "." || dirName == ".." || strings.Contains(dirName, `\`) {
			return fmt.Errorf("invalid stack name")
		}
		if fileName != "compose.yml" && fileName != ".env" {
			return fmt.Errorf("invalid stack file name")
		}
	case "cron":
		if name != "cockpit" {
			return fmt.Errorf("unknown cron object %q", name)
		}
	default:
		return fmt.Errorf("unknown kind %q", kind)
	}
	return nil
}

// driftIndentJSON display-layer prettify: on json.Indent failure (theoretically unreachable, both sides are Marshal
// output) falls back to the raw text so the diff does not fail as a whole
func driftIndentJSON(raw string) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(raw), "", "  "); err != nil {
		return raw
	}
	return buf.String()
}
