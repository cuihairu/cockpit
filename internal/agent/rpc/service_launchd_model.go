package rpc

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// ============ macOS launchd service model (no build tag, testable cross-platform) ============
//
// service-design.md D10: LaunchDaemons share the ServiceUnit observation model with
// systemd/Windows SCM. This file holds plist lightweight parsing, launchctl list output parsing,
// and mapping/validation pure functions (testable on Linux CI); real execution lives in service_launchd_darwin.go,
// compiled as stub on non-darwin.

// LaunchdService is a plist collection entry (the installed item of one LaunchDaemon)
type LaunchdService struct {
	Label     string // plist Label key (operation target, ≠ filename)
	Path      string // plist path (→ ServiceUnit.Description)
	RunAtLoad bool   // autostart on boot/load (launchd's "enabled" semantics)
	Disabled  bool   // plist-level disable beyond the disabled DB
}

// LaunchdRuntime is one row of launchctl list (runtime state)
type LaunchdRuntime struct {
	PID    string // "-" means never ran
	Status string // last exit code, "-" or a number
}

var (
	// launchdLabelRe reverse-domain label convention character set (no / or space, D10.4)
	launchdLabelRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,254}$`)
	// launchdActions launchd backend verb whitelist (no reload, D10.3)
	launchdActions = map[string]bool{
		"start": true, "stop": true, "restart": true,
		"enable": true, "disable": true,
	}
)

// validateLaunchdUnit validates label and the action whitelist (the third pillar alongside systemd/Windows validation)
func validateLaunchdUnit(label, action string) error {
	if !launchdLabelRe.MatchString(label) {
		return fmt.Errorf("invalid launchd label %q", label)
	}
	if !launchdActions[action] {
		return fmt.Errorf("unsupported action %q (allowed: start stop restart enable disable)", action)
	}
	return nil
}

// launchdActiveState maps launchctl list's PID/Status → run state (D10.2):
// PID present = active; last exit code non-zero → failed; never ran / clean exit → inactive
func launchdActiveState(pid, status string) string {
	if pid != "" && pid != "-" {
		return "active"
	}
	if status != "" && status != "-" && status != "0" {
		return "failed"
	}
	return "inactive"
}

// launchdToUnit maps DTO → unified ServiceUnit (D10.2 mapping table): launchd has no description or
// fine-grained state concepts, so Description uses the plist path and Preset stays empty
func launchdToUnit(svc LaunchdService, rt *LaunchdRuntime) ServiceUnit {
	active := "inactive"
	if rt != nil {
		active = launchdActiveState(rt.PID, rt.Status)
	}
	unitFile := "disabled"
	if svc.RunAtLoad && !svc.Disabled {
		unitFile = "enabled"
	}
	return ServiceUnit{
		Name:          svc.Label,
		Description:   svc.Path,
		LoadState:     "loaded",
		ActiveState:   active,
		UnitFileState: unitFile,
	}
}

// parseLaunchctlList parses launchctl list output (three columns PID/Status/Label,
// no header; Label may contain dots, columns split on whitespace)
func parseLaunchctlList(out string) map[string]LaunchdRuntime {
	m := map[string]LaunchdRuntime{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 3 {
			continue
		}
		m[fields[2]] = LaunchdRuntime{PID: fields[0], Status: fields[1]}
	}
	return m
}

// parsePlistDaemon lightly parses the plist top-level dict's Label/RunAtLoad/Disabled
// three keys (all launchd observation needs), introducing no third-party plist library (D10.2):
// plist is XML alternating keys/values; complex values (array/dict) skip the whole subtree
func parsePlistDaemon(data []byte) (LaunchdService, error) {
	var svc LaunchdService
	dec := xml.NewDecoder(bytes.NewReader(data))
	state := 0 // 0 idle / 1 collecting key name / 2 collecting scalar value
	key := ""
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return svc, nil
		}
		if err != nil {
			return svc, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case state == 1:
				return svc, fmt.Errorf("unexpected <%s> inside key", t.Name.Local)
			case state == 2:
				switch t.Name.Local {
				case "true":
					setPlistKey(&svc, key, true)
					state = 0
				case "false":
					setPlistKey(&svc, key, false)
					state = 0
				case "array", "dict":
					if err := dec.Skip(); err != nil {
						return svc, err
					}
					state = 0
				}
				// string/integer/real/date/data: stay in state=2 waiting for CharData
			case t.Name.Local == "key":
				state = 1
			}
		case xml.CharData:
			txt := strings.TrimSpace(string(t))
			if txt == "" {
				continue
			}
			switch state {
			case 1:
				key = txt
				state = 2
			case 2:
				if key == "Label" {
					svc.Label = txt
				}
				state = 0
			}
		case xml.EndElement:
			// End of a scalar-value element (e.g. empty <string></string>); a key element's end
			// arrives after the state=1→2 transition and does not reset here
			if state == 2 && t.Name.Local != "key" {
				state = 0
			}
		}
	}
}

func setPlistKey(svc *LaunchdService, key string, v bool) {
	switch key {
	case "RunAtLoad":
		svc.RunAtLoad = v
	case "Disabled":
		svc.Disabled = v
	}
}
