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

	testStorageEndpoint  = "127.0.0.1:9000"
	testStorageAccessKey = "minioadmin"
	testStorageSecretKey = "minioadmin"
	testStorageBucket    = "documents"

	testOpenRouterAPIKey = "test-openrouter-api-key"
	testOpenRouterModel  = "test-openrouter-model"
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

	t.Run("requires storage configuration", func(t *testing.T) {
		tests := []struct {
			name string
			key  string
		}{
			{name: "endpoint", key: storageEndpointVariable},
			{name: "access key", key: storageAccessKeyVariable},
			{name: "secret key", key: storageSecretKeyVariable},
			{name: "bucket", key: storageBucketVariable},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				clearConfigEnvironment(t)
				setRequiredEnvironment(t, "test")
				if err := os.Unsetenv(tt.key); err != nil {
					t.Fatalf("os.Unsetenv(%q) error = %v", tt.key, err)
				}

				_, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.key+" is required")
			})
		}
	})

	t.Run("uses storage defaults", func(t *testing.T) {
		setRequiredEnvironment(t, "test")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Storage.MaxUploadBytes != defaultStorageMaxUploadBytes {
			t.Errorf("Storage.MaxUploadBytes = %d, want %d", got.Storage.MaxUploadBytes, defaultStorageMaxUploadBytes)
		}
		if got.Storage.MaxUploadBytes != 26214400 {
			t.Errorf("Storage.MaxUploadBytes = %d, want 26214400 (25 MiB)", got.Storage.MaxUploadBytes)
		}
		if got.Storage.UploadStaleAfter != defaultStorageUploadStaleAfter {
			t.Errorf("Storage.UploadStaleAfter = %s, want %s", got.Storage.UploadStaleAfter, defaultStorageUploadStaleAfter)
		}
		if got.Storage.UseSSL {
			t.Errorf("Storage.UseSSL = true, want false")
		}
	})

	t.Run("loads supplied storage values", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		t.Setenv(storageEndpointVariable, "storage.example.com:9000")
		t.Setenv(storageUseSSLVariable, "true")
		t.Setenv(storageMaxUploadBytesVariable, "1048576")
		t.Setenv(storageUploadStaleAfterVariable, "30m")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Storage.Endpoint != "storage.example.com:9000" {
			t.Errorf("Storage.Endpoint = %q, want %q", got.Storage.Endpoint, "storage.example.com:9000")
		}
		if got.Storage.AccessKey != testStorageAccessKey {
			t.Errorf("Storage.AccessKey = %q, want %q", got.Storage.AccessKey, testStorageAccessKey)
		}
		if got.Storage.SecretKey != testStorageSecretKey {
			t.Errorf("Storage.SecretKey = %q, want %q", got.Storage.SecretKey, testStorageSecretKey)
		}
		if got.Storage.Bucket != testStorageBucket {
			t.Errorf("Storage.Bucket = %q, want %q", got.Storage.Bucket, testStorageBucket)
		}
		if !got.Storage.UseSSL {
			t.Errorf("Storage.UseSSL = false, want true")
		}
		if got.Storage.MaxUploadBytes != 1048576 {
			t.Errorf("Storage.MaxUploadBytes = %d, want %d", got.Storage.MaxUploadBytes, 1048576)
		}
		if got.Storage.UploadStaleAfter != 30*time.Minute {
			t.Errorf("Storage.UploadStaleAfter = %s, want %s", got.Storage.UploadStaleAfter, 30*time.Minute)
		}
	})

	t.Run("keeps storage credentials untrimmed", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		t.Setenv(storageAccessKeyVariable, " access-key ")
		t.Setenv(storageSecretKeyVariable, "\tsecret\t")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		if got.Storage.AccessKey != " access-key " {
			t.Errorf("Storage.AccessKey = %q, want %q", got.Storage.AccessKey, " access-key ")
		}
		if got.Storage.SecretKey != "\tsecret\t" {
			t.Errorf("Storage.SecretKey = %q, want %q", got.Storage.SecretKey, "\tsecret\t")
		}
	})

	t.Run("rejects invalid storage values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "schemed endpoint", key: storageEndpointVariable, value: "http://127.0.0.1:9000", want: "STORAGE_ENDPOINT must be a host and port without a scheme, for example 127.0.0.1:9000"},
			{name: "endpoint without port", key: storageEndpointVariable, value: "127.0.0.1", want: "STORAGE_ENDPOINT must be a host and port, for example 127.0.0.1:9000"},
			{name: "endpoint without host", key: storageEndpointVariable, value: ":9000", want: "STORAGE_ENDPOINT must be a host and port, for example 127.0.0.1:9000"},
			{name: "non-numeric endpoint port", key: storageEndpointVariable, value: "127.0.0.1:http", want: "STORAGE_ENDPOINT port must be between 1 and 65535"},
			{name: "zero endpoint port", key: storageEndpointVariable, value: "127.0.0.1:0", want: "STORAGE_ENDPOINT port must be between 1 and 65535"},
			{name: "endpoint port above range", key: storageEndpointVariable, value: "127.0.0.1:65536", want: "STORAGE_ENDPOINT port must be between 1 and 65535"},
			{name: "empty endpoint", key: storageEndpointVariable, value: "", want: "STORAGE_ENDPOINT must not be empty"},
			{name: "blank endpoint", key: storageEndpointVariable, value: "   ", want: "STORAGE_ENDPOINT must not be empty"},
			{name: "empty access key", key: storageAccessKeyVariable, value: "", want: "STORAGE_ACCESS_KEY must not be empty"},
			{name: "blank access key", key: storageAccessKeyVariable, value: "   ", want: "STORAGE_ACCESS_KEY must not be empty"},
			{name: "empty secret key", key: storageSecretKeyVariable, value: "", want: "STORAGE_SECRET_KEY must not be empty"},
			{name: "blank secret key", key: storageSecretKeyVariable, value: "\t", want: "STORAGE_SECRET_KEY must not be empty"},
			{name: "empty bucket", key: storageBucketVariable, value: "", want: "STORAGE_BUCKET must not be empty"},
			{name: "blank bucket", key: storageBucketVariable, value: "  ", want: "STORAGE_BUCKET must not be empty"},
			{name: "non-boolean SSL flag", key: storageUseSSLVariable, value: "yes", want: "STORAGE_USE_SSL must be true or false"},
			{name: "empty SSL flag", key: storageUseSSLVariable, value: "", want: "STORAGE_USE_SSL must be true or false"},
			{name: "non-numeric upload size", key: storageMaxUploadBytesVariable, value: "25MiB", want: "STORAGE_MAX_UPLOAD_BYTES must be a positive number of bytes"},
			{name: "zero upload size", key: storageMaxUploadBytesVariable, value: "0", want: "STORAGE_MAX_UPLOAD_BYTES must be a positive number of bytes"},
			{name: "negative upload size", key: storageMaxUploadBytesVariable, value: "-1", want: "STORAGE_MAX_UPLOAD_BYTES must be a positive number of bytes"},
			{name: "invalid stale after", key: storageUploadStaleAfterVariable, value: "soon", want: "STORAGE_UPLOAD_STALE_AFTER must be a positive duration"},
			{name: "zero stale after", key: storageUploadStaleAfterVariable, value: "0s", want: "STORAGE_UPLOAD_STALE_AFTER must be a positive duration"},
			{name: "negative stale after", key: storageUploadStaleAfterVariable, value: "-5m", want: "STORAGE_UPLOAD_STALE_AFTER must be a positive duration"},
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

func TestLoadExtractionConfig(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("uses specification defaults", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		setRequiredSummarization(t)

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Extraction.Timeout != defaultExtractionTimeout {
			t.Errorf("Extraction.Timeout = %s, want %s", got.Extraction.Timeout, defaultExtractionTimeout)
		}
		if got.Extraction.MaxPDFBytes != 26214400 {
			t.Errorf("Extraction.MaxPDFBytes = %d, want 26214400 (25 MiB)", got.Extraction.MaxPDFBytes)
		}
		if got.Extraction.MaxPages != 1000 {
			t.Errorf("Extraction.MaxPages = %d, want 1000", got.Extraction.MaxPages)
		}
	})

	t.Run("loads supplied values", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		setRequiredSummarization(t)
		t.Setenv(extractionTimeoutVariable, "30s")
		t.Setenv(extractionMaxPDFBytesVariable, "1048576")
		t.Setenv(extractionMaxPagesVariable, "250")

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Extraction.Timeout != 30*time.Second {
			t.Errorf("Extraction.Timeout = %s, want %s", got.Extraction.Timeout, 30*time.Second)
		}
		if got.Extraction.MaxPDFBytes != 1048576 {
			t.Errorf("Extraction.MaxPDFBytes = %d, want 1048576", got.Extraction.MaxPDFBytes)
		}
		if got.Extraction.MaxPages != 250 {
			t.Errorf("Extraction.MaxPages = %d, want 250", got.Extraction.MaxPages)
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "invalid timeout", key: extractionTimeoutVariable, value: "soon", want: "EXTRACTION_TIMEOUT must be a positive duration"},
			{name: "zero timeout", key: extractionTimeoutVariable, value: "0s", want: "EXTRACTION_TIMEOUT must be a positive duration"},
			{name: "negative timeout", key: extractionTimeoutVariable, value: "-5s", want: "EXTRACTION_TIMEOUT must be a positive duration"},
			{name: "non-numeric pdf bytes", key: extractionMaxPDFBytesVariable, value: "25MiB", want: "EXTRACTION_MAX_PDF_BYTES must be a positive number of bytes"},
			{name: "zero pdf bytes", key: extractionMaxPDFBytesVariable, value: "0", want: "EXTRACTION_MAX_PDF_BYTES must be a positive number of bytes"},
			{name: "negative pdf bytes", key: extractionMaxPDFBytesVariable, value: "-1", want: "EXTRACTION_MAX_PDF_BYTES must be a positive number of bytes"},
			{name: "non-numeric pages", key: extractionMaxPagesVariable, value: "many", want: "EXTRACTION_MAX_PAGES must be an integer greater than zero"},
			{name: "zero pages", key: extractionMaxPagesVariable, value: "0", want: "EXTRACTION_MAX_PAGES must be an integer greater than zero"},
			{name: "negative pages", key: extractionMaxPagesVariable, value: "-1", want: "EXTRACTION_MAX_PAGES must be an integer greater than zero"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				setRequiredEnvironment(t, "test")
				t.Setenv(tt.key, tt.value)

				_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.want)
			})
		}
	})
}

