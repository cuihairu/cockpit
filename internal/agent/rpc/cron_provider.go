package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ============ Cron Provider ============
//
// Crontab job visualization (see cron-design.md): cockpit only manages job pairs under its own name
// (a meta comment line + a command line); write-back = read all → replace only the cockpit segment →
// keep every other line verbatim line by line (D2), self-checking before write-back that non-cockpit lines are unchanged.
// Metadata is embedded in the comment line (D3); re-reading its own rendered output needs no cron expression semantics.

const (
	// cronMetaPrefix comment prefix of the first line of a job pair
	cronMetaPrefix = "# cockpit:job "
	// cronMaxCommand command pass-through size limit
	cronMaxCommand = 4 * 1024
)

var (
	// cronJobNameRe job name (same as proxyNameRe)
	cronJobNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// cronFieldRe single-field fragment: digits/asterisk + optional range and step
	cronFieldRe = regexp.MustCompile(`^(\*|[0-9]+)(-[0-9]+)?(/[0-9]+)?$`)
)

// @extensions shorthands supported by crontab(5) (whitelist)
var cronAtExtensions = map[string]bool{
	"@reboot": true, "@hourly": true, "@daily": true,
	"@weekly": true, "@monthly": true, "@yearly": true, "@annually": true,
}

// cronFieldRanges allowed numeric ranges of the five fields (min, max); dow also accepts 7 (treated as 0)
var cronFieldRanges = [5][2]int{
	{0, 59}, // minute
	{0, 23}, // hour
	{1, 31}, // day of month
	{1, 12}, // month
	{0, 7},  // day of week
}

// CronJob declaration of one scheduled job
type CronJob struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Command  string `json:"command"`
	Enabled  bool   `json:"enabled"`
}

// validate job parameter validation (same rule on server, defense on both ends)
func (j *CronJob) validate() error {
	if !cronJobNameRe.MatchString(j.Name) {
		return fmt.Errorf("invalid job name %q", j.Name)
	}
	if err := validateCronExpr(j.Schedule); err != nil {
		return err
	}
	if j.Command == "" {
		return fmt.Errorf("command is required")
	}
	if len(j.Command) > cronMaxCommand {
		return fmt.Errorf("command too large (max %d bytes)", cronMaxCommand)
	}
	if strings.ContainsAny(j.Command, "\r\n") {
		return fmt.Errorf("command must not contain newlines (crontab is line-based)")
	}
	return nil
}

// validateCronExpr cron expression validation: @ whitelist or 5-field range validation (D5)
func validateCronExpr(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return fmt.Errorf("schedule is required")
	}
	if strings.HasPrefix(expr, "@") {
		if cronAtExtensions[expr] {
			return nil
		}
		return fmt.Errorf("unsupported @extension %q", expr)
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return fmt.Errorf("schedule must have 5 fields (min hour dom mon dow), got %d", len(fields))
	}
	for i, f := range fields {
		lo, hi := cronFieldRanges[i][0], cronFieldRanges[i][1]
		for _, part := range strings.Split(f, ",") {
			// m[1]=base value or *, m[2]=optional range (with -), m[3]=optional step (with /)
			m := cronFieldRe.FindStringSubmatch(part)
			if m == nil {
				return fmt.Errorf("invalid schedule field %d: %q", i+1, part)
			}
			tokens := []string{}
			if m[1] != "*" {
				tokens = append(tokens, m[1])
			}
			if m[2] != "" {
				tokens = append(tokens, strings.TrimPrefix(m[2], "-"))
			}
			// step must be >= 1 (*/0 is division-by-zero semantics, rejected by all cron implementations); the range part is validated as usual
			if m[3] != "" {
				if sn, err := strconv.Atoi(strings.TrimPrefix(m[3], "/")); err != nil || sn < 1 || sn > hi {
					return fmt.Errorf("invalid step %q in schedule field %d", m[3], i+1)
				}
			}
			for _, tok := range tokens {
				n, err := strconv.Atoi(tok)
				if err != nil || n < lo || n > hi {
					return fmt.Errorf("schedule field %d value %s out of range [%d,%d]", i+1, tok, lo, hi)
				}
			}
		}
	}
	return nil
}

// CronProvider Crontab management Provider
type CronProvider struct {
	mu       sync.Mutex // serializes the read-modify-write critical section (D6)
	run      Commander
	baseline BaselineRecorder // drift baseline hook (see drift-design.md D7), nil records nothing
}

// SetBaseline injects the drift baseline hook (wired up in providers.go)
func (p *CronProvider) SetBaseline(b BaselineRecorder) { p.baseline = b }

func NewCronProvider(run Commander) *CronProvider {
	if run == nil {
		run = defaultCommander
	}
	return &CronProvider{run: run}
}

