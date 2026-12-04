package detector

import (
	"net"
	"os"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

func init() {
	Register(&DockerDetector{})
}

// dockerSocketCandidates are the common socket paths. They are a package-level variable only so tests
// can inject them (cov_* tests point at a temporary socket); the defaults are the production values.
var dockerSocketCandidates = []string{
	"/var/run/docker.sock",
	"/run/docker.sock",
}

// DockerDetector is the Docker API detector
type DockerDetector struct{}

// Name returns the detector name
func (d *DockerDetector) Name() string {
	return "docker-api"
}

// Priority is the detection priority
func (d *DockerDetector) Priority() int {
	return 20
}

// Detect detects the Docker API
func (d *DockerDetector) Detect() (*protocol.Capability, error) {
	// 1. Check the environment variable (accepts both the standard unix:// form and a bare socket path)
	if raw := os.Getenv("DOCKER_HOST"); raw != "" {
		socketPath, endpoint := normalizeUnixHost(raw)
		if d.testSocket(socketPath) {
			return &protocol.Capability{
				Type:     "docker-api",
				Endpoint: endpoint,
			}, nil
		}
		return nil, nil
	}

	// 2. Try the common socket paths
	for _, path := range dockerSocketCandidates {
		if d.testSocket(path) {
			return &protocol.Capability{
				Type:     "docker-api",
				Endpoint: "unix://" + path,
			}, nil
		}
	}
	return nil, nil
}

// normalizeUnixHost normalizes a DOCKER_HOST value into (socket path, endpoint):
//
//	unix:///run/docker.sock → ("/run/docker.sock", "unix:///run/docker.sock")
//	/run/docker.sock        → ("/run/docker.sock", "unix:///run/docker.sock")
//
// endpoint always carries the unix:// prefix: the docker library's WithHost requires a scheme,
// and passing a bare path straight in fails to parse. Remote forms such as tcp:// are not detected here.
func normalizeUnixHost(raw string) (string, string) {
	if strings.HasPrefix(raw, "unix://") {
		path := strings.TrimPrefix(raw, "unix://")
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		return path, "unix://" + path
	}
	return raw, "unix://" + raw
}

// testSocket tests whether the Docker socket is connectable
func (d *DockerDetector) testSocket(path string) bool {
	// check that the file exists
	if _, err := os.Stat(path); err != nil {
		return false
	}

	// try to connect
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return false
	}
	conn.Close()

	return true
}
