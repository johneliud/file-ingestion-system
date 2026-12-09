package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	testDatabaseURL = "postgres://localhost/file_ingestion?sslmode=disable"
	testAuthSecret  = "0123456789abcdef0123456789abcdef"
)

func TestLoadAPI(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("requires environment", func(t *testing.T) {
		_, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, "APP_ENV is required")
	})

	t.Run("requires database URL", func(t *testing.T) {
		t.Setenv(environmentVariable, "test")

		_, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, "DATABASE_URL is required")
	})

	t.Run("requires auth secret", func(t *testing.T) {
		t.Setenv(environmentVariable, "test")
		t.Setenv(databaseURLVariable, testDatabaseURL)
		if err := os.Unsetenv(authSecretVariable); err != nil {
			t.Fatalf("os.Unsetenv(%q) error = %v", authSecretVariable, err)
		}

		_, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, "AUTH_SECRET is required")
	})

	t.Run("uses defaults", func(t *testing.T) {
		setRequiredEnvironment(t, "test")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Shared.Environment != "test" {
			t.Errorf("Environment = %q, want %q", got.Shared.Environment, "test")
		}
		if got.Shared.Database.URL != testDatabaseURL {
			t.Errorf("Database.URL = %q, want %q", got.Shared.Database.URL, testDatabaseURL)
		}
		if got.Shared.Log.Level != defaultLogLevel {
			t.Errorf("Log.Level = %q, want %q", got.Shared.Log.Level, defaultLogLevel)
		}
		if got.Shared.Log.Format != defaultLogFormatText {
			t.Errorf("Log.Format = %q, want %q", got.Shared.Log.Format, defaultLogFormatText)
		}
		if got.Host != defaultAPIHost {
			t.Errorf("Host = %q, want %q", got.Host, defaultAPIHost)
		}
		if got.Port != defaultAPIPort {
			t.Errorf("Port = %d, want %d", got.Port, defaultAPIPort)
		}
		if got.ReadHeaderTimeout != defaultAPIReadHeaderTimeout {
			t.Errorf("ReadHeaderTimeout = %s, want %s", got.ReadHeaderTimeout, defaultAPIReadHeaderTimeout)
		}
		if got.IdleTimeout != defaultAPIIdleTimeout {
			t.Errorf("IdleTimeout = %s, want %s", got.IdleTimeout, defaultAPIIdleTimeout)
		}
		if got.ShutdownTimeout != defaultAPIShutdownTimeout {
			t.Errorf("ShutdownTimeout = %s, want %s", got.ShutdownTimeout, defaultAPIShutdownTimeout)
		}
		if got.Auth.Secret != testAuthSecret {
			t.Errorf("Auth.Secret = %q, want %q", got.Auth.Secret, testAuthSecret)
		}
		if got.Auth.BaseURL != defaultAuthBaseURL {
			t.Errorf("Auth.BaseURL = %q, want %q", got.Auth.BaseURL, defaultAuthBaseURL)
		}
	})

	t.Run("loads supplied values", func(t *testing.T) {
		setRequiredEnvironment(t, "production")
		t.Setenv(apiHostVariable, "127.0.0.1")
		t.Setenv(apiPortVariable, "1024")
		t.Setenv(apiReadHeaderTimeoutVariable, "10s")
		t.Setenv(apiIdleTimeoutVariable, "90s")
		t.Setenv(apiShutdownTimeoutVariable, "45s")
		t.Setenv(authBaseURLVariable, "https://api.example.com")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Host != "127.0.0.1" {
			t.Errorf("Host = %q, want %q", got.Host, "127.0.0.1")
		}
		if got.Port != 1024 {
			t.Errorf("Port = %d, want %d", got.Port, 1024)
		}
		if got.ReadHeaderTimeout != 10*time.Second {
			t.Errorf("ReadHeaderTimeout = %s, want %s", got.ReadHeaderTimeout, 10*time.Second)
		}
		if got.IdleTimeout != 90*time.Second {
			t.Errorf("IdleTimeout = %s, want %s", got.IdleTimeout, 90*time.Second)
		}
		if got.ShutdownTimeout != 45*time.Second {
			t.Errorf("ShutdownTimeout = %s, want %s", got.ShutdownTimeout, 45*time.Second)
		}
		if got.Auth.BaseURL != "https://api.example.com" {
			t.Errorf("Auth.BaseURL = %q, want %q", got.Auth.BaseURL, "https://api.example.com")
		}
		if got.Address() != "127.0.0.1:1024" {
			t.Errorf("Address() = %q, want %q", got.Address(), "127.0.0.1:1024")
		}
	})

	t.Run("accepts boundary ports", func(t *testing.T) {
		for _, port := range []int{1024, 65535} {
			t.Run(strconv.Itoa(port), func(t *testing.T) {
				setRequiredEnvironment(t, "test")
				t.Setenv(apiPortVariable, strconv.Itoa(port))

				got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
				if err != nil {
					t.Fatalf("loadAPI() error = %v", err)
				}
				if got.Port != port {
					t.Errorf("Port = %d, want %d", got.Port, port)
				}
			})
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "empty host", key: apiHostVariable, value: "", want: "API_HOST must not be empty"},
			{name: "non-numeric port", key: apiPortVariable, value: "http", want: "API_PORT must be an integer between 1024 and 65535"},
			{name: "port below range", key: apiPortVariable, value: "1023", want: "API_PORT must be an integer between 1024 and 65535"},
			{name: "port above range", key: apiPortVariable, value: "65536", want: "API_PORT must be an integer between 1024 and 65535"},
			{name: "invalid read header timeout", key: apiReadHeaderTimeoutVariable, value: "soon", want: "API_READ_HEADER_TIMEOUT must be a positive duration"},
			{name: "zero read header timeout", key: apiReadHeaderTimeoutVariable, value: "0s", want: "API_READ_HEADER_TIMEOUT must be a positive duration"},
			{name: "invalid idle timeout", key: apiIdleTimeoutVariable, value: "soon", want: "API_IDLE_TIMEOUT must be a positive duration"},
			{name: "negative idle timeout", key: apiIdleTimeoutVariable, value: "-1s", want: "API_IDLE_TIMEOUT must be a positive duration"},
			{name: "invalid shutdown timeout", key: apiShutdownTimeoutVariable, value: "soon", want: "API_SHUTDOWN_TIMEOUT must be a positive duration"},
			{name: "zero shutdown timeout", key: apiShutdownTimeoutVariable, value: "0s", want: "API_SHUTDOWN_TIMEOUT must be a positive duration"},
			{name: "negative shutdown timeout", key: apiShutdownTimeoutVariable, value: "-1s", want: "API_SHUTDOWN_TIMEOUT must be a positive duration"},
			{name: "short auth secret", key: authSecretVariable, value: "too-short", want: "AUTH_SECRET must be exactly 32 bytes"},
			{name: "long auth secret", key: authSecretVariable, value: testAuthSecret + "x", want: "AUTH_SECRET must be exactly 32 bytes"},
			{name: "empty auth secret", key: authSecretVariable, value: "", want: "AUTH_SECRET must be exactly 32 bytes"},
			{name: "relative auth base URL", key: authBaseURLVariable, value: "/auth", want: "AUTH_BASE_URL must be an absolute http or https URL with a host"},
			{name: "hostless auth base URL", key: authBaseURLVariable, value: "https:///auth", want: "AUTH_BASE_URL must be an absolute http or https URL with a host"},
			{name: "port-only auth base URL", key: authBaseURLVariable, value: "http://:8080", want: "AUTH_BASE_URL must be an absolute http or https URL with a host"},
			{name: "unsupported auth base URL scheme", key: authBaseURLVariable, value: "ftp://example.com", want: "AUTH_BASE_URL must be an absolute http or https URL with a host"},
			{name: "out-of-range auth base URL port", key: authBaseURLVariable, value: "http://example.com:99999", want: "AUTH_BASE_URL port must be between 1 and 65535"},
			{name: "empty auth base URL", key: authBaseURLVariable, value: "", want: "AUTH_BASE_URL must be an absolute http or https URL with a host"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				setRequiredEnvironment(t, "test")
				t.Setenv(tt.key, tt.value)

				_, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.want)
			})
		}
	})
}

