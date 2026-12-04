package rpc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/docker"
)

// ============ Compose Stack Provider ============
//
// Manages Docker Compose stacks on the agent host (compose-file-first:
// <dir>/<name>/compose.yml is the source of truth, the database is only an index cache).
// Deploy actions shell out to the `docker compose` CLI (the Dockge/Komodo approach);
// up/down/remove run as async tasks, dodging the server-side 30s RPC response timeout.

var (
	// stackNameRe stack name constraints: simultaneously satisfy the safe subset of compose project names,
	// and exclude path separators/dots, ruling out path traversal
	stackNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

	// Compose files recognized as a stack, in priority order; saves are normalized to compose.yml
	stackComposeFiles = []string{"compose.yml", "compose.yaml", "docker-compose.yml", "docker-compose.yaml"}
)

const (
	stackFileLimit = 512 * 1024 // per-file limit for compose/.env
	stackLogLimit  = 200 * 1024 // task log in-memory ring buffer cap
	stackMaxTasks  = 4          // max concurrently running tasks
	stackLogTail   = 1 << 20    // 1MB cap for synchronous compose logs reads

	stackTaskRunning = "running"
	stackTaskSuccess = "success"
	stackTaskFailed  = "failed"

	stackReservedDir = ".cockpit" // reserved directory per stack (deploy logs, temp files)
)

// ComposeAvailable detects whether the docker compose CLI is available
func ComposeAvailable() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "compose", "version")
	return cmd.Run() == nil
}

// StackConfig is the Stack Provider configuration
type StackConfig struct {
	Dir        string           // stacks root directory, default /var/lib/cockpit/stacks
	Docker     docker.DockerAPI // used to filter container state by compose label
	ComposeBin []string         // compose command, default ["docker", "compose"]; test-injectable
	GitBin     []string         // git command, default ["git"]; test-injectable
	Now        func() time.Time // injectable clock
	NewID      func() string    // injectable task ID generator
}

// StackProvider Compose Stack Provider
type StackProvider struct {
	dir        string
	docker     docker.DockerAPI
	composeBin []string
	gitCmd     []string
	now        func() time.Time
	newID      func() string
	baseline   BaselineRecorder // drift baseline hook (see drift-design.md D7), nil records nothing

	mu         sync.Mutex
	tasks      map[string]*stackTask
	stackLocks map[string]*sync.Mutex
	// Task log follow (P2 ②, see stack_task_follow.go): sender/closer are injected by
	// providers.go (proxy_data channel); taskFollows is the in-progress session table
	taskSender  func(proxyID string, data []byte)
	taskCloser  func(proxyID, reason string)
	taskFollows map[string]*taskFollowSession
	sem         chan struct{}
}

// SetBaseline injects the drift baseline hook (for providers.go wiring)
func (p *StackProvider) SetBaseline(b BaselineRecorder) { p.baseline = b }

func NewStackProvider(cfg StackConfig) *StackProvider {
	dir := cfg.Dir
	if dir == "" {
		dir = "/var/lib/cockpit/stacks"
	}
	composeBin := cfg.ComposeBin
	if len(composeBin) == 0 {
		composeBin = []string{"docker", "compose"}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	newID := cfg.NewID
	if newID == nil {
		newID = func() string {
			b := make([]byte, 8)
			if _, err := randRead(b); err != nil {
				return fmt.Sprintf("t%d", time.Now().UnixNano())
			}
			return "t" + hex.EncodeToString(b)
		}
	}
	return &StackProvider{
		dir:         dir,
		docker:      cfg.Docker,
		composeBin:  composeBin,
		gitCmd:      cfg.GitBin,
		now:         now,
		newID:       newID,
		tasks:       make(map[string]*stackTask),
		stackLocks:  make(map[string]*sync.Mutex),
		taskFollows: make(map[string]*taskFollowSession),
		sem:         make(chan struct{}, stackMaxTasks),
	}
}

func (p *StackProvider) Type() string { return "stack" }

func (p *StackProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "list":
		return p.ListStacks()
	case "status":
		return p.StatusStack(stackParam(params))
	case "file.get":
		return p.GetStackFile(stackParam(params))
	case "file.save":
		return p.SaveStackFile(params)
	case "up":
		return p.UpStack(stackParam(params))
	case "down":
		return p.DownStack(stackParam(params))
	case "restart":
		return p.RestartStack(stackParam(params))
	case "pull":
		return p.PullStack(stackParam(params))
	case "info":
		return p.InfoStack(), nil
	case "git.status":
		return p.GitStatus(), nil
	case "git.pull":
		return p.GitPull(params)
	case "git.deploy":
		return p.GitDeploy(params)
	case "logs":
		return p.StackLogs(params)
	case "task.get":
		return p.GetTask(paramString(params, "taskId"))
	case "task.follow":
		return p.FollowTask(params)
	case "task.follow.stop":
		return p.StopTaskFollow(params)
	case "remove":
		return p.RemoveStack(stackParam(params))
	default:
		return nil, fmt.Errorf("unknown stack action: %s", action)
	}
}

