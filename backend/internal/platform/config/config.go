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

	defaultAPIHost              = "0.0.0.0"
	defaultAPIPort              = 8080
	defaultAPIReadHeaderTimeout = 5 * time.Second
	defaultAPIIdleTimeout       = 2 * time.Minute
	defaultAPIShutdownTimeout   = 30 * time.Second
	defaultAuthBaseURL          = "http://localhost:8080"
	authSecretLength            = 32
	defaultWorkerConcurrency    = 1
	defaultLogLevel             = "INFO"
	defaultLogFormatText        = "text"
	defaultLogFormatJSON        = "json"
)

// DatabaseConfig contains the PostgreSQL connection settings.
type DatabaseConfig struct {
	URL string
}

// LogConfig contains the shared logging settings.
type LogConfig struct {
	Level  string
	Format string
}

// AuthConfig contains the authentication settings used by the API process.
type AuthConfig struct {
	Secret  string
	BaseURL string
}

// SharedConfig contains settings used by both the API and worker processes.
type SharedConfig struct {
	Environment string
	Database    DatabaseConfig
	Log         LogConfig
}

// APIConfig contains settings specific to the API process.
type APIConfig struct {
	Shared            SharedConfig
	Auth              AuthConfig
	Host              string
	Port              int
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	ShutdownTimeout   time.Duration
}

// Address returns the HTTP listen address of the API process.
func (c APIConfig) Address() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// WorkerConfig contains settings specific to the worker process.
type WorkerConfig struct {
	Shared      SharedConfig
	Concurrency int
}

// LoadAPI loads the shared and API configuration. A .env file in the current
// directory is loaded when present, but existing process environment variables
// take precedence.
func LoadAPI() (APIConfig, error) {
	return loadAPI(".env")
}

// LoadWorker loads the shared and worker configuration. A .env file in the
// current directory is loaded when present, but existing process environment
// variables take precedence.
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

	return APIConfig{
		Shared:            shared,
		Auth:              authConfig,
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

	return WorkerConfig{
		Shared:      shared,
		Concurrency: concurrency,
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
