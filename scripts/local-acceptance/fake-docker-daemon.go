//go:build acceptance

// fake-docker-daemon simulates a minimal subset of the Docker Engine API over a
// unix socket, for use by the Cockpit Compose Stack local acceptance runs (scripts/local-acceptance/README.md).
//
// It only implements the endpoints the stack provider / docker provider need:
//
//	GET /_ping                 liveness probe (returns an API-Version header)
//	GET /version               version negotiation
//	GET /containers/json       container list (aggregates the *.json files in the state dir)
//
// Container state is written to the state dir by the fake-docker CLI on up/down (one
// <project>.json per compose project, whose content is a container array), so the
// "after compose up, stack.status can see the containers" linkage runs for real.
//
// Environment variables:
//
//	FAKE_DOCKER_SOCK         unix socket path (required)
//	FAKE_COMPOSE_STATE_DIR   container state dir (required)
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const fakeAPIVersion = "1.51"

func main() {
	sock := os.Getenv("FAKE_DOCKER_SOCK")
	stateDir := os.Getenv("FAKE_COMPOSE_STATE_DIR")
	if sock == "" || stateDir == "" {
		fmt.Fprintln(os.Stderr, "fake-docker-daemon: FAKE_DOCKER_SOCK and FAKE_COMPOSE_STATE_DIR are required")
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "fake-docker-daemon: mkdir: %v\n", err)
		os.Exit(1)
	}
	if err := os.Remove(sock); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "fake-docker-daemon: remove old socket: %v\n", err)
		os.Exit(1)
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake-docker-daemon: listen: %v\n", err)
		os.Exit(1)
	}
	// the docker client connects as the current user, so the socket must be readable/writable
	if err := os.Chmod(sock, 0o666); err != nil {
		fmt.Fprintf(os.Stderr, "fake-docker-daemon: chmod socket: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("fake-docker-daemon listening on %s (state: %s)\n", sock, stateDir)

	handler := func(w http.ResponseWriter, r *http.Request) {
		p := stripAPIVersion(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch p {
		case "/_ping":
			w.Header().Set("API-Version", fakeAPIVersion)
			w.Header().Set("Ostype", "linux")
			w.Header().Set("Builder-Version", "2")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK"))
		case "/version":
			writeJSON(w, map[string]interface{}{
				"Version":       "27.3.1-fake",
				"ApiVersion":    fakeAPIVersion,
				"MinAPIVersion": "1.24",
				"Os":            "linux",
				"Arch":          "amd64",
				"Components": []map[string]interface{}{
					{"Name": "Engine", "Version": "27.3.1-fake"},
				},
			})
		case "/info":
			writeJSON(w, map[string]interface{}{
				"ID":            "fake-daemon",
				"Name":          "cockpit-acceptance",
				"OSType":        "linux",
				"ServerVersion": "27.3.1-fake",
			})
		case "/containers/json":
			listContainers(w, stateDir, r.URL.Query().Get("all") == "true" || r.URL.Query().Get("all") == "1")
		default:
			http.Error(w, `{"message":"fake-daemon: not implemented: `+p+`"}`, http.StatusNotFound)
		}
	}
	if err := http.Serve(ln, http.HandlerFunc(handler)); err != nil {
		fmt.Fprintf(os.Stderr, "fake-docker-daemon: serve: %v\n", err)
		os.Exit(1)
	}
}

// stripAPIVersion strips the /v1.xx prefix produced by moby client version negotiation
func stripAPIVersion(p string) string {
	if strings.HasPrefix(p, "/v") {
		if i := strings.Index(p[1:], "/"); i >= 0 {
			return p[i+1:]
		}
	}
	return p
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(v)
}

// listContainers aggregates the <project>.json files in the state dir (each file is a container array).
// When all=false it returns only containers with State=running.
func listContainers(w http.ResponseWriter, stateDir string, all bool) {
	files, err := filepath.Glob(filepath.Join(stateDir, "*.json"))
	if err != nil {
		http.Error(w, `{"message":"fake-daemon: list state: `+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}
	sort.Strings(files)
	out := make([]map[string]interface{}, 0)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var items []map[string]interface{}
		if err := json.Unmarshal(raw, &items); err != nil {
			fmt.Fprintf(os.Stderr, "fake-docker-daemon: bad state file %s: %v\n", f, err)
			continue
		}
		for _, it := range items {
			if !all {
				if state, _ := it["State"].(string); state != "running" {
					continue
				}
			}
			out = append(out, it)
		}
	}
	writeJSON(w, out)
}
