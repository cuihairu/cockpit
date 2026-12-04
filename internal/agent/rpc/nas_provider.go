package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ============ NAS Provider ============
//
// NAS storage observation (see nas-design.md): unified snapshot model, M1 linux sources = /proc/mdstat
// + zpool + vgs (pools) + df (mount capacity) + testparm/exportfs (SMB/NFS shares).
// All read-only, invoked directly via argv without a shell; a single source failing degrades on its own without
// affecting the others; when all tools are missing available=false, inspection and the frontend skip it without errors (same as smart).

const (
	// nasCmdTimeout per-command timeout
	nasCmdTimeout = 5 * time.Second
	// nasTotalTimeout overall cap for the whole RPC (same discipline as smart)
	nasTotalTimeout = 30 * time.Second
	// nasMinMountGB minimum capacity threshold for the mount table (filters runc/temporary small-volume noise)
	nasMinMountGB = 1.0
)

// command names become variables only so tests can inject them (same as smart)
var (
	nasZpoolBin    = "zpool"
	nasVgsBin      = "vgs"
	nasTestparmBin = "testparm"
	nasExportfsBin = "exportfs"
	nasDfBin       = "df"
	// nasMdstatPath software RAID status file path, swapped out by test stubs
	nasMdstatPath = "/proc/mdstat"
	// nasLookPath tool probe, swapped out by test stubs (fake paths cannot pass a real LookPath)
	nasLookPath = exec.LookPath
	// nasDetectTools tool list for capability probing (any one present counts as worth observing)
	nasDetectTools = []string{"zpool", "vgs", "btrfs", "testparm", "exportfs"}
)

// NasPool storage pool / RAID / volume group
type NasPool struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"` // mdadm | zfs | lvm | dsm
	State   string   `json:"state"`
	TotalGB float64  `json:"totalGB"`
	UsedGB  float64  `json:"usedGB"`
	Devices []string `json:"devices"`
	Detail  string   `json:"detail"`
	Host    string   `json:"host"` // originating device: empty for local observation, network NAS fills the target name (M2)
}

// NasMount local filesystem mount capacity
type NasMount struct {
	Device    string  `json:"device"`
	MountPath string  `json:"mountPath"`
	FsType    string  `json:"fsType"`
	TotalGB   float64 `json:"totalGB"`
	UsedGB    float64 `json:"usedGB"`
	Host      string  `json:"host"`
}

// NasShare SMB / NFS share exports
type NasShare struct {
	Protocol string `json:"protocol"` // smb | nfs
	Name     string `json:"name"`
	Path     string `json:"path"`
	Comment  string `json:"comment"`
	Hosts    string `json:"hosts"`
	Host     string `json:"host"`
}

// NasSnapshot unified snapshot (every provider -- M2's dsm/truenas/omv -- maps onto this structure)
type NasSnapshot struct {
	Available bool       `json:"available"`
	Source    string     `json:"source"`
	Pools     []NasPool  `json:"pools"`
	Mounts    []NasMount `json:"mounts"`
	Shares    []NasShare `json:"shares"`
}

// NasProvider NAS storage observation Provider
type NasProvider struct {
	run Commander
	// readFile file reader (/proc/mdstat, /etc/exports fallback), for test injection
	readFile func(path string) ([]byte, error)
	// mu protects targets: server-side vault entries can hot-update within the snapshot concurrency window
	// (vault-design.md V6: nas.set_targets RPC / registration response bootstrap)
	mu      sync.Mutex
	targets []NasTarget
}

func NewNasProvider(run Commander) *NasProvider {
	if run == nil {
		run = defaultCommander
	}
	return &NasProvider{run: run, readFile: os.ReadFile, targets: parseNasTargets(os.Getenv(nasTargetsEnv))}
}

// NewNasProviderWithTargets builds with the given targets (registration-response bootstrap path: the agent side
// registers the nas provider even without env targets, credentials are delivered by the server vault)
func NewNasProviderWithTargets(run Commander, ts []NasTarget) *NasProvider {
	p := NewNasProvider(run)
	p.targets = ts
	return p
}

func (p *NasProvider) Type() string { return "nas" }

// currentTargets snapshots the target list under the lock.
func (p *NasProvider) currentTargets() []NasTarget {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.targets
}

// SetTargets replaces the whole target list (vault is the first source, overriding the env bootstrap values).
func (p *NasProvider) SetTargets(ts []NasTarget) {
	p.mu.Lock()
	p.targets = ts
	p.mu.Unlock()
	log.Printf("nas: %d vault targets applied", len(ts))
}