func stackParam(params map[string]interface{}) string {
	return paramString(params, "name")
}

func paramString(params map[string]interface{}, key string) string {
	v, _ := params[key].(string)
	return v
}

// ============ Data structures (JSON output uniformly camelCase) ============

// StackPort is one published port mapping (only hostPort>0 entries enter the list)
type StackPort struct {
	HostPort      int    `json:"hostPort"`
	ContainerPort int    `json:"containerPort"`
	Proto         string `json:"proto"` // tcp/udp/sctp
}

// StackService is a single service container within a stack
type StackService struct {
	Name        string      `json:"name"`
	Image       string      `json:"image"`
	State       string      `json:"state"`
	Status      string      `json:"status"`
	ContainerID string      `json:"containerId"`
	Ports       []StackPort `json:"ports,omitempty"` // published ports (for inventory integration, P2 ③)
}

// StackSummary is the state overview of a single stack
type StackSummary struct {
	Name       string         `json:"name"`
	Running    int            `json:"running"`
	Total      int            `json:"total"`
	Services   []StackService `json:"services"`
	LastAction string         `json:"lastAction,omitempty"`
	LastStatus string         `json:"lastStatus,omitempty"`
	// LastDeployedAt is the last deploy completion time (unix seconds, 0 = never deployed)
	LastDeployedAt int64  `json:"lastDeployedAt"`
	ComposeFile    string `json:"composeFile,omitempty"`
}

// StackFile is a stack's compose/.env file content
type StackFile struct {
	Name        string `json:"name"`
	Compose     string `json:"compose"`
	Env         string `json:"env"`
	ComposeFile string `json:"composeFile"`
	ModifiedAt  int64  `json:"modifiedAt"`
}

// stackTask is an async deploy task
type stackTask struct {
	ID         string
	Stack      string
	Action     string
	Status     string
	Log        *cappedBuffer
	StartedAt  time.Time
	FinishedAt time.Time
}

// stackLastTask is the persisted task metadata (.cockpit/last-task.json);
// after an agent restart the in-memory task state is lost; it keeps the recent deploy info in the list
type stackLastTask struct {
	Action     string `json:"action"`
	Status     string `json:"status"`
	FinishedAt int64  `json:"finishedAt"`
}

// cappedBuffer is a ring buffer keeping only the last limit bytes. Write/String are called
// concurrently by different goroutines (task executor writes logs, GetTask polls reads); it holds its own lock.
type cappedBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = b.buf[len(b.buf)-b.limit:]
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// ============ Path safety ============

// stackDir validates the name and returns the stack directory (the name regex excludes separators, no prefix re-check needed after Join)
func (p *StackProvider) stackDir(name string) (string, error) {
	if !stackNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid stack name: %q", name)
	}
	return filepath.Join(p.dir, name), nil
}

// findComposeFile returns the highest-priority compose file name in the stack directory, "" if none exists
func findComposeFile(dir string) string {
	for _, f := range stackComposeFiles {
		if st, err := os.Stat(filepath.Join(dir, f)); err == nil && !st.IsDir() {
			return f
		}
	}
	return ""
}