func (p *CronProvider) Type() string { return "cron" }

func (p *CronProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	// multi-user crontab (M4 D21): optional user param, default = current running user
	user, err := cronUserFromParams(params)
	if err != nil {
		return nil, err
	}
	switch action {
	case "status":
		return p.StatusAs(user)
	case "jobs":
		return p.JobsAs(user)
	case "job.apply":
		job, err := jobFromParams(params)
		if err != nil {
			return nil, err
		}
		return p.ApplyJobAs(job, user)
	case "job.delete":
		return p.DeleteJobAs(paramString(params, "name"), user)
	case "users":
		return p.Users()
	case "timers":
		return p.ListTimers()
	default:
		return nil, fmt.Errorf("unknown cron action: %s", action)
	}
}

func jobFromParams(params map[string]interface{}) (*CronJob, error) {
	raw, ok := params["job"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("job object required")
	}
	b, _ := json.Marshal(raw)
	var job CronJob
	if err := json.Unmarshal(b, &job); err != nil {
		return nil, fmt.Errorf("bad job payload: %w", err)
	}
	return &job, nil
}

// DetectCron probes availability of the crontab command
func DetectCron() bool {
	_, err := exec.LookPath("crontab")
	return err == nil
}

// ============ RPC implementation ============

// Status overview: running user + cockpit/external entry counts (from the current running user's view)
func (p *CronProvider) Status() (interface{}, error) {
	return p.StatusAs("")
}

// StatusAs overview from the given user's view; empty user means the current running user (whoami),
// when -u is given the user field is the target user (M4 D21)
func (p *CronProvider) StatusAs(user string) (interface{}, error) {
	content, err := p.readCrontab(user)
	if err != nil {
		return nil, err
	}
	_, cockpit, external := splitCockpit(content)
	if user == "" {
		if u, err := exec.LookPath("whoami"); err == nil {
			out, _, err := p.run(context.Background(), u)
			if err == nil {
				user = strings.TrimSpace(string(out))
			}
		}
	}
	return map[string]interface{}{
		"user":          user,
		"cockpitCount":  len(cockpit),
		"externalCount": len(external),
	}, nil
}

// Jobs job list from the current running user's view
func (p *CronProvider) Jobs() (interface{}, error) {
	return p.JobsAs("")
}

// JobsAs cockpit job list + external entries verbatim (read-only display); next_run is a next-trigger
// preview (cron-design.md M2, server local timezone; disabled/@reboot/parse failure are 0)
func (p *CronProvider) JobsAs(user string) (interface{}, error) {
	content, err := p.readCrontab(user)
	if err != nil {
		return nil, err
	}
	_, cockpit, external := splitCockpit(content)
	now := time.Now()
	jobs := make([]map[string]interface{}, 0, len(cockpit))
	for i := range cockpit {
		j := &cockpit[i]
		nextRun := int64(0)
		if j.Enabled {
			nextRun = nextCronRun(j.Schedule, now)
		}
		jobs = append(jobs, map[string]interface{}{
			"name":     j.Name,
			"schedule": j.Schedule,
			"command":  j.Command,
			"enabled":  j.Enabled,
			"next_run": nextRun,
		})
	}
	return map[string]interface{}{
		"jobs":     jobs,
		"external": strings.Join(external, "\n"),
	}, nil
}

// ApplyJob applies a job from the current running user's view
func (p *CronProvider) ApplyJob(job *CronJob) (interface{}, error) {
	return p.ApplyJobAs(job, "")
}

