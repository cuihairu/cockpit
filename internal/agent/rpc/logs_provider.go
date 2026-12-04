package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ============ Logs Provider ============
//
// Remote log query provider (see logs-design.md): query-style (pull), the agent neither collects nor stores,
// each query runs journalctl / docker logs live. Source name whitelist validation + argv passed
// directly, no shell (D5 defense in depth), output goes through grep filtering and 1MB truncation.

const (
	// logsMaxBytes per-query output cap (over-limit truncation lands at the last line boundary)
	logsMaxBytes = 1 << 20
	// logsDefaultTail / logsMaxTail default and max number of returned lines
	logsDefaultTail = 200
	logsMaxTail     = 2000
	// logsMaxSinceMinutes since cap (1440 = 24h), 0 means unlimited
	logsMaxSinceMinutes = 1440
	// logsMaxGrep keyword length cap
	logsMaxGrep = 256
)

// logsCmdTimeout per-query / enumeration command timeout
const logsCmdTimeout = 30 * time.Second

// logsSourceRe log source whitelist: systemd unit names (nginx.service / user@1000.service)
// and docker container names (web-1); no slashes/whitespace/shell metacharacters
var logsSourceRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@+-]{0,127}$`)

// LogsQuery a declaration of a single log query
type LogsQuery struct {
	Type         string `json:"type"` // systemd / docker
	Source       string `json:"source"`
	Tail         int    `json:"tail"`
	SinceMinutes int    `json:"since_minutes"`
	Grep         string `json:"grep"`
}

// validate query parameter validation (same rules on the server side, defense on both ends)
func (q *LogsQuery) validate() error {
	if q.Type != "systemd" && q.Type != "docker" {
		return fmt.Errorf("type must be systemd or docker, got %q", q.Type)
	}
	if !logsSourceRe.MatchString(q.Source) {
		return fmt.Errorf("invalid source name %q", q.Source)
	}
	if q.Tail == 0 {
		q.Tail = logsDefaultTail
	}
	if q.Tail < 1 || q.Tail > logsMaxTail {
		return fmt.Errorf("tail out of range [1, %d]", logsMaxTail)
	}
	if q.SinceMinutes < 0 || q.SinceMinutes > logsMaxSinceMinutes {
		return fmt.Errorf("since_minutes out of range [0, %d]", logsMaxSinceMinutes)
	}
	if len(q.Grep) > logsMaxGrep {
		return fmt.Errorf("grep too long (max %d bytes)", logsMaxGrep)
	}
	if strings.ContainsAny(q.Grep, "\r\n") {
		return fmt.Errorf("grep must not contain newlines")
	}
	return nil
}

// LogsProvider the log query Provider
type LogsProvider struct {
	run Commander
	// detect injectable source probing (defaults to DetectLogs' LookPath), used by tests
	detect func() (journalctl, docker bool)
	// fs real-time follow session state (see logs_follow.go, M2)
	fs *followState
	// followCmdFn follow command construction (defaults to startFollowCmd driving the real journalctl/docker),
	// tests inject a fake command
	followCmdFn func(ctx context.Context, q *LogsQuery) (*exec.Cmd, *bufio.Reader, error)
}

func NewLogsProvider(run Commander) *LogsProvider {
	if run == nil {
		run = defaultCommander
	}
	return &LogsProvider{
		run:         run,
		detect:      DetectLogs,
		fs:          &followState{follows: map[string]*logsFollowSession{}},
		followCmdFn: startFollowCmd,
	}
}

func (p *LogsProvider) Type() string { return "logs" }

func (p *LogsProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "status":
		return p.Status()
	case "sources":
		return p.Sources()
	case "query":
		raw, ok := params["query"].(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("query object required")
		}
		q, err := queryFromMap(raw)
		if err != nil {
			return nil, err
		}
		return p.Query(q)
	case "follow.start":
		return p.FollowStart(params)
	case "follow.stop":
		return p.FollowStop(params)
	default:
		return nil, fmt.Errorf("unknown logs action: %s", action)
	}
}

// queryFromMap the map shape after JSON deserialization → LogsQuery (numbers may be float64)
func queryFromMap(raw map[string]interface{}) (*LogsQuery, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("bad query payload: %w", err)
	}
	var q LogsQuery
	if err := json.Unmarshal(b, &q); err != nil {
		return nil, fmt.Errorf("bad query payload: %w", err)
	}
	return &q, nil
}

// DetectLogs probes journalctl and docker availability
func DetectLogs() (journalctl, docker bool) {
	_, err := exec.LookPath("journalctl")
	journalctl = err == nil
	_, err = exec.LookPath("docker")
	docker = err == nil
	return
}

// LogsAvailable whether any log source is available (for capability probing)
func LogsAvailable() bool {
	j, d := DetectLogs()
	return j || d
}

// ============ RPC implementation ============

// Status availability of the two log source classes
func (p *LogsProvider) Status() (interface{}, error) {
	j, d := p.detect()
	return map[string]interface{}{"journalctl": j, "docker": d}, nil
}

// Sources running systemd services and docker containers (D10: only running objects listed)
func (p *LogsProvider) Sources() (interface{}, error) {
	result := map[string]interface{}{"systemd": []string{}, "docker": []string{}}

	j, d := p.detect()
	if j {
		units, err := p.listSystemdUnits()
		if err != nil {
			return nil, err
		}
		result["systemd"] = units
	}
	if d {
		names, err := p.listDockerContainers()
		if err != nil {
			return nil, err
		}
		result["docker"] = names
	}
	return result, nil
}

// listSystemdUnits systemctl list-units --type=service --no-legend --plain
func (p *LogsProvider) listSystemdUnits() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), logsCmdTimeout)
	defer cancel()
	out, stderr, err := p.run(ctx, "systemctl", "list-units", "--type=service", "--no-legend", "--plain")
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units: %s", commandErrSummary(stderr, err))
	}
	return parseFirstColumn(string(out)), nil
}

// listDockerContainers docker ps --format '{{.Names}}'
func (p *LogsProvider) listDockerContainers() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), logsCmdTimeout)
	defer cancel()
	out, stderr, err := p.run(ctx, "docker", "ps", "--format", "{{.Names}}")
	if err != nil {
		return nil, fmt.Errorf("docker ps: %s", commandErrSummary(stderr, err))
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && logsSourceRe.MatchString(line) {
			names = append(names, line)
		}
	}
	return names, nil
}

// parseFirstColumn takes the first column line by line, skipping empty lines (systemctl --no-legend --plain output)
func parseFirstColumn(out string) []string {
	var items []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			items = append(items, fields[0])
		}
	}
	return items
}

// Query runs a log query: command construction → output reading → grep filtering → truncation (D4/D5)
func (p *LogsProvider) Query(q *LogsQuery) (interface{}, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}

	out, err := p.execQuery(q)
	if err != nil {
		return nil, err
	}

	lines := p.filter(string(out), q.Grep)
	truncated := false
	if len(lines) > logsMaxBytes {
		cut := lines[:logsMaxBytes]
		// truncate to the last line boundary (no partial line)
		if idx := strings.LastIndexByte(cut, '\n'); idx > 0 {
			cut = cut[:idx+1]
		}
		lines = cut
		truncated = true
	}
	return map[string]interface{}{"lines": lines, "truncated": truncated}, nil
}

// execQuery constructs and runs the command by source type
func (p *LogsProvider) execQuery(q *LogsQuery) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), logsCmdTimeout)
	defer cancel()

	if q.Type == "systemd" {
		args := []string{"-u", q.Source, "-n", strconv.Itoa(q.Tail), "--no-pager", "-q", "-o", "short-iso"}
		if q.SinceMinutes > 0 {
			args = append(args, "--since=-"+strconv.Itoa(q.SinceMinutes)+"min")
		}
		out, stderr, err := p.run(ctx, "journalctl", args...)
		if err != nil {
			return nil, fmt.Errorf("journalctl: %s", commandErrSummary(stderr, err))
		}
		return out, nil
	}

	args := []string{"logs", "--tail", strconv.Itoa(q.Tail), "--timestamps"}
	if q.SinceMinutes > 0 {
		args = append(args, "--since", strconv.Itoa(q.SinceMinutes)+"m")
	}
	args = append(args, q.Source)
	out, stderr, err := p.run(ctx, "docker", args...)
	if err != nil {
		// when a container has stopped, docker logs can still output historical logs (non-zero exit but
		// stdout has content); if there is output do not treat it as an error, so a just-died container stays queryable
		if len(out) > 0 {
			return out, nil
		}
		return nil, fmt.Errorf("docker logs: %s", commandErrSummary(stderr, err))
	}
	return out, nil
}

// filter per-line contains filtering; with no keyword, return as-is
func (p *LogsProvider) filter(text, grep string) string {
	if grep == "" {
		return text
	}
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, grep) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