// ============ Listing and status ============

// ListStacks lists all stacks (directory = stack; directories without a compose file are skipped)
func (p *StackProvider) ListStacks() ([]StackSummary, error) {
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []StackSummary{}, nil
		}
		return nil, fmt.Errorf("read stacks dir: %w", err)
	}

	// One container list call covers all stacks (grouped by compose project label)
	byProject := map[string][]docker.ContainerInfo{}
	if p.docker != nil {
		if containers, err := p.docker.ListContainers(true); err == nil {
			for _, cnt := range containers {
				project := cnt.Labels["com.docker.compose.project"]
				if project != "" {
					byProject[project] = append(byProject[project], cnt)
				}
			}
		}
	}

	result := make([]StackSummary, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		dir := filepath.Join(p.dir, name)
		file := findComposeFile(dir)
		if file == "" {
			continue
		}
		result = append(result, p.buildSummary(name, file, byProject[name]))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

// StatusStack is the detailed state of a single stack
func (p *StackProvider) StatusStack(name string) (*StackSummary, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	file := findComposeFile(dir)
	if file == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}

	var containers []docker.ContainerInfo
	if p.docker != nil {
		all, err := p.docker.ListContainers(true)
		if err != nil {
			return nil, fmt.Errorf("list containers: %w", err)
		}
		for _, cnt := range all {
			if cnt.Labels["com.docker.compose.project"] == name {
				containers = append(containers, cnt)
			}
		}
	}
	summary := p.buildSummary(name, file, containers)
	return &summary, nil
}

func (p *StackProvider) buildSummary(name, composeFile string, containers []docker.ContainerInfo) StackSummary {
	summary := StackSummary{
		Name:        name,
		Services:    make([]StackService, 0, len(containers)),
		ComposeFile: composeFile,
	}
	for _, cnt := range containers {
		state := strings.ToLower(cnt.State)
		if state == "running" {
			summary.Running++
		}
		summary.Total++
		// Published ports (hostPort>0) are reported with the service; unpublished ports are reachable only inside
		// the container network, unreachable by probe, so they don't enter the list
		ports := make([]StackPort, 0, len(cnt.Ports))
		for _, p := range cnt.Ports {
			if p.HostPort > 0 {
				ports = append(ports, StackPort{
					HostPort:      p.HostPort,
					ContainerPort: p.ContainerPort,
					Proto:         p.Proto,
				})
			}
		}
		summary.Services = append(summary.Services, StackService{
			// Service name comes from the compose service label, degrading to the container name when missing
			Name:        firstNonEmpty(cnt.Labels["com.docker.compose.service"], cnt.Name),
			Image:       cnt.Image,
			State:       state,
			Status:      cnt.Status,
			ContainerID: cnt.ID,
			Ports:       ports,
		})
	}
	if lt := readLastTask(filepath.Join(p.dir, name, stackReservedDir)); lt != nil {
		summary.LastAction = lt.Action
		summary.LastStatus = lt.Status
		summary.LastDeployedAt = lt.FinishedAt
	}
	return summary
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func readLastTask(cockpitDir string) *stackLastTask {
	data, err := os.ReadFile(filepath.Join(cockpitDir, "last-task.json"))
	if err != nil {
		return nil
	}
	var lt stackLastTask
	if json.Unmarshal(data, &lt) != nil {
		return nil
	}
	return &lt
}

func (p *StackProvider) persistLastTask(stack string, task *stackTask) {
	stackDir := filepath.Join(p.dir, stack)
	// Don't recreate the directory when the stack was already deleted (remove task)
	if _, err := os.Stat(stackDir); err != nil {
		return
	}
	dir := filepath.Join(stackDir, stackReservedDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	lt := stackLastTask{Action: task.Action, Status: task.Status, FinishedAt: task.FinishedAt.Unix()}
	data, _ := json.Marshal(lt) // pure scalar struct, Marshal cannot fail
	_ = os.WriteFile(filepath.Join(dir, "last-task.json"), data, 0o644)
}

// ============ File read/write ============

// GetStackFile reads the compose/.env content
func (p *StackProvider) GetStackFile(name string) (*StackFile, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	file := findComposeFile(dir)
	if file == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}

	result := &StackFile{Name: name, ComposeFile: file}
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return nil, fmt.Errorf("read compose file: %w", err)
	}
	result.Compose = string(data)

	if st, err := os.Stat(filepath.Join(dir, file)); err == nil {
		result.ModifiedAt = st.ModTime().Unix()
	}
	if env, err := os.ReadFile(filepath.Join(dir, ".env")); err == nil {
		result.Env = string(env)
	}
	return result, nil
}