func (p *NasProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "status":
		return p.Snapshot()
	case "set_targets":
		return nil, p.setTargetsFromParams(params)
	}
	return nil, fmt.Errorf("unknown nas action: %s", action)
}

// setTargetsFromParams handles the nas.set_targets RPC: the targets array reuses the env JSON
// same-shaped parsing (including validation and degradation logging).
func (p *NasProvider) setTargetsFromParams(params map[string]interface{}) error {
	raw, ok := params["targets"]
	if !ok {
		return fmt.Errorf("targets required")
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("encode targets: %w", err)
	}
	p.SetTargets(ParseNasTargetsJSON(string(b)))
	return nil
}

// DetectNas probes whether NAS observation is worthwhile: mdstat exists (software RAID may exist), any storage
// tool available, or network NAS targets configured (jump-host mode -- Windows/macOS can still observe
// network NAS via COCKPIT_NAS_TARGETS without local storage tools, nas-design.md D4)
func DetectNas() bool {
	if len(parseNasTargets(os.Getenv(nasTargetsEnv))) > 0 {
		return true
	}
	if _, err := os.Stat(nasMdstatPath); err == nil {
		return true
	}
	for _, tool := range nasDetectTools {
		if _, err := nasLookPath(tool); err == nil {
			return true
		}
	}
	return false
}

// Snapshot full snapshot: each source degrades independently, one source failing does not drag down the whole;
// local sources + M2 network targets are merged, Source comma-joins the participating sources (e.g. linux,dsm)
func (p *NasProvider) Snapshot() (interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nasTotalTimeout)
	defer cancel()

	snap := NasSnapshot{Source: "linux"}
	sources := []string{"linux"}
	snap.Pools = append(p.poolsFromMdstat(), p.poolsFromZfs(ctx)...)
	snap.Pools = append(snap.Pools, p.poolsFromLvm(ctx)...)
	snap.Mounts = p.mountsFromDf(ctx)
	snap.Shares = append(p.sharesFromSmb(ctx), p.sharesFromNfs(ctx)...)

	p.snapshotFromTargets(ctx, &snap, &sources)
	snap.Source = strings.Join(sources, ",")

	snap.Available = len(snap.Pools) > 0 || len(snap.Mounts) > 0 || len(snap.Shares) > 0
	return map[string]interface{}{
		"available": snap.Available,
		"source":    snap.Source,
		"pools":     poolsToMaps(snap.Pools),
		"mounts":    mountsToMaps(snap.Mounts),
		"shares":    sharesToMaps(snap.Shares),
	}, nil
}

// ============ mdadm (/proc/mdstat) ============

var (
	// mdDevLineRe md device line: md0 : active raid1 sda1[0] sdb1[2](F)
	mdDevLineRe = regexp.MustCompile(`^(\S+)\s*:\s*(\S+)\s*(.*)$`)
	// mdDevRe member disk: sda1[0] or sdb1[2](F)
	mdDevRe = regexp.MustCompile(`^(\S+?)\[\d+\](\(F\))?$`)
	// mdProgressRe sync progress line (resync/recovery/check)
	mdProgressRe = regexp.MustCompile(`\b(resync|recovery|check|reshape)\b\s*=`)
	// mdBlocksRe capacity line: 102396k blocks super 1.2 [2/1] [U_]
	mdBlocksRe = regexp.MustCompile(`(\d+)([kKmMgG]?) blocks`)
)

