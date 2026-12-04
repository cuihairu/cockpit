package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// spaHandler returns the static file handler, or an API hint when StaticDir is not configured
func (s *Server) spaHandler() http.Handler {
	staticDir := s.staticDir()
	if staticDir == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]string{
				"message": "Cockpit API server is running. Set STATIC_DIR to serve the web UI.",
			})
		})
	}

	fileServer := http.FileServer(http.Dir(staticDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		// Skip API and WebSocket paths
		if strings.HasPrefix(path, "/api/") || path == "/ws" {
			http.NotFound(w, r)
			return
		}

		// Clean the path to prevent directory traversal
		cleanPath := filepath.Clean(strings.TrimPrefix(path, "/"))
		if cleanPath == "." || cleanPath == ".." {
			cleanPath = "index.html"
		}

		fsPath := filepath.Join(staticDir, cleanPath)
		if info, err := os.Stat(fsPath); err == nil && !info.IsDir() {
			// index.html is not cached (SPA entry point; once the hash changes the old page is dead)
			if cleanPath == "index.html" {
				w.Header().Set("Cache-Control", "no-cache")
			}
			fileServer.ServeHTTP(w, r)
			return
		}

		// SPA fallback: if the file does not exist, return index.html (uncached)
		w.Header().Set("Cache-Control", "no-cache")
		r.URL.Path = "/"
		fileServer.ServeHTTP(w, r)
	})
}

// staticDir returns the static file directory, preferring the environment variable, then the config file
func (s *Server) staticDir() string {
	if dir := os.Getenv("STATIC_DIR"); dir != "" {
		return dir
	}
	if s.cfg != nil && s.cfg.Server != nil && s.cfg.Server.StaticDir != "" {
		return s.cfg.Server.StaticDir
	}
	return ""
}