// SaveStackFile saves compose/.env, validating via `docker compose config -q` before saving;
// on failure nothing is written. First save returns created=true for server audit logging.
func (p *StackProvider) SaveStackFile(params map[string]interface{}) (map[string]interface{}, error) {
	name := stackParam(params)
	compose, _ := params["compose"].(string)
	envPtr := func() *string {
		if v, ok := params["env"].(string); ok {
			return &v
		}
		return nil
	}()

	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	if compose == "" {
		return nil, fmt.Errorf("compose content required")
	}
	if len(compose) > stackFileLimit {
		return nil, fmt.Errorf("compose file too large (max %d bytes)", stackFileLimit)
	}
	if envPtr != nil && len(*envPtr) > stackFileLimit {
		return nil, fmt.Errorf(".env file too large (max %d bytes)", stackFileLimit)
	}

	existed := findComposeFile(dir) != ""

	cockpitDir := filepath.Join(dir, stackReservedDir)
	if err := os.MkdirAll(cockpitDir, 0o700); err != nil {
		return nil, fmt.Errorf("create stack dir: %w", err)
	}

	// Write the temp file first, then validate, so a failed validation doesn't leave a broken compose.yml
	tmp := filepath.Join(cockpitDir, "compose.yml.tmp")
	if err := os.WriteFile(tmp, []byte(compose), 0o644); err != nil {
		return nil, fmt.Errorf("write compose temp file: %w", err)
	}
	if err := p.validateCompose(dir, tmp); err != nil {
		os.Remove(tmp)
		return nil, err
	}

	// Normalize to compose.yml, cleaning up old naming
	for _, f := range stackComposeFiles {
		if f != "compose.yml" {
			os.Remove(filepath.Join(dir, f))
		}
	}
	if err := os.Rename(tmp, filepath.Join(dir, "compose.yml")); err != nil {
		return nil, fmt.Errorf("save compose file: %w", err)
	}
	if p.baseline != nil {
		p.baseline.Record("stack", name+"/compose.yml", []byte(compose))
	}

	if envPtr != nil {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(*envPtr), 0o600); err != nil {
			return nil, fmt.Errorf("save .env file: %w", err)
		}
		if p.baseline != nil {
			p.baseline.Record("stack", name+"/.env", []byte(*envPtr))
		}
	}

	return map[string]interface{}{"status": "saved", "created": !existed}, nil
}

// validateCompose validates YAML via `docker compose config -q`;
// --project-directory ensures relative paths inside the file resolve against the stack directory
func (p *StackProvider) validateCompose(dir, composeFile string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.composeBin[0],
		p.composeArgs("--project-directory", dir, "-f", composeFile, "config", "-q")...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("compose validation failed: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// composeArgs joins compose subcommand args (the part after composeBin[1:])
func (p *StackProvider) composeArgs(args ...string) []string {
	rest := append([]string{}, p.composeBin[1:]...)
	return append(rest, args...)
}

// ============ Async tasks ============

func (p *StackProvider) stackLock(name string) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stackLocks[name] == nil {
		p.stackLocks[name] = &sync.Mutex{}
	}
	return p.stackLocks[name]
}

// UpStack runs compose up -d asynchronously
func (p *StackProvider) UpStack(name string) (map[string]interface{}, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	if findComposeFile(dir) == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}
	return p.launchTask(name, "up", func(task *stackTask) error {
		return p.runCompose(task, dir, "up", "-d", "--remove-orphans")
	})
}

