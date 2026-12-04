package rpc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ============ Service Provider (systemd backend) ============
//
// Service management systemd backend (see service-design.md D2/D9): only observation of *.service units
// and the six verb operations (start/stop/restart/reload/enable/disable), argv
// calls systemctl directly without a shell. Detection = systemctl executable + /run/systemd/system
// present (D2); containers and non-systemd platforms skip automatically; Windows hosts use the windows-scm
// backend (service_windows_*.go).

const (
	// serviceActionTimeout systemctl operation timeout (restart of database-type services can be slow)
	serviceActionTimeout = 30 * time.Second
)

var (
	// serviceUnitNameRe unit name: alnum plus @ . _ + -, and must end with .service (D4)
	serviceUnitNameRe = regexp.MustCompile(`^[A-Za-z0-9@._+-]+\.service$`)
	// serviceActions systemctl verb whitelist (M2 extended with mask/unmask, D3)
	serviceActions = map[string]bool{
		"start": true, "stop": true, "restart": true,
		"reload": true, "enable": true, "disable": true,
		"mask": true, "unmask": true,
	}
)

// ServiceUnit is an observation snapshot of one systemd service unit
type ServiceUnit struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	LoadState     string `json:"loadState"`
	ActiveState   string `json:"activeState"`
	SubState      string `json:"subState"`
	UnitFileState string `json:"unitFileState"` // enabled/disabled/static/... (autostart state)
	Preset        string `json:"preset"`
}

// validate checks the unit name and action whitelist (same rules server-side, dual-end defense)
func validateServiceUnit(name, action string) error {
	if !serviceUnitNameRe.MatchString(name) {
		return fmt.Errorf("invalid unit name %q (expect *.service)", name)
	}
	if !serviceActions[action] {
		return fmt.Errorf("unsupported action %q (allowed: start stop restart reload enable disable mask unmask)", action)
	}
	return nil
}

// ServiceProvider is the systemd service management Provider
type ServiceProvider struct {
	run Commander
	// health is the health probe + self-heal engine (policy layer, see service_health.go and
	// service-health-design.md); the same instance as the execution layer — self-heal restart calls
	// DoAction directly, so no second systemctl channel appears (D1)
	health *serviceHealthEngine
}

func NewServiceProvider(run Commander) *ServiceProvider {
	if run == nil {
		run = defaultCommander
	}
	sp := &ServiceProvider{run: run}
	sp.health = newServiceHealthEngine(sp)
	return sp
}

func (p *ServiceProvider) Type() string { return "service" }

func (p *ServiceProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "status":
		return p.Status()
	case "list":
		return p.List()
	case "action":
		return p.DoAction(paramString(params, "name"), paramString(params, "action"))
	case "daemon-reload":
		return p.DaemonReload()
	case "unitfile":
		return p.UnitFile(paramString(params, "name"))
	case "unitsave":
		return p.SaveUnitFile(paramString(params, "name"), paramString(params, "content"))
	// Health probes and self-healing (policy layer, see service-health-design.md)
	case "health.config":
		return p.HealthConfigAction(params)
	case "health.status":
		return p.HealthStatusAction(params)
	case "health.now":
		return p.HealthNowAction(paramString(params, "id"))
	default:
		return nil, fmt.Errorf("unknown service action: %s", action)
	}
}

// DetectSystemd detects systemd availability: systemctl executable + /run/systemd/system present
// (excludes containers that ship a systemctl binary but have no systemd PID 1, D2)
func DetectSystemd() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	fi, err := os.Stat("/run/systemd/system")
	return err == nil && fi.IsDir()
}

// ============ RPC implementation ============

// Status overview: overall systemd state + service counts
func (p *ServiceProvider) Status() (interface{}, error) {
	services, err := p.List()
	if err != nil {
		return nil, err
	}
	units := services.(map[string]interface{})["services"].([]ServiceUnit)

	// is-system-running: in degraded and similar states the exit code is non-zero but stdout has a value;
	// trust stdout; only empty stdout counts as detection failure
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel()
	state := "unknown"
	out, stderr, err := p.run(ctx, "systemctl", "is-system-running")
	if line := strings.TrimSpace(string(out)); line != "" {
		state = line
	} else if err != nil {
		return nil, fmt.Errorf("systemctl is-system-running: %s", commandErrSummary(stderr, err))
	}

	active, failed, enabled := 0, 0, 0
	for i := range units {
		switch {
		case units[i].ActiveState == "active":
			active++
		case units[i].ActiveState == "failed":
			failed++
		}
		if units[i].UnitFileState == "enabled" {
			enabled++
		}
	}
	return map[string]interface{}{
		"systemState": state,
		"total":       len(units),
		"active":      active,
		"failed":      failed,
		"enabled":     enabled,
	}, nil
}