func TestLoadWorker(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("requires environment", func(t *testing.T) {
		_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, "APP_ENV is required")
	})

	t.Run("does not require auth settings", func(t *testing.T) {
		t.Setenv(environmentVariable, "test")
		t.Setenv(databaseURLVariable, testDatabaseURL)
		if err := os.Unsetenv(authSecretVariable); err != nil {
			t.Fatalf("os.Unsetenv(%q) error = %v", authSecretVariable, err)
		}
		if err := os.Unsetenv(authBaseURLVariable); err != nil {
			t.Fatalf("os.Unsetenv(%q) error = %v", authBaseURLVariable, err)
		}

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Concurrency != defaultWorkerConcurrency {
			t.Errorf("Concurrency = %d, want %d", got.Concurrency, defaultWorkerConcurrency)
		}
	})

	t.Run("uses default concurrency", func(t *testing.T) {
		setRequiredEnvironment(t, "test")

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Shared.Database.URL != testDatabaseURL {
			t.Errorf("Database.URL = %q, want %q", got.Shared.Database.URL, testDatabaseURL)
		}
		if got.Shared.Log.Level != defaultLogLevel {
			t.Errorf("Log.Level = %q, want %q", got.Shared.Log.Level, defaultLogLevel)
		}
		if got.Shared.Log.Format != defaultLogFormatText {
			t.Errorf("Log.Format = %q, want %q", got.Shared.Log.Format, defaultLogFormatText)
		}
		if got.Concurrency != defaultWorkerConcurrency {
			t.Errorf("Concurrency = %d, want %d", got.Concurrency, defaultWorkerConcurrency)
		}
	})

	t.Run("loads supplied concurrency", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		t.Setenv(workerConcurrencyVariable, "4")

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Concurrency != 4 {
			t.Errorf("Concurrency = %d, want %d", got.Concurrency, 4)
		}
	})

	t.Run("rejects invalid concurrency", func(t *testing.T) {
		for _, value := range []string{"0", "-1", "many"} {
			t.Run(value, func(t *testing.T) {
				setRequiredEnvironment(t, "test")
				t.Setenv(workerConcurrencyVariable, value)

				_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, "WORKER_CONCURRENCY must be an integer greater than zero")
			})
		}
	})
}