// ApplyJobAs validate → read all → replace cockpit segment → self-check → write back (D2;
// M4 D25: the cockpit segment stands independently per (user, name) pair)
func (p *CronProvider) ApplyJobAs(job *CronJob, user string) (interface{}, error) {
	if err := job.validate(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	old, err := p.readCrontab(user)
	if err != nil {
		return nil, err
	}
	newContent := upsertJob(old, job)
	if err := p.writeCrontab(old, newContent, user); err != nil {
		return nil, err
	}
	// the baseline hashes only the cockpit job segment (external entry changes are not drift, D2)
	if p.baseline != nil {
		_, jobs, _ := splitCockpit(newContent)
		encoded, _ := json.Marshal(jobs)
		p.baseline.Record("cron", "cockpit", encoded)
	}
	return map[string]interface{}{"name": job.Name}, nil
}

// DeleteJob deletes a job from the current running user's view
func (p *CronProvider) DeleteJob(name string) (interface{}, error) {
	return p.DeleteJobAs(name, "")
}

// DeleteJobAs removes the job pair from the given user's crontab cockpit segment → self-check → write back
func (p *CronProvider) DeleteJobAs(name, user string) (interface{}, error) {
	if !cronJobNameRe.MatchString(name) {
		return nil, fmt.Errorf("invalid job name %q", name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	old, err := p.readCrontab(user)
	if err != nil {
		return nil, err
	}
	newContent, found := removeJob(old, name)
	if !found {
		return nil, fmt.Errorf("job not found: %s", name)
	}
	if err := p.writeCrontab(old, newContent, user); err != nil {
		return nil, err
	}
	if p.baseline != nil {
		_, jobs, _ := splitCockpit(newContent)
		encoded, _ := json.Marshal(jobs)
		p.baseline.Record("cron", "cockpit", encoded)
	}
	return map[string]interface{}{}, nil
}

// ============ internal: crontab read/write and segment operations ============

// readCrontab reads the given user's crontab (empty user = current running user, M4 D21);
// no crontab (exit 1 with a no-crontab message) is treated as empty
func (p *CronProvider) readCrontab(user string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel()
	args := []string{"-l"}
	if user != "" {
		args = []string{"-u", user, "-l"}
	}
	out, stderr, err := p.run(ctx, "crontab", args...)
	if err != nil {
		// no crontab yet on first use is normal, treated as an empty table
		msg := strings.ToLower(commandErrSummary(stderr, err))
		if strings.Contains(msg, "no crontab for") {
			return "", nil
		}
		return "", fmt.Errorf("crontab -l: %s", commandErrSummary(stderr, err))
	}
	return string(out), nil
}

// writeCrontab writes back after self-check; the check guarantees non-cockpit lines match the old content (D2 backstop)
func (p *CronProvider) writeCrontab(old, newContent, user string) error {
	keptOld, _, _ := splitCockpit(old)
	keptNew, _, _ := splitCockpit(newContent)
	if keptOld != keptNew {
		return fmt.Errorf("safety check failed: external entries would change, aborting write")
	}
	// crontab - needs stdin while Commander only takes argv; write a temp file and write back with `crontab <file>`, semantically equivalent
	return p.writeViaFile(newContent, user)
}

// writeViaFile writes back via a temp file: crontab accepts a file argument (empty user = current user)
func (p *CronProvider) writeViaFile(content, user string) error {
	f, err := os.CreateTemp("", "cockpit-crontab-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	f.Close()

	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel()
	args := []string{path}
	if user != "" {
		args = []string{"-u", user, path}
	}
	_, stderr, err := p.run(ctx, "crontab", args...)
	if err != nil {
		return fmt.Errorf("crontab write: %s", commandErrSummary(stderr, err))
	}
	return nil
}

// splitCockpit splits crontab content: the remaining lines after filtering cockpit job pairs (original order kept),
// the cockpit job list, and the external line list. A job pair = meta comment line + the command line right after.
func splitCockpit(content string) (kept string, jobs []CronJob, external []string) {
	lines := strings.Split(content, "\n")
	var keptLines, extLines []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if !strings.HasPrefix(line, cronMetaPrefix) {
			keptLines = append(keptLines, line)
			if strings.TrimSpace(line) != "" {
				extLines = append(extLines, line)
			}
			continue
		}
		var job CronJob
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, cronMetaPrefix)), &job); err != nil {
			// corrupt marker line: keep as a plain line (user file content is not swallowed)
			keptLines = append(keptLines, line)
			extLines = append(extLines, line)
			continue
		}
		jobs = append(jobs, job)
		i++ // skip the command line (second line of the job pair)
	}
	return strings.Join(keptLines, "\n"), jobs, extLines
}

// upsertJob replaces the job pair with the same name or appends to the end of the segment; other lines verbatim
func upsertJob(content string, job *CronJob) string {
	lines := strings.Split(content, "\n")
	pair := renderJobPair(job)
	replaced := false
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, cronMetaPrefix) {
			var existing CronJob
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, cronMetaPrefix)), &existing); err == nil && existing.Name == job.Name {
				out = append(out, pair...)
				replaced = true
				i++ // skip the old command line
				continue
			}
		}
		out = append(out, line)
	}
	if !replaced {
		out = append(out, pair...)
	}
	return strings.Join(out, "\n")
}

// removeJob deletes the job pair; found=false means the job does not exist
func removeJob(content, name string) (string, bool) {
	lines := strings.Split(content, "\n")
	var out []string
	found := false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, cronMetaPrefix) {
			var existing CronJob
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, cronMetaPrefix)), &existing); err == nil && existing.Name == name {
				found = true
				i++ // skip the command line
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n"), found
}

// renderJobPair renders a job pair: meta comment line + command line (the command line is commented out entirely when disabled)
func renderJobPair(j *CronJob) []string {
	meta, _ := json.Marshal(j)
	cmdLine := j.Schedule + " " + j.Command
	if !j.Enabled {
		cmdLine = "#" + cmdLine
	}
	return []string{cronMetaPrefix + string(meta), cmdLine}
}
