package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// DockerAPI abstracts Docker operations for testability
type DockerAPI interface {
	ListContainers(all bool) ([]ContainerInfo, error)
	GetContainer(id string) (*ContainerInfo, error)
	StartContainer(id string) error
	StopContainer(id string, timeout *int) error
	RestartContainer(id string, timeout *int) error
	RemoveContainer(id string, force, removeVolumes bool) error
	PauseContainer(id string) error
	UnpauseContainer(id string) error
	GetLogs(id string, tail, since string, follow, timestamps, stdout, stderr bool) (string, error)
	GetContainerStats(id string) (map[string]interface{}, error)
	ListImages(all bool) ([]ImageInfo, error)
	RemoveImage(id string, force, pruneChildren bool) ([]string, error)
	PullImage(ref string) (string, error)
	ListVolumes() ([]VolumeInfo, error)
	RemoveVolume(name string, force bool) error
	ListNetworks() ([]NetworkInfo, error)
	Info() (*SystemInfo, error)
	Version() (client.ServerVersionResult, error)
	Close() error
}

// Client Docker client wrapper
type Client struct {
	cli *client.Client
}

var _ DockerAPI = (*Client)(nil)

// Config Docker configuration
type Config struct {
	Host    string
	Timeout time.Duration
}

// NewClient creates Docker client
func NewClient(cfg Config) (*Client, error) {
	opts := []client.Opt{}

	if cfg.Host != "" {
		opts = append(opts, client.WithHost(cfg.Host))
	}

	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	cli, err := client.NewClientWithOpts(append(opts, client.WithAPIVersionNegotiation())...)
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = cli.Ping(ctx, client.PingOptions{})
	if err != nil {
		return nil, fmt.Errorf("connect to docker daemon: %w", err)
	}

	return &Client{cli: cli}, nil
}

// Close closes client
func (c *Client) Close() error {
	return c.cli.Close()
}

// ============ Containers ============

// ContainerInfo container information
type ContainerInfo struct {
	ID      string
	Name    string
	Image   string
	ImageID string
	State   string
	Status  string
	Labels  map[string]string
	Created int64
	// Ports port mappings (shipped with the list API, no extra request; PublicPort 0 = not published,
	// reachable only within the container network). The stack inventory linkage folds these into the CMDB (P2 ③)
	Ports []PortInfo
}

// PortInfo is a single port mapping
type PortInfo struct {
	HostPort      int    `json:"hostPort"` // Published port on the host side (0 = not published)
	ContainerPort int    `json:"containerPort"`
	Proto         string `json:"proto"` // tcp/udp/sctp
}

// ListContainers lists containers
func (c *Client) ListContainers(all bool) ([]ContainerInfo, error) {
	ctx := context.Background()

	containers, err := c.cli.ContainerList(ctx, client.ContainerListOptions{All: all})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	result := make([]ContainerInfo, len(containers.Items))
	for i, cnt := range containers.Items {
		name := ""
		if len(cnt.Names) > 0 {
			name = cnt.Names[0]
		}
		ports := make([]PortInfo, 0, len(cnt.Ports))
		for _, p := range cnt.Ports {
			ports = append(ports, PortInfo{
				HostPort:      int(p.PublicPort),
				ContainerPort: int(p.PrivatePort),
				Proto:         p.Type,
			})
		}
		result[i] = ContainerInfo{
			ID:      cnt.ID,
			Name:    name,
			Image:   cnt.Image,
			ImageID: cnt.ImageID,
			State:   string(cnt.State),
			Status:  cnt.Status,
			Labels:  cnt.Labels,
			Created: cnt.Created,
			Ports:   ports,
		}
	}

	return result, nil
}

// GetContainer gets container details
func (c *Client) GetContainer(id string) (*ContainerInfo, error) {
	ctx := context.Background()

	cnt, err := c.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return nil, fmt.Errorf("inspect container: %w", err)
	}
	ci := cnt.Container

	// Parse created time
	var created int64
	if ci.Created != "" {
		if t, err := time.Parse(time.RFC3339Nano, ci.Created); err == nil {
			created = t.Unix()
		}
	}

	// Build status string
	status := ci.State.Status
	if ci.State.Running {
		status = "running"
	} else if ci.State.Paused {
		status = "paused"
	} else if ci.State.Restarting {
		status = "restarting"
	} else if ci.State.Dead {
		status = "dead"
	} else {
		status = "exited"
	}

	return &ContainerInfo{
		ID:      ci.ID,
		Name:    ci.Name,
		Image:   ci.Config.Image,
		ImageID: ci.Image,
		State:   string(ci.State.Status),
		Status:  string(status),
		Labels:  ci.Config.Labels,
		Created: created,
	}, nil
}

