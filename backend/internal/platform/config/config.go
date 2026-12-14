package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	environmentVariable          = "APP_ENV"
	apiHostVariable              = "API_HOST"
	apiPortVariable              = "API_PORT"
	apiReadHeaderTimeoutVariable = "API_READ_HEADER_TIMEOUT"
	apiIdleTimeoutVariable       = "API_IDLE_TIMEOUT"
	apiShutdownTimeoutVariable   = "API_SHUTDOWN_TIMEOUT"
	authSecretVariable           = "AUTH_SECRET"
	authBaseURLVariable          = "AUTH_BASE_URL"
	databaseURLVariable          = "DATABASE_URL"
	logLevelVariable             = "LOG_LEVEL"
	logFormatVariable            = "LOG_FORMAT"

	workerConcurrencyVariable = "WORKER_CONCURRENCY"

	storageEndpointVariable         = "STORAGE_ENDPOINT"
	storageAccessKeyVariable        = "STORAGE_ACCESS_KEY"
	storageSecretKeyVariable        = "STORAGE_SECRET_KEY"
	storageBucketVariable           = "STORAGE_BUCKET"
	storageUseSSLVariable           = "STORAGE_USE_SSL"
	storageMaxUploadBytesVariable   = "STORAGE_MAX_UPLOAD_BYTES"
	storageUploadStaleAfterVariable = "STORAGE_UPLOAD_STALE_AFTER"

	defaultAPIHost                 = "0.0.0.0"
	defaultAPIPort                 = 8080
	defaultAPIReadHeaderTimeout    = 5 * time.Second
	defaultAPIIdleTimeout          = 2 * time.Minute
	defaultAPIShutdownTimeout      = 30 * time.Second
	defaultAuthBaseURL             = "http://localhost:8080"
	authSecretLength               = 32
	defaultWorkerConcurrency       = 1
	defaultLogLevel                = "INFO"
	defaultLogFormatText           = "text"
	defaultLogFormatJSON           = "json"
	defaultStorageMaxUploadBytes   = int64(25 * 1024 * 1024)
	defaultStorageUploadStaleAfter = 10 * time.Minute
)

// DatabaseConfig holds the database connection settings shared by the API and the worker.
type DatabaseConfig struct {
	URL string
}

// LogConfig holds the logging level and output format shared by the API and the worker.
type LogConfig struct {
	Level  string
	Format string
}

// AuthConfig holds the API authentication secret and public base URL.
type AuthConfig struct {
	Secret  string
	BaseURL string
}

// StorageConfig holds the S3-compatible object storage settings used to store uploaded documents.
type StorageConfig struct {
	Endpoint         string
	AccessKey        string
	SecretKey        string
	Bucket           string
	UseSSL           bool
	MaxUploadBytes   int64
	UploadStaleAfter time.Duration
}

// SharedConfig holds the configuration both the API and the worker load independently.
type SharedConfig struct {
	Environment string
	Database    DatabaseConfig
	Log         LogConfig
	Jobs        JobsConfig
}

// APIConfig is the fully validated configuration the API process loads at startup.
type APIConfig struct {
	Shared            SharedConfig
	Auth              AuthConfig
	Storage           StorageConfig
	Host              string
	Port              int
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	ShutdownTimeout   time.Duration
}

// Address joins the configured host and port into a network listen address.
func (c APIConfig) Address() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// WorkerConfig is the fully validated configuration the worker process loads at startup.
type WorkerConfig struct {
	Shared        SharedConfig
	Storage       StorageConfig
	Extraction    ExtractionConfig
	Summarization OpenRouterConfig
	Concurrency   int
}

// LoadAPI loads the API configuration; a .env file is read when present, but existing process environment variables take precedence.
func LoadAPI() (APIConfig, error) {
	return loadAPI(".env")
}

// LoadWorker loads the worker configuration; a .env file is read when present, but existing process environment variables take precedence.
func LoadWorker() (WorkerConfig, error) {
	return loadWorker(".env")
}