func TestLoadLoggingConfig(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("uses JSON format by default in production", func(t *testing.T) {
		setRequiredEnvironment(t, "production")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Shared.Log.Format != defaultLogFormatJSON {
			t.Errorf("Log.Format = %q, want %q", got.Shared.Log.Format, defaultLogFormatJSON)
		}
	})

	t.Run("loads supplied values", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		t.Setenv(logLevelVariable, "debug")
		t.Setenv(logFormatVariable, "JSON")

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Shared.Log.Level != "DEBUG" {
			t.Errorf("Log.Level = %q, want %q", got.Shared.Log.Level, "DEBUG")
		}
		if got.Shared.Log.Format != defaultLogFormatJSON {
			t.Errorf("Log.Format = %q, want %q", got.Shared.Log.Format, defaultLogFormatJSON)
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "unsupported level", key: logLevelVariable, value: "TRACE", want: "LOG_LEVEL must be one of DEBUG, INFO, WARN, ERROR"},
			{name: "empty level", key: logLevelVariable, value: "", want: "LOG_LEVEL must be one of DEBUG, INFO, WARN, ERROR"},
			{name: "unsupported format", key: logFormatVariable, value: "xml", want: "LOG_FORMAT must be one of text, json"},
			{name: "empty format", key: logFormatVariable, value: "", want: "LOG_FORMAT must be one of text, json"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				setRequiredEnvironment(t, "test")
				t.Setenv(tt.key, tt.value)

				_, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.want)
			})
		}
	})
}