// poolsFromMdstat parses /proc/mdstat; returns empty when the file does not exist or there is no md device
func (p *NasProvider) poolsFromMdstat() []NasPool {
	raw, err := p.readFile(nasMdstatPath)
	if err != nil {
		return nil
	}
	var pools []NasPool
	var cur *NasPool
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimLeft(line, " \t")
		if line == "" || strings.HasPrefix(line, "Personalities") || strings.HasPrefix(line, "unused devices") {
			continue
		}
		if m := mdDevLineRe.FindStringSubmatch(line); m != nil && !strings.Contains(line, "blocks") {
			// new md device line
			if cur != nil {
				pools = append(pools, *cur)
			}
			state := "healthy"
			if m[2] == "inactive" {
				state = "failed"
			}
			cur = &NasPool{Name: m[1], Kind: "mdadm", State: state, Detail: m[2]}
			// member disk parsing: (F) marks a failed disk -> degraded
			hasFailed := false
			for _, tok := range strings.Fields(m[3]) {
				if dm := mdDevRe.FindStringSubmatch(tok); dm != nil {
					cur.Devices = append(cur.Devices, dm[1])
					if dm[2] != "" {
						hasFailed = true
					}
				}
			}
			if hasFailed {
				cur.State = "degraded"
			}
			continue
		}
		if cur == nil {
			continue
		}
		// capacity line: take the blocks number (unit is mostly k)
		if m := mdBlocksRe.FindStringSubmatch(line); m != nil && cur.TotalGB == 0 {
			n, _ := strconv.ParseFloat(m[1], 64)
			cur.TotalGB = nasKBtoGB(n, m[2])
		}
		// bitmap line [U_] missing U -> degraded (no failed-disk marker but a member slot is empty)
		if strings.Contains(line, "[") && strings.Contains(line, "U") && strings.Contains(line, "_") {
			cur.State = "degraded"
		}
		// progress line -> resync
		if mdProgressRe.MatchString(line) {
			cur.State = "resync"
			cur.Detail = strings.TrimSpace(line)
		}
	}
	if cur != nil {
		pools = append(pools, *cur)
	}
	return pools
}

// ============ ZFS ============

// poolsFromZfs zpool list -H -p -o name,size,alloc,health; skipped when no zpool
func (p *NasProvider) poolsFromZfs(ctx context.Context) []NasPool {
	if _, err := nasLookPath(nasZpoolBin); err != nil {
		return nil
	}
	ctx2, cancel := context.WithTimeout(ctx, nasCmdTimeout)
	defer cancel()
	out, stderr, err := p.run(ctx2, nasZpoolBin, "list", "-H", "-p", "-o", "name,size,alloc,health")
	if err != nil {
		return nil // zpool exists but is unusable (permissions/no pools), silent degradation
	}
	_ = stderr
	var pools []NasPool
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 {
			continue
		}
		size, _ := strconv.ParseFloat(fields[1], 64)
		alloc, _ := strconv.ParseFloat(fields[2], 64)
		state := strings.ToLower(fields[3])
		if state == "online" {
			state = "healthy"
		}
		pools = append(pools, NasPool{
			Name: fields[0], Kind: "zfs", State: state,
			TotalGB: nasBytesToGB(size), UsedGB: nasBytesToGB(alloc),
			Detail: fields[3],
		})
	}
	return pools
}

// ============ LVM ============

// poolsFromLvm vgs volume-group capacity; skipped when no vgs
func (p *NasProvider) poolsFromLvm(ctx context.Context) []NasPool {
	if _, err := nasLookPath(nasVgsBin); err != nil {
		return nil
	}
	ctx2, cancel := context.WithTimeout(ctx, nasCmdTimeout)
	defer cancel()
	out, _, err := p.run(ctx2, nasVgsBin, "--noheadings", "--units", "b", "--nosuffix",
		"-o", "vg_name,vg_size,vg_free")
	if err != nil {
		return nil
	}
	var pools []NasPool
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 3 {
			continue
		}
		size, _ := strconv.ParseFloat(fields[1], 64)
		free, _ := strconv.ParseFloat(fields[2], 64)
		pools = append(pools, NasPool{
			Name: fields[0], Kind: "lvm", State: "unknown",
			TotalGB: nasBytesToGB(size), UsedGB: nasBytesToGB(size - free),
		})
	}
	return pools
}

// ============ df mount capacity ============

// mountsFromDf df -k -P: excludes pseudo and remote FS (source not starting with / or the // remote prefix)
// and volumes <1GB; dedupes on (device, capacity) to avoid bind-mount noise
func (p *NasProvider) mountsFromDf(ctx context.Context) []NasMount {
	ctx2, cancel := context.WithTimeout(ctx, nasCmdTimeout)
	defer cancel()
	out, _, err := p.run(ctx2, nasDfBin, "-k", "-P")
	if err != nil {
		return nil
	}
	var mounts []NasMount
	seen := map[string]bool{}
	for i, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || i == 0 && strings.HasPrefix(line, "Filesystem") {
			continue
		}
		// POSIX df -P has a fixed 6 columns (aligned with multiple spaces), Fields splits on any whitespace
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		device := fields[0]
		if !strings.HasPrefix(device, "/") || strings.HasPrefix(device, "//") {
			continue
		}
		totalKB, _ := strconv.ParseFloat(fields[1], 64)
		usedKB, _ := strconv.ParseFloat(fields[2], 64)
		totalGB := nasKBtoGB(totalKB, "k")
		if totalGB < nasMinMountGB {
			continue
		}
		key := device + "|" + strconv.FormatFloat(totalGB, 'f', 1, 64)
		if seen[key] {
			continue
		}
		seen[key] = true
		mounts = append(mounts, NasMount{
			Device:    device,
			MountPath: strings.TrimSpace(fields[5]),
			TotalGB:   totalGB,
			UsedGB:    nasKBtoGB(usedKB, "k"),
		})
	}
	return mounts
}