func loadAPI(envFile string) (APIConfig, error) {
	if err := loadEnvFile(envFile); err != nil {
		return APIConfig{}, err
	}

	shared, err := loadShared()
	if err != nil {
		return APIConfig{}, err
	}

	jobs, err := loadJobsConfig()
	if err != nil {
		return APIConfig{}, err
	}
	shared.Jobs = jobs

	host := defaultAPIHost
	if value, ok := os.LookupEnv(apiHostVariable); ok {
		host = strings.TrimSpace(value)
		if host == "" {
			return APIConfig{}, fmt.Errorf("%s must not be empty", apiHostVariable)
		}
	}

	port := defaultAPIPort
	if value, ok := os.LookupEnv(apiPortVariable); ok {
		port, err = strconv.Atoi(strings.TrimSpace(value))
		if err != nil || port < 1024 || port > 65535 {
			return APIConfig{}, fmt.Errorf("%s must be an integer between 1024 and 65535", apiPortVariable)
		}
	}

	readHeaderTimeout := defaultAPIReadHeaderTimeout
	if value, ok := os.LookupEnv(apiReadHeaderTimeoutVariable); ok {
		readHeaderTimeout, err = time.ParseDuration(strings.TrimSpace(value))
		if err != nil || readHeaderTimeout <= 0 {
			return APIConfig{}, fmt.Errorf("%s must be a positive duration", apiReadHeaderTimeoutVariable)
		}
	}

	idleTimeout := defaultAPIIdleTimeout
	if value, ok := os.LookupEnv(apiIdleTimeoutVariable); ok {
		idleTimeout, err = time.ParseDuration(strings.TrimSpace(value))
		if err != nil || idleTimeout <= 0 {
			return APIConfig{}, fmt.Errorf("%s must be a positive duration", apiIdleTimeoutVariable)
		}
	}

	shutdownTimeout := defaultAPIShutdownTimeout
	if value, ok := os.LookupEnv(apiShutdownTimeoutVariable); ok {
		shutdownTimeout, err = time.ParseDuration(strings.TrimSpace(value))
		if err != nil || shutdownTimeout <= 0 {
			return APIConfig{}, fmt.Errorf("%s must be a positive duration", apiShutdownTimeoutVariable)
		}
	}

	authConfig, err := loadAuthConfig()
	if err != nil {
		return APIConfig{}, err
	}

	storageConfig, err := loadStorageConfig()
	if err != nil {
		return APIConfig{}, err
	}

	return APIConfig{
		Shared:            shared,
		Auth:              authConfig,
		Storage:           storageConfig,
		Host:              host,
		Port:              port,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ShutdownTimeout:   shutdownTimeout,
	}, nil
}

func loadAuthConfig() (AuthConfig, error) {
	secret, ok := os.LookupEnv(authSecretVariable)
	if !ok {
		return AuthConfig{}, fmt.Errorf("%s is required", authSecretVariable)
	}
	if len(secret) != authSecretLength {
		return AuthConfig{}, fmt.Errorf("%s must be exactly %d bytes", authSecretVariable, authSecretLength)
	}

	baseURL := defaultAuthBaseURL
	if value, ok := os.LookupEnv(authBaseURLVariable); ok {
		baseURL = strings.TrimSpace(value)
		parsed, err := url.Parse(baseURL)
		if err != nil || !parsed.IsAbs() || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
			return AuthConfig{}, fmt.Errorf("%s must be an absolute http or https URL with a host", authBaseURLVariable)
		}
		if port := parsed.Port(); port != "" {
			number, err := strconv.Atoi(port)
			if err != nil || number < 1 || number > 65535 {
				return AuthConfig{}, fmt.Errorf("%s port must be between 1 and 65535", authBaseURLVariable)
			}
		}
	}

	return AuthConfig{Secret: secret, BaseURL: baseURL}, nil
}

