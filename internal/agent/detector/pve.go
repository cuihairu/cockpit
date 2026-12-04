package detector

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"os"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

func init() {
	Register(&PVEDetector{})
}

// pveDefaultEndpoints are the candidate addresses when PVE_URL is unset. They are package-level variables
// only so tests can inject them (cov_* tests point at an httptest server); the defaults are the production values.
var pveDefaultEndpoints = []string{
	"https://127.0.0.1:8006",
	"https://192.168.1.10:8006",
	"https://192.168.0.10:8006",
}

// PVEDetector is the PVE API detector
type PVEDetector struct{}

// Name returns the detector name
func (d *PVEDetector) Name() string {
	return "pve-api"
}

// Priority is the detection priority
func (d *PVEDetector) Priority() int {
	return 10
}

// Detect detects the PVE API
func (d *PVEDetector) Detect() (*protocol.Capability, error) {
	// 1. check the environment variable
	url := os.Getenv("PVE_URL")
	if url == "" {
		// try common intranet addresses
		for _, candidate := range pveDefaultEndpoints {
			if d.testAPI(candidate) {
				return &protocol.Capability{
					Type:     "pve-api",
					Endpoint: candidate,
					Version:  "detected",
				}, nil
			}
		}
		return nil, nil
	}

	// 2. test the specified URL
	if d.testAPI(url) {
		// fetch the version info
		version := d.getVersion(url)
		return &protocol.Capability{
			Type:     "pve-api",
			Endpoint: url,
			Version:  version,
		}, nil
	}

	return nil, nil
}

// testAPI checks whether the PVE API is reachable
func (d *PVEDetector) testAPI(url string) bool {
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	resp, err := client.Get(url + "/api2/json/version")
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	return resp.StatusCode == 200
}

// getVersion fetches the PVE version
func (d *PVEDetector) getVersion(url string) string {
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	resp, err := client.Get(url + "/api2/json/version")
	if err != nil {
		return "unknown"
	}
	defer resp.Body.Close()

	var result struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "unknown"
	}

	return result.Data.Version
}
