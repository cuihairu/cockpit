// Package logx slog assembly (agent-core ① common capability layer, stdlib only, zero third-party dependencies).
// Bottom-line selection: new code uses logx; existing log.Printf calls are not forcibly migrated
// (architecture doc §8, progressing in batches). Zero business, zero platform branching.
package logx

import (
	"io"
	"log/slog"
	"os"
	"strings"
)

// Options are the assembly parameters. Level defaults to info (invalid values fall back to info); Format defaults to
// text (json for collector integration); Writer defaults to os.Stderr (consistent with where stdlib log
// goes by default).
type Options struct {
	Level  string
	Format string
	Writer io.Writer
}

// Setup assembles a *slog.Logger from the parameters.
func Setup(o Options) *slog.Logger {
	w := o.Writer
	if w == nil {
		w = os.Stderr
	}
	hopts := &slog.HandlerOptions{Level: ParseLevel(o.Level)}
	var h slog.Handler
	if strings.EqualFold(strings.TrimSpace(o.Format), "json") {
		h = slog.NewJSONHandler(w, hopts)
	} else {
		h = slog.NewTextHandler(w, hopts)
	}
	return slog.New(h)
}

// SetupDefault assembles and switches the slog default logger (consumers of the log/slog top-level
// convenience functions and of slog.Default() all take effect together).
func SetupDefault(o Options) *slog.Logger {
	l := Setup(o)
	slog.SetDefault(l)
	return l
}

// ParseLevel parses the log level string (case-insensitive; debug/info/warn/error,
// empty and invalid values fall back to info -- the assembly surface prefers degradation over crashing).
func ParseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