// List service list: merge list-units (runtime state) with list-unit-files (installed items + autostart state)
func (p *ServiceProvider) List() (interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serviceActionTimeout)
	defer cancel()

	unitsOut, stderr, err := p.run(ctx, "systemctl", "list-units", "--type=service", "--all", "--no-legend", "--no-pager")
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units: %s", commandErrSummary(stderr, err))
	}
	filesOut, stderr, err := p.run(ctx, "systemctl", "list-unit-files", "--type=service", "--no-legend", "--no-pager")
	if err != nil {
		return nil, fmt.Errorf("systemctl list-unit-files: %s", commandErrSummary(stderr, err))
	}

	units := mergeServiceUnits(parseListUnits(string(unitsOut)), parseUnitFiles(string(filesOut)))
	sort.Slice(units, func(i, j int) bool { return units[i].Name < units[j].Name })
	return map[string]interface{}{"services": units}, nil
}

// DoAction runs a systemctl verb (argv passed directly after whitelist validation)
func (p *ServiceProvider) DoAction(name, action string) (interface{}, error) {
	if err := validateServiceUnit(name, action); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), serviceActionTimeout)
	defer cancel()
	_, stderr, err := p.run(ctx, "systemctl", action, name)
	if err != nil {
		return nil, fmt.Errorf("systemctl %s %s: %s", action, name, commandErrSummary(stderr, err))
	}
	return map[string]interface{}{"name": name, "action": action}, nil
}

// DaemonReload refreshes the systemd manager config (systemctl daemon-reload, D12):
// run after unit file changes; a global operation not targeting a unit, kept separate from DoAction
func (p *ServiceProvider) DaemonReload() (interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serviceActionTimeout)
	defer cancel()
	_, stderr, err := p.run(ctx, "systemctl", "daemon-reload")
	if err != nil {
		return nil, fmt.Errorf("systemctl daemon-reload: %s", commandErrSummary(stderr, err))
	}
	return map[string]interface{}{"reloaded": true}, nil
}

// ============ unit file view and edit (D13) ============

// unitFileContentLimit saved content limit (unit files are usually a few KB)
const unitFileContentLimit = 256 << 10

// etcSystemdDir is the systemd admin override directory: /etc has higher priority than /usr/lib,
// save semantics align with systemctl edit --full (D13); the var exists only for test injection
// (CI cannot write the real /etc); production code must not modify it
var etcSystemdDir = "/etc/systemd/system"

// validateServiceUnitName validates only the unit name (unit file read/write has no action whitelist)
func validateServiceUnitName(name string) error {
	if !serviceUnitNameRe.MatchString(name) {
		return fmt.Errorf("invalid unit name %q (expect *.service)", name)
	}
	return nil
}

// systemctlRun is a shorthand wrapper for systemd commands (same timeout as serviceActionTimeout)
func (p *ServiceProvider) systemctlRun(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serviceActionTimeout)
	defer cancel()
	stdout, stderr, err := p.run(ctx, "systemctl", args...)
	if err != nil {
		return nil, fmt.Errorf("systemctl %s: %s", args[0], commandErrSummary(stderr, err))
	}
	return stdout, nil
}

// fragmentPath queries the unit main file's real path (returns empty when not installed / not found)
func (p *ServiceProvider) fragmentPath(name string) (string, error) {
	out, err := p.systemctlRun("show", "-p", "FragmentPath", "--value", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]), nil
}

// UnitFile reads the unit file's effective view (systemctl cat = main file + full drop-in text, D13)
func (p *ServiceProvider) UnitFile(name string) (interface{}, error) {
	if err := validateServiceUnitName(name); err != nil {
		return nil, err
	}
	frag, err := p.fragmentPath(name)
	if err != nil {
		return nil, err
	}
	if frag == "" {
		return nil, fmt.Errorf("unit %s is not installed (no fragment path)", name)
	}
	content, err := p.systemctlRun("cat", name)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"name":         name,
		"fragmentPath": frag,
		"content":      string(content),
	}, nil
}

