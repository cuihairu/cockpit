package agent

import (
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/cuihairu/cockpit/core/platform"
)

// StartCmd starts a Cockpit agent instance.
type StartCmd struct {
	Server  string
	ID      string
	Secret  string
	Region  string
	Zone    string
	Labels  string
	Bias    int
	SSHKeys string
	// Version is the binary version, injected by cmd/cockpit-agent (no CLI flag):
	// reported with registration; the Server-side host list shows a version column
	Version string
	// Liveness out-of-band probing (OpenWrt bootstrap node slice B): once configured, liveness_report is pushed periodically
	LivenessTargets  string
	LivenessPorts    string
	LivenessInterval int // seconds, <=0 uses the default
}

// StartUsage customizes shared flag descriptions.
type StartUsage struct {
	Server  string
	ID      string
	Secret  string
	Region  string
	Zone    string
	Labels  string
	Bias    string
	SSHKeys string

	LivenessTargets  string
	LivenessPorts    string
	LivenessInterval string
}

var defaultStartUsage = StartUsage{
	Server:  "Server WebSocket address (required)",
	ID:      "Agent ID (optional, auto-generated from machine-id when omitted)",
	Secret:  "Agent authentication secret (optional but recommended)",
	Region:  "Region (optional)",
	Zone:    "Zone (optional)",
	Labels:  "Labels, e.g. env=prod,services=[docker,k8s],gpu=true",
	Bias:    "Agent ID bias for multiple agents on the same machine (default 0)",
	SSHKeys: "SSH private key directory (default ~/.ssh/)",

	LivenessTargets:  "Liveness probe targets, comma-separated IPs (OpenWrt bootstrap node)",
	LivenessPorts:    "Liveness TCP probe ports, comma-separated (e.g. 22,80)",
	LivenessInterval: "Liveness probe interval in seconds (default 60)",
}

// Bind registers shared agent start flags on the provided FlagSet.
func (c *StartCmd) Bind(fs *flag.FlagSet) {
	c.BindWithUsage(fs, defaultStartUsage)
}

// BindWithUsage registers shared agent start flags with custom descriptions.
func (c *StartCmd) BindWithUsage(fs *flag.FlagSet, usage StartUsage) {
	fs.StringVar(&c.Server, "server", "", fallbackUsage(usage.Server, defaultStartUsage.Server))
	fs.StringVar(&c.ID, "id", "", fallbackUsage(usage.ID, defaultStartUsage.ID))
	fs.StringVar(&c.Secret, "secret", "", fallbackUsage(usage.Secret, defaultStartUsage.Secret))
	fs.StringVar(&c.Region, "region", "", fallbackUsage(usage.Region, defaultStartUsage.Region))
	fs.StringVar(&c.Zone, "zone", "", fallbackUsage(usage.Zone, defaultStartUsage.Zone))
	fs.StringVar(&c.Labels, "labels", "", fallbackUsage(usage.Labels, defaultStartUsage.Labels))
	fs.IntVar(&c.Bias, "bias", 0, fallbackUsage(usage.Bias, defaultStartUsage.Bias))
	fs.StringVar(&c.SSHKeys, "ssh-keys", "", fallbackUsage(usage.SSHKeys, defaultStartUsage.SSHKeys))
	fs.StringVar(&c.LivenessTargets, "liveness-targets", "",
		fallbackUsage(usage.LivenessTargets, defaultStartUsage.LivenessTargets))
	fs.StringVar(&c.LivenessPorts, "liveness-ports", "",
		fallbackUsage(usage.LivenessPorts, defaultStartUsage.LivenessPorts))
	fs.IntVar(&c.LivenessInterval, "liveness-interval", 0,
		fallbackUsage(usage.LivenessInterval, defaultStartUsage.LivenessInterval))
}

// Validate checks command arguments.
func (c *StartCmd) Validate() error {
	if strings.TrimSpace(c.Server) == "" {
		return errors.New("missing required -server flag")
	}
	return nil
}

