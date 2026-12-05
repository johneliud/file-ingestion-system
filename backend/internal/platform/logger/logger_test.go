package logger

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

func TestNewFormats(t *testing.T) {
	t.Run("text", func(t *testing.T) {
		var output bytes.Buffer
		log, err := New(config.LogConfig{Level: "INFO", Format: "text"}, &output)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		log.Info("hello", "key", "value")

		text := output.String()
		for _, want := range []string{"level=INFO", "msg=hello", "key=value"} {
			if !strings.Contains(text, want) {
				t.Errorf("output %q does not contain %q", text, want)
			}
		}
	})

	t.Run("JSON", func(t *testing.T) {
		var output bytes.Buffer
		log, err := New(config.LogConfig{Level: "INFO", Format: "json"}, &output)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		log.Info("hello", "key", "value")

		var entry map[string]any
		if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
			t.Fatalf("unmarshal log output: %v", err)
		}
		if entry["level"] != "INFO" {
			t.Errorf("level = %v, want %q", entry["level"], "INFO")
		}
		if entry["msg"] != "hello" {
			t.Errorf("msg = %v, want %q", entry["msg"], "hello")
		}
		if entry["key"] != "value" {
			t.Errorf("key = %v, want %q", entry["key"], "value")
		}
	})
}

func TestNewLevelFiltering(t *testing.T) {
	t.Run("emits all supported levels", func(t *testing.T) {
		var output bytes.Buffer
		log, err := New(config.LogConfig{Level: "DEBUG", Format: "text"}, &output)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		log.Debug("debug message")
		log.Info("info message")
		log.Warn("warn message")
		log.Error("error message")

		text := output.String()
		for _, want := range []string{"level=DEBUG", "level=INFO", "level=WARN", "level=ERROR"} {
			if !strings.Contains(text, want) {
				t.Errorf("output %q does not contain %q", text, want)
			}
		}
	})

	t.Run("filters lower levels", func(t *testing.T) {
		var output bytes.Buffer
		log, err := New(config.LogConfig{Level: "WARN", Format: "text"}, &output)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		log.Debug("debug message")
		log.Info("info message")
		log.Warn("warn message")
		log.Error("error message")

		text := output.String()
		if strings.Contains(text, "debug message") || strings.Contains(text, "info message") {
			t.Errorf("output contains filtered messages: %q", text)
		}
		for _, want := range []string{"level=WARN", "level=ERROR"} {
			if !strings.Contains(text, want) {
				t.Errorf("output %q does not contain %q", text, want)
			}
		}
	})
}

func TestNewRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.LogConfig
		want string
	}{
		{name: "level", cfg: config.LogConfig{Level: "TRACE", Format: "text"}, want: "unsupported log level"},
		{name: "format", cfg: config.LogConfig{Level: "INFO", Format: "xml"}, want: "unsupported log format"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.cfg, io.Discard)
			if err == nil {
				t.Fatalf("New() error = nil, want error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want error containing %q", err, tt.want)
			}
		})
	}
}

func TestNewDefaultsToStdout(t *testing.T) {
	if os.Getenv("LOGGER_STDOUT_HELPER") == "1" {
		log, err := New(config.LogConfig{Level: "INFO", Format: "text"}, nil)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		log.Info("stdout message")
		return
	}

	command := exec.Command(os.Args[0], "-test.run=^TestNewDefaultsToStdout$")
	command.Env = append(os.Environ(), "LOGGER_STDOUT_HELPER=1")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("run stdout helper: %v", err)
	}
	if !strings.Contains(string(output), "stdout message") {
		t.Errorf("stdout output %q does not contain %q", output, "stdout message")
	}
}
