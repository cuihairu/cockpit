// cockpit-probe-agent service-detection agent (docs/design/service-detect-agent.md):
// probe-target polling + debounce state machine + failure window; standalone local
// mode, with server configured the whole chain registers/heartbeats/probe_report
// goes upstream (B5). main is a thin shell, logic lives in the probeagent package.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/cuihairu/cockpit/core/healthprobe"
	"github.com/cuihairu/cockpit/core/platform"
	"github.com/cuihairu/cockpit/internal/probeagent"
)

// version local-development default; the build injects -ldflags "-X main.version=...".
var version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run command body, returns the process exit code (testable entry point).
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cockpit-probe-agent", flag.ContinueOnError)
	configPath := fs.String("config", defaultConfigPath(), "探测目标清单 YAML 路径")
	statusFile := fs.String("status-file", "", "观测快照 JSON 落盘路径（可选）")
	once := fs.Bool("once", false, "探测全部目标各一次后退出（cron/验收用）")
	showVersion := fs.Bool("version", false, "显示版本")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "cockpit-probe-agent v%s\n", version)
		return 0
	}

	cfg, err := probeagent.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintln(stderr, "load config:", err)
		return 1
	}

	a, err := probeagent.New(cfg)
	if err != nil {
		fmt.Fprintln(stderr, "init agent:", err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// graceful exit: the platform signal set (core/platform Signals contract, same
	// internal/agent startcmd precedent); 0=active stop, left to the platform
	// supervisor to distinguish. register as early as possible—before any observable side effects (the state file).
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, gracefulSignals()...)
	go func() {
		<-sigCh
		cancel()
	}()

	// upstream chain (B5): with server configured the whole register/heartbeat/probe_report
	// chain is assembled; -once local snapshot mode is not. a transition is handed to the worker via Notify
	// (Guard in-lock callback contract: only enqueues a signal, never re-reads; the 10×interval fallback is driven by the worker itself).
	var upstream *probeagent.Upstream
	if cfg.Server != "" && !*once {
		upstream = probeagent.NewUpstream(a, cfg, version)
		go func() { _ = upstream.Run() }()
		defer upstream.Stop()
	}

	// state file: written once at startup + rewritten on each qualitative transition + final state on exit. persistence goes
	// through an async writer—Guard calls back into onEvent while holding the lock (core/healthprobe/state.go contract),
	// and the exit path synchronously re-reading Agent state would self-deadlock, so transition events go
	// through a channel to the writer goroutine. the two exits (write + upstream) merge into one Alerter:
	// transition events are dispatched non-blocking, and the write-side final state and the upstream fallback each cover their own loss window.
	var stateMu sync.Mutex // guards transitions/written across probe goroutine and main
	var transitions chan healthprobe.Transition
	var written chan struct{}
	a.SetAlerter(alerterFunc(func(tr healthprobe.Transition) {
		stateMu.Lock()
		if transitions != nil {
			select {
			case transitions <- tr:
			default:
			}
		}
		stateMu.Unlock()
		if upstream != nil {
			upstream.Notify()
		}
	}))
	if *statusFile != "" {
		stateMu.Lock()
		transitions = make(chan healthprobe.Transition, 8)
		written = make(chan struct{})
		stateMu.Unlock()
		trCh := transitions
		wrCh := written
		go func() {
			defer close(wrCh)
			for range trCh {
				_ = probeagent.WriteStatusFile(*statusFile, a.Snapshots())
			}
		}()
		_ = probeagent.WriteStatusFile(*statusFile, a.Snapshots())
	}

	// flushStatus stops the writer goroutine and writes the final state (idempotent on teardown).
	flushStatus := func() {
		stateMu.Lock()
		if transitions == nil {
			stateMu.Unlock()
			return
		}
		tr, wr := transitions, written
		transitions = nil
		written = nil
		stateMu.Unlock()
		close(tr)
		<-wr
		_ = probeagent.WriteStatusFile(*statusFile, a.Snapshots())
	}

	if *once {
		a.ProbeAll(ctx)
		flushStatus()
		return 0
	}

	a.Run(ctx)
	signal.Stop(sigCh)
	flushStatus()
	return 0
}

// defaultConfigPath default config path = platform Paths contract ConfigDir/probe.yaml
// (first consumer of the Paths contract, brief §5).
func defaultConfigPath() string {
	if h := platform.Current(); h != nil {
		if p := h.Paths(); p.ConfigDir != "" {
			return filepath.Join(p.ConfigDir, "probe.yaml")
		}
	}
	return "probe.yaml"
}

// gracefulSignals the platform graceful-exit signal set (Current falls back to the full unix set).
func gracefulSignals() []os.Signal {
	if h := platform.Current(); h != nil {
		if s := h.Signals(); len(s) > 0 {
			return s
		}
	}
	return []os.Signal{syscall.SIGTERM, os.Interrupt}
}

// alerterFunc adapts a function to the Alerter interface.
type alerterFunc func(healthprobe.Transition)

// Alert implements probeagent.Alerter.
func (f alerterFunc) Alert(tr healthprobe.Transition) { f(tr) }