// StartContainer starts container
func (c *Client) StartContainer(id string) error {
	ctx := context.Background()
	if _, err := c.cli.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	return nil
}

// StopContainer stops container
func (c *Client) StopContainer(id string, timeout *int) error {
	ctx := context.Background()
	if _, err := c.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: timeout}); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	return nil
}

// RestartContainer restarts container
func (c *Client) RestartContainer(id string, timeout *int) error {
	ctx := context.Background()
	if _, err := c.cli.ContainerRestart(ctx, id, client.ContainerRestartOptions{Timeout: timeout}); err != nil {
		return fmt.Errorf("restart container: %w", err)
	}
	return nil
}

// RemoveContainer removes container
func (c *Client) RemoveContainer(id string, force, removeVolumes bool) error {
	ctx := context.Background()
	if _, err := c.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{
		Force:         force,
		RemoveVolumes: removeVolumes,
	}); err != nil {
		return fmt.Errorf("remove container: %w", err)
	}
	return nil
}

// PauseContainer pauses container
func (c *Client) PauseContainer(id string) error {
	ctx := context.Background()
	if _, err := c.cli.ContainerPause(ctx, id, client.ContainerPauseOptions{}); err != nil {
		return fmt.Errorf("pause container: %w", err)
	}
	return nil
}

// UnpauseContainer resumes container
func (c *Client) UnpauseContainer(id string) error {
	ctx := context.Background()
	if _, err := c.cli.ContainerUnpause(ctx, id, client.ContainerUnpauseOptions{}); err != nil {
		return fmt.Errorf("unpause container: %w", err)
	}
	return nil
}

// GetLogs gets container logs
func (c *Client) GetLogs(id string, tail, since string, follow, timestamps, stdout, stderr bool) (string, error) {
	ctx := context.Background()

	options := client.ContainerLogsOptions{
		ShowStdout: stdout,
		ShowStderr: stderr,
		Follow:     follow,
		Timestamps: timestamps,
		Tail:       tail,
		Since:      since,
	}

	reader, err := c.cli.ContainerLogs(ctx, id, options)
	if err != nil {
		return "", fmt.Errorf("get logs: %w", err)
	}
	defer reader.Close()

	// Read logs until EOF, capped at 1MB. A single Read can return fewer
	// bytes than available; reading once silently truncated long streams
	// (G6). The cap avoids unbounded memory for a hostile/large log.
	const maxLogBytes = 1024 * 1024
	buf := make([]byte, maxLogBytes)
	n := 0
	truncated := false
	for {
		// Leave room for a marker when the cap is reached.
		limit := len(buf) - n
		if limit <= 0 {
			truncated = true
			break
		}
		m, err := reader.Read(buf[n:])
		n += m
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read logs: %w", err)
		}
	}
	out := string(buf[:n])
	if truncated {
		out += "\n[logs truncated at 1MB]"
	}
	return out, nil
}

// GetContainerStats gets container stats
func (c *Client) GetContainerStats(id string) (map[string]interface{}, error) {
	// Docker stats can block while the daemon collects a one-shot sample;
	// keep a bounded per-operation deadline instead of relying on the caller.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stats, err := c.cli.ContainerStats(ctx, id, client.ContainerStatsOptions{})
	if err != nil {
		return nil, fmt.Errorf("get container stats: %w", err)
	}
	defer stats.Body.Close()

	// Read the full one-shot stats payload; a partial or failed read must not
	// be silently ignored (G8).
	data, err := io.ReadAll(stats.Body)
	if err != nil {
		return nil, fmt.Errorf("read container stats: %w", err)
	}
	var payload container.StatsResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("decode container stats: %w", err)
	}
	if payload.ID == "" {
		return nil, fmt.Errorf("empty container stats")
	}

	return map[string]interface{}{
		"id":           id,
		"container_id": payload.ID,
		"name":         payload.Name,
		"cpu_stats":    payload.CPUStats,
		"memory_stats": payload.MemoryStats,
		"pids_stats":   payload.PidsStats,
		"read":         payload.Read,
	}, nil
}

// ============ Images ============

// ImageInfo image information
type ImageInfo struct {
	ID       string
	RepoTags []string
	Size     int64
	Created  int64
}