func TestLoadJobsConfig(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("uses specification defaults", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		setRequiredSummarization(t)

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		want := JobsConfig{
			MaxAttempts:          3,
			LeaseDuration:        2 * time.Minute,
			LeaseRenewalInterval: 30 * time.Second,
			FirstRetryDelay:      30 * time.Second,
			SecondRetryDelay:     2 * time.Minute,
			RecoveryInterval:     30 * time.Second,
			RecoveryBatchSize:    50,
		}
		if got.Shared.Jobs != want {
			t.Errorf("Shared.Jobs = %+v, want %+v", got.Shared.Jobs, want)
		}
	})

	t.Run("loads supplied values in the API process", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		t.Setenv(jobMaxAttemptsVariable, "5")
		t.Setenv(jobLeaseDurationVariable, "5m")
		t.Setenv(jobLeaseRenewalIntervalVariable, "20s")
		t.Setenv(jobFirstRetryDelayVariable, "1m")
		t.Setenv(jobSecondRetryDelayVariable, "10m")
		t.Setenv(jobRecoveryIntervalVariable, "15s")
		t.Setenv(jobRecoveryBatchSizeVariable, "10")

		got, err := loadAPI(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadAPI() error = %v", err)
		}
		want := JobsConfig{
			MaxAttempts:          5,
			LeaseDuration:        5 * time.Minute,
			LeaseRenewalInterval: 20 * time.Second,
			FirstRetryDelay:      time.Minute,
			SecondRetryDelay:     10 * time.Minute,
			RecoveryInterval:     15 * time.Second,
			RecoveryBatchSize:    10,
		}
		if got.Shared.Jobs != want {
			t.Errorf("Shared.Jobs = %+v, want %+v", got.Shared.Jobs, want)
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "non-numeric attempts", key: jobMaxAttemptsVariable, value: "many", want: "JOB_MAX_ATTEMPTS must be an integer greater than zero"},
			{name: "zero attempts", key: jobMaxAttemptsVariable, value: "0", want: "JOB_MAX_ATTEMPTS must be an integer greater than zero"},
			{name: "negative attempts", key: jobMaxAttemptsVariable, value: "-2", want: "JOB_MAX_ATTEMPTS must be an integer greater than zero"},
			{name: "invalid lease duration", key: jobLeaseDurationVariable, value: "soon", want: "JOB_LEASE_DURATION must be a positive duration"},
			{name: "zero lease duration", key: jobLeaseDurationVariable, value: "0s", want: "JOB_LEASE_DURATION must be a positive duration"},
			{name: "invalid lease renewal interval", key: jobLeaseRenewalIntervalVariable, value: "later", want: "JOB_LEASE_RENEWAL_INTERVAL must be a positive duration"},
			{name: "invalid first retry delay", key: jobFirstRetryDelayVariable, value: "-1s", want: "JOB_FIRST_RETRY_DELAY must be a positive duration"},
			{name: "invalid second retry delay", key: jobSecondRetryDelayVariable, value: "later", want: "JOB_SECOND_RETRY_DELAY must be a positive duration"},
			{name: "invalid recovery interval", key: jobRecoveryIntervalVariable, value: "0m", want: "JOB_RECOVERY_INTERVAL must be a positive duration"},
			{name: "non-numeric recovery batch size", key: jobRecoveryBatchSizeVariable, value: "many", want: "JOB_RECOVERY_BATCH_SIZE must be an integer greater than zero"},
			{name: "zero recovery batch size", key: jobRecoveryBatchSizeVariable, value: "0", want: "JOB_RECOVERY_BATCH_SIZE must be an integer greater than zero"},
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
		setRequiredStorage(t)
		setRequiredSummarization(t)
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

	t.Run("requires storage configuration", func(t *testing.T) {
		tests := []struct {
			name string
			key  string
		}{
			{name: "endpoint", key: storageEndpointVariable},
			{name: "access key", key: storageAccessKeyVariable},
			{name: "secret key", key: storageSecretKeyVariable},
			{name: "bucket", key: storageBucketVariable},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				clearConfigEnvironment(t)
				t.Setenv(environmentVariable, "test")
				t.Setenv(databaseURLVariable, testDatabaseURL)
				setRequiredStorage(t)
				if err := os.Unsetenv(tt.key); err != nil {
					t.Fatalf("os.Unsetenv(%q) error = %v", tt.key, err)
				}

				_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.key+" is required")
			})
		}
	})

	t.Run("loads storage configuration when supplied", func(t *testing.T) {
		clearConfigEnvironment(t)
		t.Setenv(environmentVariable, "test")
		t.Setenv(databaseURLVariable, testDatabaseURL)
		setRequiredStorage(t)
		setRequiredSummarization(t)
		t.Setenv(storageUseSSLVariable, "true")
		t.Setenv(storageMaxUploadBytesVariable, "1048576")
		t.Setenv(storageUploadStaleAfterVariable, "30m")

		got, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		if err != nil {
			t.Fatalf("loadWorker() error = %v", err)
		}
		if got.Storage.Endpoint != testStorageEndpoint {
			t.Errorf("Storage.Endpoint = %q, want %q", got.Storage.Endpoint, testStorageEndpoint)
		}
		if got.Storage.AccessKey != testStorageAccessKey {
			t.Errorf("Storage.AccessKey = %q, want %q", got.Storage.AccessKey, testStorageAccessKey)
		}
		if got.Storage.SecretKey != testStorageSecretKey {
			t.Errorf("Storage.SecretKey = %q, want %q", got.Storage.SecretKey, testStorageSecretKey)
		}
		if got.Storage.Bucket != testStorageBucket {
			t.Errorf("Storage.Bucket = %q, want %q", got.Storage.Bucket, testStorageBucket)
		}
		if !got.Storage.UseSSL {
			t.Errorf("Storage.UseSSL = false, want true")
		}
		if got.Storage.MaxUploadBytes != 1048576 {
			t.Errorf("Storage.MaxUploadBytes = %d, want %d", got.Storage.MaxUploadBytes, 1048576)
		}
		if got.Storage.UploadStaleAfter != 30*time.Minute {
			t.Errorf("Storage.UploadStaleAfter = %s, want %s", got.Storage.UploadStaleAfter, 30*time.Minute)
		}
	})

	t.Run("rejects partially supplied storage configuration", func(t *testing.T) {
		clearConfigEnvironment(t)
		t.Setenv(environmentVariable, "test")
		t.Setenv(databaseURLVariable, testDatabaseURL)
		clearStorageEnvironment(t)
		t.Setenv(storageBucketVariable, testStorageBucket)

		_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, "STORAGE_ENDPOINT is required")
	})

	t.Run("rejects invalid storage values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "schemed endpoint", key: storageEndpointVariable, value: "https://minio:9000", want: "STORAGE_ENDPOINT must be a host and port without a scheme, for example 127.0.0.1:9000"},
			{name: "empty bucket", key: storageBucketVariable, value: "", want: "STORAGE_BUCKET must not be empty"},
			{name: "blank access key", key: storageAccessKeyVariable, value: " ", want: "STORAGE_ACCESS_KEY must not be empty"},
			{name: "non-boolean SSL flag", key: storageUseSSLVariable, value: "on", want: "STORAGE_USE_SSL must be true or false"},
			{name: "zero upload size", key: storageMaxUploadBytesVariable, value: "0", want: "STORAGE_MAX_UPLOAD_BYTES must be a positive number of bytes"},
			{name: "zero stale after", key: storageUploadStaleAfterVariable, value: "0s", want: "STORAGE_UPLOAD_STALE_AFTER must be a positive duration"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				clearConfigEnvironment(t)
				t.Setenv(environmentVariable, "test")
				t.Setenv(databaseURLVariable, testDatabaseURL)
				setRequiredStorage(t)
				t.Setenv(tt.key, tt.value)

				_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.want)
			})
		}
	})

	t.Run("uses default concurrency", func(t *testing.T) {
		setRequiredEnvironment(t, "test")
		setRequiredSummarization(t)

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
		setRequiredSummarization(t)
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

	t.Run("requires the summarization configuration without leaking the secret", func(t *testing.T) {
		clearConfigEnvironment(t)
		t.Setenv(environmentVariable, "test")
		t.Setenv(databaseURLVariable, testDatabaseURL)
		setRequiredStorage(t)

		_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, openRouterAPIKeyVariable+" is required")

		t.Setenv(openRouterAPIKeyVariable, "   ")
		_, err = loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, openRouterAPIKeyVariable+" must not be empty")

		secretKey := "sk-or-secret-value-must-not-leak"
		t.Setenv(openRouterAPIKeyVariable, secretKey)
		_, err = loadWorker(filepath.Join(t.TempDir(), "missing.env"))
		assertErrorContains(t, err, openRouterModelVariable+" is required")
		if strings.Contains(err.Error(), secretKey) {
			t.Errorf("error = %q, must not carry the api key", err)
		}
	})

	t.Run("rejects invalid summarization values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "relative base url", key: openRouterBaseURLVariable, value: "openrouter.example/api/v1", want: openRouterBaseURLVariable + " must be an absolute http or https URL with a host"},
			{name: "negative timeout", key: openRouterTimeoutVariable, value: "-5s", want: openRouterTimeoutVariable + " must be a positive duration"},
			{name: "zero input tokens", key: openRouterMaxInputTokensVariable, value: "0", want: openRouterMaxInputTokensVariable + " must be an integer greater than zero"},
			{name: "negative output tokens", key: openRouterMaxOutputTokensVariable, value: "-1", want: openRouterMaxOutputTokensVariable + " must be an integer greater than zero"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				clearConfigEnvironment(t)
				t.Setenv(environmentVariable, "test")
				t.Setenv(databaseURLVariable, testDatabaseURL)
				setRequiredStorage(t)
				setRequiredSummarization(t)
				t.Setenv(tt.key, tt.value)

				_, err := loadWorker(filepath.Join(t.TempDir(), "missing.env"))
				assertErrorContains(t, err, tt.want)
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
		setRequiredSummarization(t)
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
		envFile := writeEnvFile(t, "APP_ENV=from-file\nAPI_PORT=9090\nDATABASE_URL=postgres://from-file/file_ingestion\nAUTH_SECRET="+testAuthSecret+"\nLOG_LEVEL=WARN\nLOG_FORMAT=json\nSTORAGE_ENDPOINT=storage.example.com:9000\nSTORAGE_ACCESS_KEY="+testStorageAccessKey+"\nSTORAGE_SECRET_KEY="+testStorageSecretKey+"\nSTORAGE_BUCKET="+testStorageBucket+"\nSTORAGE_MAX_UPLOAD_BYTES=1048576\nSTORAGE_UPLOAD_STALE_AFTER=30m\n")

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
		if got.Storage.Endpoint != "storage.example.com:9000" {
			t.Errorf("Storage.Endpoint = %q, want value from env file", got.Storage.Endpoint)
		}
		if got.Storage.AccessKey != testStorageAccessKey {
			t.Errorf("Storage.AccessKey = %q, want value from env file", got.Storage.AccessKey)
		}
		if got.Storage.Bucket != testStorageBucket {
			t.Errorf("Storage.Bucket = %q, want value from env file", got.Storage.Bucket)
		}
		if got.Storage.MaxUploadBytes != 1048576 {
			t.Errorf("Storage.MaxUploadBytes = %d, want value from env file", got.Storage.MaxUploadBytes)
		}
		if got.Storage.UploadStaleAfter != 30*time.Minute {
			t.Errorf("Storage.UploadStaleAfter = %s, want value from env file", got.Storage.UploadStaleAfter)
		}
	})

	t.Run("process environment takes precedence", func(t *testing.T) {
		envFile := writeEnvFile(t, "APP_ENV=from-file\nAPI_PORT=9090\nDATABASE_URL=postgres://from-file/file_ingestion\nAUTH_SECRET="+testAuthSecret+"\nLOG_LEVEL=WARN\nLOG_FORMAT=json\nSTORAGE_ENDPOINT=storage.example.com:9000\nSTORAGE_ACCESS_KEY="+testStorageAccessKey+"\nSTORAGE_SECRET_KEY="+testStorageSecretKey+"\nSTORAGE_BUCKET="+testStorageBucket+"\n")
		t.Setenv(environmentVariable, "from-process")
		t.Setenv(apiPortVariable, "8081")
		t.Setenv(databaseURLVariable, "postgres://from-process/file_ingestion")
		t.Setenv(authSecretVariable, "abcdef0123456789abcdef0123456789")
		t.Setenv(logLevelVariable, "ERROR")
		t.Setenv(logFormatVariable, "text")
		t.Setenv(storageEndpointVariable, "127.0.0.1:9000")
		t.Setenv(storageBucketVariable, "from-process")
		t.Setenv(storageMaxUploadBytesVariable, "2048")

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
		if got.Storage.Endpoint != "127.0.0.1:9000" {
			t.Errorf("Storage.Endpoint = %q, want value from process environment", got.Storage.Endpoint)
		}
		if got.Storage.Bucket != "from-process" {
			t.Errorf("Storage.Bucket = %q, want value from process environment", got.Storage.Bucket)
		}
		if got.Storage.MaxUploadBytes != 2048 {
			t.Errorf("Storage.MaxUploadBytes = %d, want value from process environment", got.Storage.MaxUploadBytes)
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
		storageEndpointVariable,
		storageAccessKeyVariable,
		storageSecretKeyVariable,
		storageBucketVariable,
		storageUseSSLVariable,
		storageMaxUploadBytesVariable,
		storageUploadStaleAfterVariable,
		databaseURLVariable,
		logLevelVariable,
		logFormatVariable,
		workerConcurrencyVariable,
		extractionTimeoutVariable,
		extractionMaxPDFBytesVariable,
		extractionMaxPagesVariable,
		jobMaxAttemptsVariable,
		jobLeaseDurationVariable,
		jobLeaseRenewalIntervalVariable,
		jobFirstRetryDelayVariable,
		jobSecondRetryDelayVariable,
		jobRecoveryIntervalVariable,
		jobRecoveryBatchSizeVariable,
		openRouterAPIKeyVariable,
		openRouterBaseURLVariable,
		openRouterModelVariable,
		openRouterTimeoutVariable,
		openRouterMaxInputTokensVariable,
		openRouterMaxOutputTokensVariable,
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
	setRequiredStorage(t)
}

func setRequiredStorage(t *testing.T) {
	t.Helper()
	t.Setenv(storageEndpointVariable, testStorageEndpoint)
	t.Setenv(storageAccessKeyVariable, testStorageAccessKey)
	t.Setenv(storageSecretKeyVariable, testStorageSecretKey)
	t.Setenv(storageBucketVariable, testStorageBucket)
}

// setRequiredSummarization supplies the provider credentials the worker process cannot start without.
func setRequiredSummarization(t *testing.T) {
	t.Helper()
	t.Setenv(openRouterAPIKeyVariable, testOpenRouterAPIKey)
	t.Setenv(openRouterModelVariable, testOpenRouterModel)
}

func clearStorageEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		storageEndpointVariable,
		storageAccessKeyVariable,
		storageSecretKeyVariable,
		storageBucketVariable,
		storageUseSSLVariable,
		storageMaxUploadBytesVariable,
		storageUploadStaleAfterVariable,
	} {
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("os.Unsetenv(%q) error = %v", key, err)
		}
	}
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