// BuildConfig converts CLI options to runtime agent config.
func (c *StartCmd) BuildConfig() (Config, error) {
	if err := c.Validate(); err != nil {
		return Config{}, err
	}

	targets, err := parseLivenessTargets(c.LivenessTargets)
	if err != nil {
		return Config{}, err
	}
	ports, err := parseLivenessPorts(c.LivenessPorts)
	if err != nil {
		return Config{}, err
	}

	return Config{
		ServerURL:               c.Server,
		AgentID:                 c.ID,
		Secret:                  c.Secret,
		Region:                  c.Region,
		Zone:                    c.Zone,
		Labels:                  parseLabels(c.Labels),
		Bias:                    c.Bias,
		SSHKeys:                 c.SSHKeys,
		Version:                 c.Version,
		LivenessTargets:         targets,
		LivenessPorts:           ports,
		LivenessIntervalSeconds: c.LivenessInterval,
	}, nil
}

// gracefulSignalSet is the graceful-exit signal set (platform contract injection point, same pattern as machineIDFn):
// goes through core/platform Host.Signals —— linux/darwin SIGTERM+INT, windows INT only
// (SCM Stop has no signal, the service path goes through the RunService stop channel). Falls back to the
// full unix set when Current is nil or the signal set is empty.
var gracefulSignalSet = func() []os.Signal {
	if h := platform.Current(); h != nil {
		if s := h.Signals(); len(s) > 0 {
			return s
		}
	}
	return []os.Signal{syscall.SIGTERM, os.Interrupt}
}

// Run starts the Cockpit agent.
func (c *StartCmd) Run() error {
	cfg, err := c.BuildConfig()
	if err != nil {
		return err
	}

	a := NewAgent(cfg)

	// Graceful exit: the platform signal set (see gracefulSignalSet) triggers a.Stop, which cancels
	// the agent's internal context, Start then returns nil, and the process exits normally with 0
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, gracefulSignalSet()...)
	defer signal.Stop(sigCh)
	go func() {
		<-sigCh
		a.Stop()
	}()

	// agent.Start blocks until the context is canceled and its return value is passed through directly
	return a.Start()
}

// RunService is likewise a blocking run, but the exit signal comes from the stop channel: Windows service
// SCM control (Stop/Shutdown) produces no signal, so after the svc handler receives the control code it
// closes the stop channel to trigger a.Stop() (the systemd/container paths still go through Run's signal branch)
func (c *StartCmd) RunService(stop <-chan struct{}) error {
	cfg, err := c.BuildConfig()
	if err != nil {
		return err
	}

	a := NewAgent(cfg)
	go func() {
		<-stop
		a.Stop()
	}()

	return a.Start()
}

// parseLabels parses labels from a comma-separated key=value string.
func parseLabels(labelsStr string) map[string]interface{} {
	labels := make(map[string]interface{})
	if labelsStr == "" {
		return labels
	}

	for _, part := range splitLabelParts(labelsStr) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		idx := strings.Index(part, "=")
		if idx == -1 {
			log.Printf("Warning: invalid label format: %s", part)
			continue
		}

		key := strings.TrimSpace(part[:idx])
		valueStr := strings.TrimSpace(part[idx+1:])
		if key == "" {
			log.Printf("Warning: empty label key in: %s", part)
			continue
		}

		labels[key] = parseLabelValue(valueStr)
	}

	return labels
}

func splitLabelParts(input string) []string {
	parts := make([]string, 0, 4)
	var current strings.Builder
	bracketDepth := 0

	for _, r := range input {
		switch r {
		case '[':
			bracketDepth++
			current.WriteRune(r)
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
			current.WriteRune(r)
		case ',':
			if bracketDepth == 0 {
				parts = append(parts, current.String())
				current.Reset()
				continue
			}
			current.WriteRune(r)
		default:
			current.WriteRune(r)
		}
	}

	if current.Len() > 0 {
		parts = append(parts, current.String())
	}

	return parts
}

func fallbackUsage(usage, fallback string) string {
	if strings.TrimSpace(usage) == "" {
		return fallback
	}
	return usage
}

// parseLabelValue parses a label value from string form.
func parseLabelValue(valueStr string) interface{} {
	if strings.HasPrefix(valueStr, "[") && strings.HasSuffix(valueStr, "]") {
		inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(valueStr, "["), "]"))
		if inner == "" {
			return []string{}
		}

		items := splitLabelParts(inner)
		result := make([]string, 0, len(items))
		for _, item := range items {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				result = append(result, trimmed)
			}
		}
		return result
	}

	lower := strings.ToLower(valueStr)
	if lower == "true" {
		return true
	}
	if lower == "false" {
		return false
	}

	if num, err := strconv.Atoi(valueStr); err == nil {
		return num
	}

	return valueStr
}
