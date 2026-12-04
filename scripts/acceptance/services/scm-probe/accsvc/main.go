//go:build windows

// Windows SCM acceptance test service (cockpit-acc-scm / cockpit-acc-scm-hang dedicated image).
//
// One image, two behaviors, distinguished by the CreateService args:
//
//	scm-acc-svc.exe cockpit-acc-scm       normal  <logpath>  — normal service: stop reports Stopped immediately
//	scm-acc-svc.exe cockpit-acc-scm-hang  hang    <logpath>  — hung service: reports StopPending on stop
//	                                                            then never exits → deterministic construction
//	                                                            of the scmStopAndWait 30s timeout path
//	                                                            (checklist:253)
//
// Each startup appends one START pid=... line to logpath (the probe uses this to prove restart swapped the process).
// Acceptance use only, carries no business logic.
package main

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows/svc"
)

func main() {
	name := os.Args[1]
	mode := os.Args[2]
	logPath := os.Args[3]
	_ = svc.Run(name, &accHandler{name: name, hang: mode == "hang", logPath: logPath})
}

type accHandler struct {
	name    string
	hang    bool
	logPath string
}

func (h *accHandler) appendLog(format string, a ...interface{}) {
	f, err := os.OpenFile(h.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintln(f, time.Now().Format("2006-01-02T15:04:05.000")+" "+h.name+" "+msg)
}

func (h *accHandler) Execute(args []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	s <- svc.Status{State: svc.StartPending}
	pid := os.Getpid()
	h.appendLog("START pid=%d hang=%v", pid, h.hang)
	s <- svc.Status{State: svc.Running, Accepts: accepted}
	for c := range r {
		switch c.Cmd {
		case svc.Interrogate:
			s <- c.CurrentStatus
		case svc.Stop, svc.Shutdown:
			if h.hang {
				// Hung path: report StopPending then block; the SCM stop flow never converges
				h.appendLog("STOP-REQ pid=%d (hang, ignore)", pid)
				s <- svc.Status{State: svc.StopPending, WaitHint: 120000}
				select {}
			}
			h.appendLog("STOP pid=%d", pid)
			s <- svc.Status{State: svc.StopPending, WaitHint: 3000}
			s <- svc.Status{State: svc.Stopped}
			return false, 0
		}
	}
	return false, 0
}