// loadStorageConfig loads the object storage configuration, which both processes need: the API stores uploads with it and the worker extracts from the stored objects.
func loadStorageConfig() (StorageConfig, error) {
	endpoint, err := loadStorageEndpoint()
	if err != nil {
		return StorageConfig{}, err
	}

	accessKey, err := loadStorageCredential(storageAccessKeyVariable)
	if err != nil {
		return StorageConfig{}, err
	}

	secretKey, err := loadStorageCredential(storageSecretKeyVariable)
	if err != nil {
		return StorageConfig{}, err
	}

	bucket, err := loadStorageName(storageBucketVariable)
	if err != nil {
		return StorageConfig{}, err
	}

	useSSL, err := loadStorageUseSSL()
	if err != nil {
		return StorageConfig{}, err
	}

	maxUploadBytes, err := loadStorageMaxUploadBytes()
	if err != nil {
		return StorageConfig{}, err
	}

	uploadStaleAfter, err := loadStorageUploadStaleAfter()
	if err != nil {
		return StorageConfig{}, err
	}

	return StorageConfig{
		Endpoint:         endpoint,
		AccessKey:        accessKey,
		SecretKey:        secretKey,
		Bucket:           bucket,
		UseSSL:           useSSL,
		MaxUploadBytes:   maxUploadBytes,
		UploadStaleAfter: uploadStaleAfter,
	}, nil
}

func loadStorageEndpoint() (string, error) {
	value, ok := os.LookupEnv(storageEndpointVariable)
	if !ok {
		return "", fmt.Errorf("%s is required", storageEndpointVariable)
	}

	endpoint := strings.TrimSpace(value)
	if endpoint == "" {
		return "", fmt.Errorf("%s must not be empty", storageEndpointVariable)
	}
	if strings.Contains(endpoint, "://") {
		return "", fmt.Errorf("%s must be a host and port without a scheme, for example 127.0.0.1:9000", storageEndpointVariable)
	}

	host, port, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" {
		return "", fmt.Errorf("%s must be a host and port, for example 127.0.0.1:9000", storageEndpointVariable)
	}

	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", fmt.Errorf("%s port must be between 1 and 65535", storageEndpointVariable)
	}

	return endpoint, nil
}

// loadStorageCredential reads a storage credential.
func loadStorageCredential(variable string) (string, error) {
	value, ok := os.LookupEnv(variable)
	if !ok {
		return "", fmt.Errorf("%s is required", variable)
	}
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s must not be empty", variable)
	}

	return value, nil
}

func loadStorageName(variable string) (string, error) {
	value, ok := os.LookupEnv(variable)
	if !ok {
		return "", fmt.Errorf("%s is required", variable)
	}

	name := strings.TrimSpace(value)
	if name == "" {
		return "", fmt.Errorf("%s must not be empty", variable)
	}

	return name, nil
}

func loadStorageUseSSL() (bool, error) {
	useSSL := false
	if value, ok := os.LookupEnv(storageUseSSLVariable); ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return false, fmt.Errorf("%s must be true or false", storageUseSSLVariable)
		}
		useSSL = parsed
	}

	return useSSL, nil
}

func loadStorageMaxUploadBytes() (int64, error) {
	maxUploadBytes := defaultStorageMaxUploadBytes
	if value, ok := os.LookupEnv(storageMaxUploadBytesVariable); ok {
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || parsed <= 0 {
			return 0, fmt.Errorf("%s must be a positive number of bytes", storageMaxUploadBytesVariable)
		}
		maxUploadBytes = parsed
	}

	return maxUploadBytes, nil
}

func loadStorageUploadStaleAfter() (time.Duration, error) {
	uploadStaleAfter := defaultStorageUploadStaleAfter
	if value, ok := os.LookupEnv(storageUploadStaleAfterVariable); ok {
		parsed, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || parsed <= 0 {
			return 0, fmt.Errorf("%s must be a positive duration", storageUploadStaleAfterVariable)
		}
		uploadStaleAfter = parsed
	}

	return uploadStaleAfter, nil
}