func TestLoadEnvFile(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("loads values when environment variables are not set", func(t *testing.T) {
		envFile := writeEnvFile(t, "APP_ENV=from-file\nAPI_PORT=9090\nDATABASE_URL=postgres://from-file/file_ingestion\nAUTH_SECRET="+testAuthSecret+"\nLOG_LEVEL=WARN\nLOG_FORMAT=json\n")

		got, err := loadAPI(envFile)
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Shared.Environment != "from-file" {
			t.Errorf("Environment = %q, want %q", got.Shared.Environment, "from-file")
		}
		if got.Shared.Database.URL != "postgres://from-file/file_ingestion" {
			t.Errorf("Database.URL = %q, want value from env file", got.Shared.Database.URL)
		}
		if got.Shared.Log.Level != "WARN" {
			t.Errorf("Log.Level = %q, want %q", got.Shared.Log.Level, "WARN")
		}
		if got.Shared.Log.Format != defaultLogFormatJSON {
			t.Errorf("Log.Format = %q, want %q", got.Shared.Log.Format, defaultLogFormatJSON)
		}
		if got.Auth.Secret != testAuthSecret {
			t.Errorf("Auth.Secret = %q, want value from env file", got.Auth.Secret)
		}
		if got.Port != 9090 {
			t.Errorf("Port = %d, want %d", got.Port, 9090)
		}
	})

	t.Run("process environment takes precedence", func(t *testing.T) {
		envFile := writeEnvFile(t, "APP_ENV=from-file\nAPI_PORT=9090\nDATABASE_URL=postgres://from-file/file_ingestion\nAUTH_SECRET="+testAuthSecret+"\nLOG_LEVEL=WARN\nLOG_FORMAT=json\n")
		t.Setenv(environmentVariable, "from-process")
		t.Setenv(apiPortVariable, "8081")
		t.Setenv(databaseURLVariable, "postgres://from-process/file_ingestion")
		t.Setenv(authSecretVariable, "abcdef0123456789abcdef0123456789")
		t.Setenv(logLevelVariable, "ERROR")
		t.Setenv(logFormatVariable, "text")

		got, err := loadAPI(envFile)
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Shared.Environment != "from-process" {
			t.Errorf("Environment = %q, want %q", got.Shared.Environment, "from-process")
		}
		if got.Shared.Database.URL != "postgres://from-process/file_ingestion" {
			t.Errorf("Database.URL = %q, want value from process environment", got.Shared.Database.URL)
		}
		if got.Shared.Log.Level != "ERROR" {
			t.Errorf("Log.Level = %q, want %q", got.Shared.Log.Level, "ERROR")
		}
		if got.Shared.Log.Format != defaultLogFormatText {
			t.Errorf("Log.Format = %q, want %q", got.Shared.Log.Format, defaultLogFormatText)
		}
		if got.Auth.Secret != "abcdef0123456789abcdef0123456789" {
			t.Errorf("Auth.Secret = %q, want value from process environment", got.Auth.Secret)
		}
		if got.Port != 8081 {
			t.Errorf("Port = %d, want %d", got.Port, 8081)
		}
	})

	t.Run("sanitizes malformed file error", func(t *testing.T) {
		const secret = "super-secret-password"
		envFile := writeEnvFile(t, "DATABASE_URL=\"postgres://user:"+secret+"@localhost/file_ingestion\n")

		_, err := loadAPI(envFile)
		assertErrorContains(t, err, "invalid format")
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error exposed connection secret: %q", err)
		}
	})

	t.Run("reports unreadable file separately", func(t *testing.T) {
		_, err := loadAPI(t.TempDir())
		assertErrorContains(t, err, "could not read file")
	})
}

func clearConfigEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		environmentVariable,
		apiHostVariable,
		apiPortVariable,
		apiReadHeaderTimeoutVariable,
		apiIdleTimeoutVariable,
		apiShutdownTimeoutVariable,
		authSecretVariable,
		authBaseURLVariable,
		databaseURLVariable,
		logLevelVariable,
		logFormatVariable,
		workerConcurrencyVariable,
	} {
		key := key
		value, exists := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("os.Unsetenv(%q) error = %v", key, err)
		}
		t.Cleanup(func() {
			if exists {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func setRequiredEnvironment(t *testing.T, environment string) {
	t.Helper()
	t.Setenv(environmentVariable, environment)
	t.Setenv(databaseURLVariable, testDatabaseURL)
	t.Setenv(authSecretVariable, testAuthSecret)
}

func writeEnvFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	return path
}

func assertErrorContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want error containing %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want error containing %q", err, want)
	}
}
