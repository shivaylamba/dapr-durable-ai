// Package logx configures structured logging.
package logx

import (
	"log/slog"
	"os"
	"strings"
)

// Setup installs a JSON slog handler tagged with the service name and returns it.
func Setup(service string) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(os.Getenv("LOG_LEVEL")) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	l := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})).With("service", service)
	slog.SetDefault(l)
	return l
}
