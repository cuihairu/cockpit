// Package probeagent is the service-detect agent business plugin (agent-core ③): target list
// scheduling + debouncing state machine (core/healthprobe) + local/upstream output surface.
// The three layer disciplines and the target format are in docs/design/service-detect-agent.md.
package probeagent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a YAML duration accepting "30s"/"1m" literals (yaml.v3 natively
// only understands integer nanoseconds, while probe configs need human-readable literals).
type Duration time.Duration

// UnmarshalYAML parses the literal form.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return fmt.Errorf("duration must be string like 30s: %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(v)
	return nil
}

// D converts back to time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Defaults (profile §1 global scope).
const (
	DefaultInterval  = 30 * time.Second
	DefaultTimeout   = 5 * time.Second
	DefaultThreshold = 3
	DefaultRecovery  = 2
)

// TargetConfig is a single probe target. target-level Interval/Timeout/Threshold/Recovery
// fall back to the global values when zero, and the global values fall back to the defaults.
type TargetConfig struct {
	Name         string   `yaml:"name"`
	Type         string   `yaml:"type"` // http|tcp
	URL          string   `yaml:"url"`
	Addr         string   `yaml:"addr"`
	ExpectStatus int      `yaml:"expect_status"`
	Interval     Duration `yaml:"interval"`
	Timeout      Duration `yaml:"timeout"`
	Threshold    int      `yaml:"threshold"`
	Recovery     int      `yaml:"recovery"`
}

// Config is the probe agent config file (profile §1 target format).
type Config struct {
	Server string `yaml:"server"` // optional; empty means pure local mode
	Secret string `yaml:"secret"` // optional, registration authentication
	// AgentID is an explicit probe ID (optional); by default derived as probe-<hostname>[-<first 8 chars of machine-id>]
	AgentID   string         `yaml:"agent_id"`
	Interval  Duration       `yaml:"interval"`
	Timeout   Duration       `yaml:"timeout"`
	Threshold int            `yaml:"threshold"`
	Recovery  int            `yaml:"recovery"`
	Targets   []TargetConfig `yaml:"targets"`
}

// LoadConfig reads the YAML (erroring on unknown fields), validates the structure
// and fills in defaults - every target field is directly usable on return.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.resolve(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// resolve validates + fills in defaults (global first, then target).
func (c *Config) resolve() error {
	if len(c.Targets) == 0 {
		return errors.New("no probe targets")
	}
	if c.Interval == 0 {
		c.Interval = Duration(DefaultInterval)
	}
	if c.Timeout == 0 {
		c.Timeout = Duration(DefaultTimeout)
	}
	if c.Threshold <= 0 {
		c.Threshold = DefaultThreshold
	}
	if c.Recovery <= 0 {
		c.Recovery = DefaultRecovery
	}

	seen := map[string]bool{}
	for i := range c.Targets {
		t := &c.Targets[i]
		if t.Name == "" {
			return errors.New("target missing name")
		}
		if seen[t.Name] {
			return fmt.Errorf("duplicate target name %q", t.Name)
		}
		seen[t.Name] = true
		switch t.Type {
		case "http":
			if t.URL == "" {
				return fmt.Errorf("target %q: http requires url", t.Name)
			}
			if t.ExpectStatus == 0 {
				t.ExpectStatus = 200
			}
		case "tcp":
			if t.Addr == "" {
				return fmt.Errorf("target %q: tcp requires addr", t.Name)
			}
		default:
			return fmt.Errorf("target %q: unsupported type %q", t.Name, t.Type)
		}
		if t.Interval == 0 {
			t.Interval = c.Interval
		}
		if t.Timeout == 0 {
			t.Timeout = c.Timeout
		}
		if t.Threshold <= 0 {
			t.Threshold = c.Threshold
		}
		if t.Recovery <= 0 {
			t.Recovery = c.Recovery
		}
	}
	return nil
}