// ============ SMB / NFS shares ============

// sharesFromSmb testparm -s (config goes to stderr): parses the non-global [share] sections
func (p *NasProvider) sharesFromSmb(ctx context.Context) []NasShare {
	if _, err := nasLookPath(nasTestparmBin); err != nil {
		return nil
	}
	ctx2, cancel := context.WithTimeout(ctx, nasCmdTimeout)
	defer cancel()
	_, stderr, err := p.run(ctx2, nasTestparmBin, "-s")
	if err != nil && len(stderr) == 0 {
		return nil
	}
	var shares []NasShare
	var cur *NasShare
	inGlobal := false
	for _, line := range strings.Split(string(stderr), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			if cur != nil && cur.Name != "" {
				shares = append(shares, *cur)
			}
			name := strings.Trim(line, "[]")
			inGlobal = name == "global"
			cur = nil
			if !inGlobal {
				cur = &NasShare{Protocol: "smb", Name: name}
			}
			continue
		}
		if cur == nil {
			continue
		}
		if v, ok := strings.CutPrefix(line, "path = "); ok {
			cur.Path = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "comment = "); ok {
			cur.Comment = strings.TrimSpace(v)
		}
	}
	if cur != nil && cur.Name != "" {
		shares = append(shares, *cur)
	}
	return shares
}

var nfsExportRe = regexp.MustCompile(`^(\S+)\s+(\S+?)\(([^)]*)\)$`)

// sharesFromNfs exportfs -v: one `/path host(opts)` entry per line; empty output falls back to /etc/exports
func (p *NasProvider) sharesFromNfs(ctx context.Context) []NasShare {
	if _, err := nasLookPath(nasExportfsBin); err != nil {
		return nil
	}
	ctx2, cancel := context.WithTimeout(ctx, nasCmdTimeout)
	defer cancel()
	out, _, err := p.run(ctx2, nasExportfsBin, "-v")
	if err != nil {
		return nil
	}
	return parseNfsExports(string(out))
}

func parseNfsExports(out string) []NasShare {
	var shares []NasShare
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := nfsExportRe.FindStringSubmatch(line); m != nil {
			shares = append(shares, NasShare{
				Protocol: "nfs", Path: m[1], Hosts: m[2],
				Name: m[1],
			})
		}
	}
	return shares
}

// ============ helper functions ============

// nasKBtoGB converts 1k block counts (mdstat k/m/g suffixes) to GB
func nasKBtoGB(n float64, unit string) float64 {
	switch strings.ToLower(unit) {
	case "g":
		return n * 1024 * 1024 * 1024 / 1e9
	case "m":
		return n * 1024 * 1024 / 1e9
	default: // k
		return n * 1024 / 1e9
	}
}

func nasBytesToGB(n float64) float64 { return n / 1e9 }

// RPC boundaries are unified into maps (aligned with protocol JSON serialization, convenient for test assertions)
func poolsToMaps(pools []NasPool) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(pools))
	for i := range pools {
		out = append(out, map[string]interface{}{
			"name": pools[i].Name, "kind": pools[i].Kind, "state": pools[i].State,
			"totalGB": pools[i].TotalGB, "usedGB": pools[i].UsedGB,
			"devices": pools[i].Devices, "detail": pools[i].Detail, "host": pools[i].Host,
		})
	}
	return out
}

func mountsToMaps(mounts []NasMount) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(mounts))
	for i := range mounts {
		out = append(out, map[string]interface{}{
			"device": mounts[i].Device, "mountPath": mounts[i].MountPath,
			"fsType": mounts[i].FsType, "totalGB": mounts[i].TotalGB, "usedGB": mounts[i].UsedGB,
			"host": mounts[i].Host,
		})
	}
	return out
}

func sharesToMaps(shares []NasShare) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(shares))
	for i := range shares {
		out = append(out, map[string]interface{}{
			"protocol": shares[i].Protocol, "name": shares[i].Name, "path": shares[i].Path,
			"comment": shares[i].Comment, "hosts": shares[i].Hosts, "host": shares[i].Host,
		})
	}
	return out
}