// ListImages lists images
func (c *Client) ListImages(all bool) ([]ImageInfo, error) {
	ctx := context.Background()

	images, err := c.cli.ImageList(ctx, client.ImageListOptions{All: all})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}

	result := make([]ImageInfo, len(images.Items))
	for i, img := range images.Items {
		result[i] = ImageInfo{
			ID:       img.ID,
			RepoTags: img.RepoTags,
			Size:     img.Size,
			Created:  img.Created,
		}
	}

	return result, nil
}

// RemoveImage removes image
func (c *Client) RemoveImage(id string, force, pruneChildren bool) ([]string, error) {
	ctx := context.Background()

	resp, err := c.cli.ImageRemove(ctx, id, client.ImageRemoveOptions{
		Force:         force,
		PruneChildren: pruneChildren,
	})
	if err != nil {
		return nil, fmt.Errorf("remove image: %w", err)
	}

	var deleted []string
	for _, r := range resp.Items {
		if r.Untagged != "" {
			deleted = append(deleted, r.Untagged)
		}
		if r.Deleted != "" {
			deleted = append(deleted, r.Deleted)
		}
	}

	return deleted, nil
}

// PullImage pulls image
func (c *Client) PullImage(ref string) (string, error) {
	ctx := context.Background()

	reader, err := c.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return "", fmt.Errorf("pull image: %w", err)
	}
	defer reader.Close()

	// Wait for pull to complete
	buf := make([]byte, 1024)
	for {
		_, err := reader.Read(buf)
		if err != nil {
			break
		}
	}

	// Get image info
	inspect, err := c.cli.ImageInspect(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("inspect image: %w", err)
	}

	return inspect.ID, nil
}

// ============ Volumes ============

// VolumeInfo volume information
type VolumeInfo struct {
	Name       string
	Driver     string
	Mountpoint string
	Labels     map[string]string
}

// ListVolumes lists volumes
func (c *Client) ListVolumes() ([]VolumeInfo, error) {
	ctx := context.Background()

	volumes, err := c.cli.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}

	result := make([]VolumeInfo, len(volumes.Items))
	for i, vol := range volumes.Items {
		labels := vol.Labels
		if labels == nil {
			labels = make(map[string]string)
		}
		result[i] = VolumeInfo{
			Name:       vol.Name,
			Driver:     vol.Driver,
			Mountpoint: vol.Mountpoint,
			Labels:     labels,
		}
	}

	return result, nil
}

// RemoveVolume removes volume
func (c *Client) RemoveVolume(name string, force bool) error {
	ctx := context.Background()
	if _, err := c.cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: force}); err != nil {
		return fmt.Errorf("remove volume: %w", err)
	}
	return nil
}

// ============ Networks ============

// NetworkInfo network information
type NetworkInfo struct {
	ID     string
	Name   string
	Driver string
}

// ListNetworks lists networks
func (c *Client) ListNetworks() ([]NetworkInfo, error) {
	ctx := context.Background()

	networks, err := c.cli.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}

	result := make([]NetworkInfo, len(networks.Items))
	for i, net := range networks.Items {
		result[i] = NetworkInfo{
			ID:     net.ID,
			Name:   net.Name,
			Driver: net.Driver,
		}
	}

	return result, nil
}

// ============ System ============

// SystemInfo system information
type SystemInfo struct {
	Containers        int
	ContainersRunning int
	ContainersPaused  int
	ContainersStopped int
	Images            int
	Driver            string
	OperatingSystem   string
	Architecture      string
	CPUs              int
	Memory            int64
	ServerVersion     string
	KernelVersion     string
}

// Info gets system information
func (c *Client) Info() (*SystemInfo, error) {
	ctx := context.Background()

	result, err := c.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return nil, fmt.Errorf("get info: %w", err)
	}
	info := result.Info

	return &SystemInfo{
		Containers:        info.Containers,
		ContainersRunning: info.ContainersRunning,
		ContainersPaused:  info.ContainersPaused,
		ContainersStopped: info.ContainersStopped,
		Images:            info.Images,
		Driver:            info.Driver,
		OperatingSystem:   info.OperatingSystem,
		Architecture:      info.Architecture,
		CPUs:              info.NCPU,
		Memory:            info.MemTotal,
		ServerVersion:     info.ServerVersion,
		KernelVersion:     info.KernelVersion,
	}, nil
}

// Version gets version information
func (c *Client) Version() (client.ServerVersionResult, error) {
	ctx := context.Background()
	ver, err := c.cli.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return client.ServerVersionResult{}, fmt.Errorf("get version: %w", err)
	}
	return ver, nil
}