// DownStack runs compose down asynchronously
func (p *StackProvider) DownStack(name string) (map[string]interface{}, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	if findComposeFile(dir) == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}
	return p.launchTask(name, "down", func(task *stackTask) error {
		return p.runCompose(task, dir, "down", "--remove-orphans")
	})
}

// RestartStack runs compose restart asynchronously (only affects already-running services)
func (p *StackProvider) RestartStack(name string) (map[string]interface{}, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	if findComposeFile(dir) == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}
	return p.launchTask(name, "restart", func(task *stackTask) error {
		return p.runCompose(task, dir, "restart")
	})
}

// PullStack runs compose pull asynchronously (pulls latest images, does not recreate containers)
func (p *StackProvider) PullStack(name string) (map[string]interface{}, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	if findComposeFile(dir) == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}
	return p.launchTask(name, "pull", func(task *stackTask) error {
		return p.runCompose(task, dir, "pull")
	})
}

// StackInfo agent-side self-check info (M1.5): stacks directory state + compose CLI version
type StackInfo struct {
	Dir         string `json:"dir"`
	DirWritable bool   `json:"dirWritable"`
	DirError    string `json:"dirError,omitempty"`
	// ComposeVersion docker compose version output, empty when probing fails
	ComposeVersion string `json:"composeVersion,omitempty"`
}

// InfoStack checks stacks directory writability and the compose CLI version.
// Low-frequency call (list page self-check hint); probes live every time, no caching.
func (p *StackProvider) InfoStack() *StackInfo {
	info := &StackInfo{Dir: p.dir}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		info.DirError = fmt.Sprintf("create dir: %v", err)
		return info
	}
	probe, err := os.CreateTemp(p.dir, ".cockpit-probe-*")
	if err != nil {
		info.DirError = fmt.Sprintf("write probe: %v", err)
		return info
	}
	probe.Close()
	_ = os.Remove(probe.Name())
	info.DirWritable = true

	info.ComposeVersion = p.probeComposeVersion()
	return info
}

