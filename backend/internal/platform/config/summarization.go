package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	openRouterAPIKeyVariable          = "OPENROUTER_API_KEY"
	openRouterBaseURLVariable         = "OPENROUTER_BASE_URL"
	openRouterModelVariable           = "OPENROUTER_MODEL"
	openRouterTimeoutVariable         = "OPENROUTER_TIMEOUT"
	openRouterMaxInputTokensVariable  = "OPENROUTER_MAX_INPUT_TOKENS"
	openRouterMaxOutputTokensVariable = "OPENROUTER_MAX_OUTPUT_TOKENS"

	defaultOpenRouterBaseURL         = "https://openrouter.ai/api/v1"
	defaultOpenRouterTimeout         = 2 * time.Minute
	defaultOpenRouterMaxInputTokens  = 100000
	defaultOpenRouterMaxOutputTokens = 2048
)

// OpenRouterConfig holds the OpenRouter settings the summarization provider needs; the API key is a secret that never reaches logs.
type OpenRouterConfig struct {
	APIKey          string
	BaseURL         string
	Model           string
	Timeout         time.Duration
	MaxInputTokens  int
	MaxOutputTokens int
}

// LoadOpenRouterConfig loads the OpenRouter settings, falling back to the specification defaults for the variables that are absent.
func LoadOpenRouterConfig() (OpenRouterConfig, error) {
	apiKey, err := loadOpenRouterCredential(openRouterAPIKeyVariable)
	if err != nil {
		return OpenRouterConfig{}, err
	}

	model, err := loadOpenRouterName(openRouterModelVariable)
	if err != nil {
		return OpenRouterConfig{}, err
	}

	baseURL := defaultOpenRouterBaseURL
	if value, ok := os.LookupEnv(openRouterBaseURLVariable); ok {
		baseURL = strings.TrimSpace(value)
		if err := validateOpenRouterBaseURL(baseURL); err != nil {
			return OpenRouterConfig{}, fmt.Errorf("%s must be an absolute http or https URL with a host", openRouterBaseURLVariable)
		}
	}

	timeout, err := loadOpenRouterDuration()
	if err != nil {
		return OpenRouterConfig{}, err
	}

	maxInputTokens, err := loadOpenRouterTokens(openRouterMaxInputTokensVariable, defaultOpenRouterMaxInputTokens)
	if err != nil {
		return OpenRouterConfig{}, err
	}

	maxOutputTokens, err := loadOpenRouterTokens(openRouterMaxOutputTokensVariable, defaultOpenRouterMaxOutputTokens)
	if err != nil {
		return OpenRouterConfig{}, err
	}

	return OpenRouterConfig{
		APIKey:          apiKey,
		BaseURL:         baseURL,
		Model:           model,
		Timeout:         timeout,
		MaxInputTokens:  maxInputTokens,
		MaxOutputTokens: maxOutputTokens,
	}, nil
}

// loadOpenRouterCredential reads a required credential; the message never carries the value, so the secret stays out of startup errors.
func loadOpenRouterCredential(variable string) (string, error) {
	value, ok := os.LookupEnv(variable)
	if !ok {
		return "", fmt.Errorf("%s is required", variable)
	}

	credential := strings.TrimSpace(value)
	if credential == "" {
		return "", fmt.Errorf("%s must not be empty", variable)
	}

	return credential, nil
}

func loadOpenRouterName(variable string) (string, error) {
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

func validateOpenRouterBaseURL(baseURL string) error {
	parsed, err := url.Parse(baseURL)
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return fmt.Errorf("invalid base URL")
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return fmt.Errorf("invalid base URL port")
		}
	}

	return nil
}

func loadOpenRouterDuration() (time.Duration, error) {
	timeout := defaultOpenRouterTimeout
	if value, ok := os.LookupEnv(openRouterTimeoutVariable); ok {
		parsed, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || parsed <= 0 {
			return 0, fmt.Errorf("%s must be a positive duration", openRouterTimeoutVariable)
		}
		timeout = parsed
	}

	return timeout, nil
}

func loadOpenRouterTokens(variable string, fallback int) (int, error) {
	tokens := fallback
	if value, ok := os.LookupEnv(variable); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 1 {
			return 0, fmt.Errorf("%s must be an integer greater than zero", variable)
		}
		tokens = parsed
	}

	return tokens, nil
}
