package logger

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// New creates a logger using the supplied shared logging configuration.
// A nil writer uses stdout.
func New(cfg config.LogConfig, writer io.Writer) (*slog.Logger, error) {
	level, err := slogLevel(cfg.Level)
	if err != nil {
		return nil, err
	}

	format := strings.ToLower(strings.TrimSpace(cfg.Format))
	if writer == nil {
		writer = os.Stdout
	}

	options := &slog.HandlerOptions{Level: level}
	switch format {
	case "text":
		return slog.New(slog.NewTextHandler(writer, options)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(writer, options)), nil
	default:
		return nil, fmt.Errorf("unsupported log format %q: must be text or json", cfg.Format)
	}
}

func slogLevel(value string) (slog.Level, error) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "DEBUG":
		return slog.LevelDebug, nil
	case "INFO":
		return slog.LevelInfo, nil
	case "WARN":
		return slog.LevelWarn, nil
	case "ERROR":
		return slog.LevelError, nil
	default:
		return 0, errors.New("unsupported log level: must be DEBUG, INFO, WARN, or ERROR")
	}
}