// SaveUnitFile saves a unit file (D13): the path is decided by FragmentPath, no user-supplied paths;
// vendor-managed files (/usr/lib etc.) are first copied to /etc/systemd/system (/etc has higher priority,
// same behavior as systemctl edit --full) before writing; temp file + rename for atomic persistence;
// an automatic daemon-reload makes the change effective immediately
func (p *ServiceProvider) SaveUnitFile(name, content string) (interface{}, error) {
	if err := validateServiceUnitName(name); err != nil {
		return nil, err
	}
	if len(content) > unitFileContentLimit {
		return nil, fmt.Errorf("unit file content too large: %d bytes (limit %d)", len(content), unitFileContentLimit)
	}
	frag, err := p.fragmentPath(name)
	if err != nil {
		return nil, err
	}
	if frag == "" {
		return nil, fmt.Errorf("unit %s is not installed (no fragment path)", name)
	}

	// Vendor-managed file → copy to the /etc override position (an existing /etc version takes precedence)
	target := frag
	if !strings.HasPrefix(frag, etcSystemdDir+"/") {
		override := etcSystemdDir + "/" + name
		if data, err := os.ReadFile(frag); err == nil {
			if err := atomicWriteFile(override, data, 0o644); err != nil {
				return nil, fmt.Errorf("copy %s to %s: %w", frag, override, err)
			}
		}
		target = override
	}
	if err := atomicWriteFile(target, []byte(content), 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", target, err)
	}
	if _, err := p.DaemonReload(); err != nil {
		return nil, err
	}
	return map[string]interface{}{"name": name, "path": target, "reloaded": true}, nil
}

// atomicWriteFile temp file (same directory) + rename atomic write, never leaves a half-written file

// File primitive injection points: production is the real implementation; only for tests to cover the
// defensive branches of write/chmod failure (these two steps never actually fail on a local temp file).
var (
	fileWrite = func(f *os.File, b []byte) (int, error) { return f.Write(b) }
	fileChmod = func(f *os.File, m os.FileMode) error { return f.Chmod(m) }
)

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cockpit-unit-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := fileWrite(tmp, data); err != nil {
		tmp.Close()
		return err
	}
	if err := fileChmod(tmp, perm); err != nil {
		tmp.Close()
		return err
	}
	if err := fileClose(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	tmpName = "" // no cleanup needed once rename succeeded
	return nil
}

// ============ internal: systemctl output parsing ============

// parseListUnits parses list-units --no-legend output lines:
// UNIT LOAD ACTIVE SUB DESCRIPTION (DESCRIPTION contains spaces, remaining columns are merged)
func parseListUnits(out string) map[string]*ServiceUnit {
	units := map[string]*ServiceUnit{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 || !strings.HasSuffix(fields[0], ".service") {
			continue
		}
		units[fields[0]] = &ServiceUnit{
			Name:        fields[0],
			LoadState:   fields[1],
			ActiveState: fields[2],
			SubState:    fields[3],
			Description: joinDesc(fields[4:]),
		}
	}
	return units
}

// parseUnitFiles parses list-unit-files --no-legend output lines:
// UNIT FILE STATE VENDOR PRESET (VENDOR PRESET exists only in newer versions, may be absent)
func parseUnitFiles(out string) map[string]*ServiceUnit {
	units := map[string]*ServiceUnit{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || !strings.HasSuffix(fields[0], ".service") {
			continue
		}
		u := &ServiceUnit{
			Name:          fields[0],
			UnitFileState: fields[1],
			ActiveState:   "inactive",
		}
		// systemd 250+ has VENDOR PRESET as the 3rd column ("-" means no preset); older versions lack this column
		if len(fields) >= 3 && fields[2] != "-" {
			u.Preset = fields[2]
		}
		units[u.Name] = u
	}
	return units
}

// mergeServiceUnits merges with runtime state first: list-units has description/load/active/sub,
// list-unit-files adds the autostart state; entries only in unit-files are installed-but-not-loaded items,
// entries only in list-units are transient units (no unit file), kept as-is
func mergeServiceUnits(running, files map[string]*ServiceUnit) []ServiceUnit {
	merged := make([]ServiceUnit, 0, len(running)+len(files))
	for name, r := range running {
		u := *r
		if f, ok := files[name]; ok {
			u.UnitFileState = f.UnitFileState
			u.Preset = f.Preset
		}
		merged = append(merged, u)
	}
	for name, f := range files {
		if _, ok := running[name]; !ok {
			merged = append(merged, *f)
		}
	}
	return merged
}

// joinDesc merges the DESCRIPTION columns (from the 5th column of list-units)
func joinDesc(rest []string) string {
	return strings.Join(rest, " ")
}
