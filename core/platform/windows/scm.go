//go:build windows

// Package windows Windows platform adaptation (agent-core ②): machine identity/SCM service interaction.
// Platform branching exists only in this directory.
package windows

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// ============ Windows SCM interaction layer (service-design.md D9, P4 platform consolidation)============
//
// golang.org/x/sys/windows/svc/mgr talks directly to the service control manager (local RPC). This file
// only does native SCM interaction (enumeration/verbs/idempotency/waiting); DTOs are fully stringified; ServiceUnit
// mapping and unit name/verb validation stay in the rpc layer (no build tag, testable on Linux CI). Permission
// boundaries are decided by Windows ACLs; cockpit does not elevate privileges.

// Service is one service observation in the SCM collection layer (stringified; mapping functions do not see enumeration)
type Service struct {
	Name        string // SCM service name (always used for actions, e.g. wuauserv)
	DisplayName string // display name
	Status      string // raw SCM status word: Running / Stopped / Start Pending / ...
	StartType   string // Automatic / Automatic (Delayed) / Manual / Disabled
}

// svcStateName maps the SCM state enum → raw-word string (WinService.Status vocabulary)
var svcStateName = map[svc.State]string{
	svc.Stopped:         "Stopped",
	svc.StartPending:    "Start Pending",
	svc.StopPending:     "Stop Pending",
	svc.Running:         "Running",
	svc.ContinuePending: "Continue Pending",
	svc.PausePending:    "Pause Pending",
	svc.Paused:          "Paused",
}

// svcStartTypeName maps StartType + DelayedAutoStart → string (Service.StartType vocabulary)
func svcStartTypeName(cfg mgr.Config) string {
	switch cfg.StartType {
	case mgr.StartAutomatic:
		if cfg.DelayedAutoStart {
			return "Automatic (Delayed)"
		}
		return "Automatic"
	case mgr.StartManual:
		return "Manual"
	case mgr.StartDisabled:
		return "Disabled"
	default:
		return "Unknown"
	}
}

// List enumerates all services: open a handle per service for Query + Config (hundreds of services are millisecond-scale over local RPC).
// A single unreadable service degrades to a skip (e.g. driver services with restricted permissions); only a total failure returns an error
func List() ([]Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, fmt.Errorf("scm connect: %w", err)
	}
	defer m.Disconnect()

	names, err := m.ListServices()
	if err != nil {
		return nil, fmt.Errorf("scm list: %w", err)
	}
	units := make([]Service, 0, len(names))
	readErr := 0
	for _, name := range names {
		s, err := m.OpenService(name)
		if err != nil {
			readErr++
			continue
		}
		st, err := s.Query()
		if err != nil {
			s.Close()
			readErr++
			continue
		}
		cfg, err := s.Config()
		s.Close()
		if err != nil {
			readErr++
			continue
		}
		units = append(units, Service{
			Name:        name,
			DisplayName: cfg.DisplayName,
			Status:      svcStateName[st.State],
			StartType:   svcStartTypeName(cfg),
		})
	}
	if readErr == len(names) {
		return nil, fmt.Errorf("scm: all %d services unreadable", readErr)
	}
	return units, nil
}

// Action executes an SCM action (unit name/verb validation done by the caller first). SCM start/stop is an asynchronous request,
// start/stop return as soon as issued, state convergence relies on the frontend 30s polling; restart waits for the stop to finish before starting up again.
// start/stop query first for idempotency: terminal Running/Stopped states and transitional StartPending/StopPending
// are both treated as satisfied—SCM reports already running when starting a running instance and cannot accept control messages when
// sending a control code to a pending service (caught by real-machine acceptance
// checklist:253; both verbs are idempotent on the systemd side, semantics aligned).
// reload is rejected by the caller (no such verb in the whitelist)
func Action(name, action string, timeout time.Duration) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("scm connect: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("open service %s: %w", name, err)
	}
	defer s.Close()

	switch action {
	case "start":
		if scmRunning(s) || scmInState(s, svc.StartPending) {
			return nil
		}
		if err := s.Start(); err != nil {
			// race window between query and accept: when another party has already started the service, SCM reports already running
			//(1056), which semantically means "already starting"—idempotent return
			if errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
				return nil
			}
			return fmt.Errorf("start %s: %w", name, err)
		}
	case "stop":
		if scmStopped(s) || scmInState(s, svc.StopPending) {
			return nil
		}
		if _, err := s.Control(svc.Stop); err != nil {
			// same race window: while the service stop flow is in progress SCM rejects control codes (1061), semantically
			// equivalent to "already stopping"—idempotent return, convergence relies on frontend polling
			if errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) {
				return nil
			}
			return fmt.Errorf("stop %s: %w", name, err)
		}
	case "restart":
		if err := scmStopAndWait(s, name, timeout); err != nil {
			return err
		}
		if err := s.Start(); err != nil {
			return fmt.Errorf("start %s: %w", name, err)
		}
	case "enable":
		if err := scmSetStartType(s, mgr.StartAutomatic); err != nil {
			return fmt.Errorf("enable %s: %w", name, err)
		}
	case "disable":
		if err := scmSetStartType(s, mgr.StartDisabled); err != nil {
			return fmt.Errorf("disable %s: %w", name, err)
		}
	}
	return nil
}

func scmRunning(s *mgr.Service) bool {
	st, err := s.Query()
	return err == nil && st.State == svc.Running
}

func scmStopped(s *mgr.Service) bool {
	st, err := s.Query()
	return err == nil && st.State == svc.Stopped
}

// scmInState reports whether the service is in the given state (a Query failure is treated as false, letting the caller pass through the raw SCM error)
func scmInState(s *mgr.Service, want svc.State) bool {
	st, err := s.Query()
	return err == nil && st.State == want
}

// scmStopAndWait issues a stop and polls until Stopped (SCM has no native restart). When already in
// StopPending (the previous stop request has not converged) do not send the control code again—SCM rejects control codes for
// pending services—just wait for the deadline
func scmStopAndWait(s *mgr.Service, name string, timeout time.Duration) error {
	if scmStopped(s) {
		return nil
	}
	if !scmInState(s, svc.StopPending) {
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("stop %s: %w", name, err)
		}
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := s.Query()
		if err != nil {
			return fmt.Errorf("query %s: %w", name, err)
		}
		if st.State == svc.Stopped {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("service %s did not stop within %s", name, timeout)
}

// scmSetStartType changes the start type: UpdateConfig overwrites all fields, so fetch the existing config first
// then change only StartType (the other fields are written back with their original values; mgr leaves empty-value parameters untouched)
func scmSetStartType(s *mgr.Service, startType uint32) error {
	cfg, err := s.Config()
	if err != nil {
		return err
	}
	cfg.StartType = startType
	return s.UpdateConfig(cfg)
}