func loadWorker(envFile string) (WorkerConfig, error) {
	if err := loadEnvFile(envFile); err != nil {
		return WorkerConfig{}, err
	}

	shared, err := loadShared()
	if err != nil {
		return WorkerConfig{}, err
	}

	concurrency := defaultWorkerConcurrency
	if value, ok := os.LookupEnv(workerConcurrencyVariable); ok {
		concurrency, err = strconv.Atoi(strings.TrimSpace(value))
		if err != nil || concurrency < 1 {
			return WorkerConfig{}, fmt.Errorf("%s must be an integer greater than zero", workerConcurrencyVariable)
		}
	}

	jobs, err := loadJobsConfig()
	if err != nil {
		return WorkerConfig{}, err
	}
	shared.Jobs = jobs

	extraction, err := loadExtractionConfig()
	if err != nil {
		return WorkerConfig{}, err
	}

	// Extraction reads the stored object, so the worker process cannot start without the storage configuration.
	storageConfig, err := loadStorageConfig()
	if err != nil {
		return WorkerConfig{}, err
	}

	// Summarization reads no stored object, but a worker without a provider cannot complete the documents it extracts.
	summarizationConfig, err := LoadOpenRouterConfig()
	if err != nil {
		return WorkerConfig{}, err
	}

	return WorkerConfig{
		Shared:        shared,
		Storage:       storageConfig,
		Extraction:    extraction,
		Summarization: summarizationConfig,
		Concurrency:   concurrency,
	}, nil
}

func loadShared() (SharedConfig, error) {
	value, ok := os.LookupEnv(environmentVariable)
	if !ok {
		return SharedConfig{}, fmt.Errorf("%s is required", environmentVariable)
	}

	environment := strings.TrimSpace(value)
	if environment == "" {
		return SharedConfig{}, fmt.Errorf("%s must not be empty", environmentVariable)
	}

	databaseURL, ok := os.LookupEnv(databaseURLVariable)
	if !ok {
		return SharedConfig{}, fmt.Errorf("%s is required", databaseURLVariable)
	}

	databaseURL = strings.TrimSpace(databaseURL)
	if databaseURL == "" {
		return SharedConfig{}, fmt.Errorf("%s must not be empty", databaseURLVariable)
	}

	logConfig, err := loadLogConfig(environment)
	if err != nil {
		return SharedConfig{}, err
	}

	return SharedConfig{
		Environment: environment,
		Database: DatabaseConfig{
			URL: databaseURL,
		},
		Log: logConfig,
	}, nil
}

func loadLogConfig(environment string) (LogConfig, error) {
	level := defaultLogLevel
	if value, ok := os.LookupEnv(logLevelVariable); ok {
		level = strings.ToUpper(strings.TrimSpace(value))
		switch level {
		case "DEBUG", "INFO", "WARN", "ERROR":
		default:
			return LogConfig{}, fmt.Errorf("%s must be one of DEBUG, INFO, WARN, ERROR", logLevelVariable)
		}
	}

	format := defaultLogFormatText
	if strings.EqualFold(environment, "production") {
		format = defaultLogFormatJSON
	}
	if value, ok := os.LookupEnv(logFormatVariable); ok {
		format = strings.ToLower(strings.TrimSpace(value))
		switch format {
		case defaultLogFormatText, defaultLogFormatJSON:
		default:
			return LogConfig{}, fmt.Errorf("%s must be one of text, json", logFormatVariable)
		}
	}

	return LogConfig{Level: level, Format: format}, nil
}

func loadEnvFile(path string) error {
	if err := godotenv.Load(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		if _, ok := errors.AsType[*fs.PathError](err); ok {
			return fmt.Errorf("load environment file %q: could not read file", path)
		}
		return fmt.Errorf("load environment file %q: invalid format", path)
	}
	return nil
}