// probeComposeVersion returns the docker compose version string, empty on failure.
// composeBin looks like ["docker", "compose"]: the executable is the first element, the rest joins
// "compose version --short".
func (p *StackProvider) probeComposeVersion() string {
	args := append([]string{}, p.composeBin[1:]...)
	args = append(args, "version", "--short")
	out, err := exec.Command(p.composeBin[0], args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// RemoveStack async removal: down first (abort on failure, keep the directory), then delete the directory
func (p *StackProvider) RemoveStack(name string) (map[string]interface{}, error) {
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("stack %s not found", name)
	}
	return p.launchTask(name, "remove", func(task *stackTask) error {
		if findComposeFile(dir) != "" {
			if err := p.runCompose(task, dir, "down", "--remove-orphans"); err != nil {
				return fmt.Errorf("down before remove: %w", err)
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove stack dir: %w", err)
		}
		if p.baseline != nil {
			p.baseline.Forget("stack", name+"/compose.yml")
			p.baseline.Forget("stack", name+"/.env")
		}
		return nil
	})
}

// launchTask starts an async task: one mutex per stack (TryLock busy rejection) +
// a global semaphore for concurrency. The lock is acquired in the synchronous section, so "start then immediately start again" always gets busy.
func (p *StackProvider) launchTask(stack, action string, run func(*stackTask) error) (map[string]interface{}, error) {
	lock := p.stackLock(stack)
	if !lock.TryLock() {
		return nil, fmt.Errorf("stack %s busy", stack)
	}
	select {
	case p.sem <- struct{}{}:
	default:
		lock.Unlock()
		return nil, fmt.Errorf("too many concurrent stack tasks")
	}

	task := &stackTask{
		ID:        p.newID(),
		Stack:     stack,
		Action:    action,
		Status:    stackTaskRunning,
		Log:       &cappedBuffer{limit: stackLogLimit},
		StartedAt: p.now(),
	}
	p.mu.Lock()
	p.tasks[task.ID] = task
	p.pruneTasksLocked()
	p.mu.Unlock()

	go func() {
		defer func() { <-p.sem }()
		defer lock.Unlock()

		err := run(task)
		// Terminal-state fields are updated under the lock: GetTask polling reads them concurrently.
		// last-task.json is also persisted under the lock: when polling observes the terminal state the file is fully written,
		// otherwise reading it right after GetTask returns failed could see stale content / nothing.
		p.mu.Lock()
		task.FinishedAt = p.now()
		if err != nil {
			task.Status = stackTaskFailed
			fmt.Fprintf(task.Log, "\n[error] %v\n", err)
		} else {
			task.Status = stackTaskSuccess
		}
		p.persistLastTask(stack, task)
		p.mu.Unlock()
	}()

	return map[string]interface{}{"taskId": task.ID, "status": "started"}, nil
}

// runCompose executes a compose subcommand, writing output to the task log
func (p *StackProvider) runCompose(task *stackTask, dir string, args ...string) error {
	full := p.composeArgs("-p", task.Stack, "--project-directory", dir, "-f", findComposeFile(dir))
	full = append(full, args...)
	cmd := exec.Command(p.composeBin[0], full...)
	cmd.Dir = dir
	cmd.Stdout = task.Log
	cmd.Stderr = task.Log
	return cmd.Run()
}

// pruneTasksLocked prunes the earliest finished tasks, preventing unbounded growth of the tasks map.
// The caller must hold p.mu.
func (p *StackProvider) pruneTasksLocked() {
	const keep = 100
	if len(p.tasks) <= keep {
		return
	}
	var finished []*stackTask
	for _, t := range p.tasks {
		if t.Status != stackTaskRunning {
			finished = append(finished, t)
		}
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].FinishedAt.Before(finished[j].FinishedAt)
	})
	for i := 0; i < len(finished) && len(p.tasks) > keep; i++ {
		delete(p.tasks, finished[i].ID)
	}
}

// GetTask queries task status
func (p *StackProvider) GetTask(taskID string) (map[string]interface{}, error) {
	if taskID == "" {
		return nil, fmt.Errorf("taskId required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	task, ok := p.tasks[taskID]
	if !ok {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}
	// Task fields are read under the lock: the executor goroutine concurrently writes terminal state (cappedBuffer
	// holds its own lock protecting only the log buffer)
	return map[string]interface{}{
		"id":         task.ID,
		"stack":      task.Stack,
		"action":     task.Action,
		"status":     task.Status,
		"log":        task.Log.String(),
		"startedAt":  task.StartedAt.Unix(),
		"finishedAt": task.FinishedAt.Unix(),
	}, nil
}

// ============ Synchronous logs ============

// StackLogs reads compose logs (synchronous, 30s timeout)
func (p *StackProvider) StackLogs(params map[string]interface{}) (map[string]interface{}, error) {
	name := stackParam(params)
	dir, err := p.stackDir(name)
	if err != nil {
		return nil, err
	}
	file := findComposeFile(dir)
	if file == "" {
		return nil, fmt.Errorf("stack %s not found", name)
	}

	tail := paramString(params, "tail")
	if tail == "" {
		tail = "200"
	} else if n, err := strconv.Atoi(tail); err != nil || n < 0 || n > 100000 {
		return nil, fmt.Errorf("invalid tail: %q", tail)
	}

	args := p.composeArgs("-p", name, "--project-directory", dir, "-f", file,
		"logs", "--no-log-prefix", "--tail", tail)
	if service := paramString(params, "service"); service != "" {
		args = append(args, service)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.composeBin[0], args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("compose logs: %w", err)
	}
	logs := string(out)
	if len(logs) > stackLogTail {
		logs = logs[len(logs)-stackLogTail:]
	}
	return map[string]interface{}{"logs": logs}, nil
}