func TestLoadOpenRouterConfig(t *testing.T) {
	clearConfigEnvironment(t)

	t.Run("requires the api key without leaking it", func(t *testing.T) {
		_, err := LoadOpenRouterConfig()
		assertErrorContains(t, err, openRouterAPIKeyVariable+" is required")

		t.Setenv(openRouterAPIKeyVariable, "   ")
		_, err = LoadOpenRouterConfig()
		assertErrorContains(t, err, openRouterAPIKeyVariable+" must not be empty")

		secretKey := "sk-or-secret-value-must-not-leak"
		t.Setenv(openRouterAPIKeyVariable, secretKey)
		_, err = LoadOpenRouterConfig()
		if err == nil {
			t.Fatalf("LoadOpenRouterConfig() error = nil, want the missing model to fail")
		}
		assertErrorContains(t, err, openRouterModelVariable+" is required")
		if strings.Contains(err.Error(), secretKey) {
			t.Errorf("error = %q, must not carry the api key", err)
		}
	})

	t.Run("requires the model", func(t *testing.T) {
		t.Setenv(openRouterAPIKeyVariable, "test-openrouter-key")
		_, err := LoadOpenRouterConfig()
		assertErrorContains(t, err, openRouterModelVariable+" is required")
	})

	t.Run("uses specification defaults", func(t *testing.T) {
		t.Setenv(openRouterAPIKeyVariable, "test-openrouter-key")
		t.Setenv(openRouterModelVariable, "test/model")

		got, err := LoadOpenRouterConfig()
		if err != nil {
			t.Fatalf("LoadOpenRouterConfig() error = %v", err)
		}
		if got.APIKey != "test-openrouter-key" {
			t.Errorf("APIKey = %q, want the configured key", got.APIKey)
		}
		if got.BaseURL != defaultOpenRouterBaseURL {
			t.Errorf("BaseURL = %q, want %q", got.BaseURL, defaultOpenRouterBaseURL)
		}
		if got.Timeout != defaultOpenRouterTimeout {
			t.Errorf("Timeout = %s, want %s", got.Timeout, defaultOpenRouterTimeout)
		}
		if got.MaxInputTokens != defaultOpenRouterMaxInputTokens {
			t.Errorf("MaxInputTokens = %d, want %d", got.MaxInputTokens, defaultOpenRouterMaxInputTokens)
		}
		if got.MaxOutputTokens != defaultOpenRouterMaxOutputTokens {
			t.Errorf("MaxOutputTokens = %d, want %d", got.MaxOutputTokens, defaultOpenRouterMaxOutputTokens)
		}
	})

	t.Run("loads supplied values", func(t *testing.T) {
		t.Setenv(openRouterAPIKeyVariable, "  test-openrouter-key\n")
		t.Setenv(openRouterModelVariable, " test/model ")
		t.Setenv(openRouterBaseURLVariable, "https://openrouter.example/api/v1")
		t.Setenv(openRouterTimeoutVariable, "45s")
		t.Setenv(openRouterMaxInputTokensVariable, "2000")
		t.Setenv(openRouterMaxOutputTokensVariable, "256")

		got, err := LoadOpenRouterConfig()
		if err != nil {
			t.Fatalf("LoadOpenRouterConfig() error = %v", err)
		}
		if got.APIKey != "test-openrouter-key" {
			t.Errorf("APIKey = %q, want the trimmed key", got.APIKey)
		}
		if got.Model != "test/model" {
			t.Errorf("Model = %q, want the trimmed model", got.Model)
		}
		if got.BaseURL != "https://openrouter.example/api/v1" {
			t.Errorf("BaseURL = %q, want the configured base URL", got.BaseURL)
		}
		if got.Timeout != 45*time.Second {
			t.Errorf("Timeout = %s, want 45s", got.Timeout)
		}
		if got.MaxInputTokens != 2000 || got.MaxOutputTokens != 256 {
			t.Errorf("token budgets = %d/%d, want 2000/256", got.MaxInputTokens, got.MaxOutputTokens)
		}
	})

	t.Run("rejects invalid values", func(t *testing.T) {
		tests := []struct {
			name  string
			key   string
			value string
			want  string
		}{
			{name: "relative base url", key: openRouterBaseURLVariable, value: "openrouter.example/api/v1", want: openRouterBaseURLVariable + " must be an absolute http or https URL with a host"},
			{name: "base url without host", key: openRouterBaseURLVariable, value: "https://", want: openRouterBaseURLVariable + " must be an absolute http or https URL with a host"},
			{name: "negative timeout", key: openRouterTimeoutVariable, value: "-5s", want: openRouterTimeoutVariable + " must be a positive duration"},
			{name: "zero input tokens", key: openRouterMaxInputTokensVariable, value: "0", want: openRouterMaxInputTokensVariable + " must be an integer greater than zero"},
			{name: "negative output tokens", key: openRouterMaxOutputTokensVariable, value: "-1", want: openRouterMaxOutputTokensVariable + " must be an integer greater than zero"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Setenv(openRouterAPIKeyVariable, "test-openrouter-key")
				t.Setenv(openRouterModelVariable, "test/model")
				t.Setenv(tt.key, tt.value)

				_, err := LoadOpenRouterConfig()
				assertErrorContains(t, err, tt.want)
			})
		}
	})
}
