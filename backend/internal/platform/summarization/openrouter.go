package summarization

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

const (
	// maxResponseBodyBytes bounds the provider answer held in memory.
	maxResponseBodyBytes = 1 << 20

	// maxErrorBodyBytes bounds the provider error read from the network for diagnostics.
	maxErrorBodyBytes = 512

	// maxErrorMessageChars bounds the sanitized provider message embedded in errors.
	maxErrorMessageChars = 200

	chatCompletionsPath = "/chat/completions"

	summarySchemaName = "document_summary"
)

// OpenRouterProvider is a Provider that calls the OpenRouter chat completions endpoint with the standard HTTP client.
type OpenRouterProvider struct {
	apiKey     string
	model      string
	endpoint   string
	httpClient *http.Client
}

var _ Provider = (*OpenRouterProvider)(nil)

// NewOpenRouterProvider builds the OpenRouter adapter over validated configuration; construction never reaches the network, and no failure message carries the API key.
func NewOpenRouterProvider(cfg config.OpenRouterConfig) (*OpenRouterProvider, error) {
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("openrouter provider: api key is required: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}

	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, fmt.Errorf("openrouter provider: model is required: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}

	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("openrouter provider: request timeout must be positive: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}
	if cfg.MaxInputTokens < 1 {
		return nil, fmt.Errorf("openrouter provider: maximum input tokens must be positive: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}
	if cfg.MaxOutputTokens < 1 {
		return nil, fmt.Errorf("openrouter provider: maximum output tokens must be positive: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}

	endpoint, err := openRouterEndpoint(cfg.BaseURL)
	if err != nil {
		return nil, err
	}

	return &OpenRouterProvider{
		apiKey:     apiKey,
		model:      model,
		endpoint:   endpoint,
		httpClient: &http.Client{Timeout: cfg.Timeout},
	}, nil
}

// Summarize posts the prompts to the chat completions endpoint and normalizes the answer, honoring the context and the configured request timeout.
func (p *OpenRouterProvider) Summarize(ctx context.Context, request Request) (Result, error) {
	if strings.TrimSpace(request.SystemPrompt) == "" || strings.TrimSpace(request.UserPrompt) == "" {
		return Result{}, fmt.Errorf("openrouter provider: system and user prompts are required: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}
	if request.MaxInputTokens < 1 {
		return Result{}, fmt.Errorf("openrouter provider: request maximum input tokens must be positive: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}
	if request.MaxOutputTokens < 1 {
		return Result{}, fmt.Errorf("openrouter provider: request maximum output tokens must be positive: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}

	payload, err := json.Marshal(chatRequest{
		Model: p.model,
		Messages: []chatMessage{
			{Role: "system", Content: request.SystemPrompt},
			{Role: "user", Content: request.UserPrompt},
		},
		MaxTokens:      request.MaxOutputTokens,
		ResponseFormat: structuredResponseFormat(),
	})
	if err != nil {
		return Result{}, fmt.Errorf("encode openrouter request: %w", err)
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(payload))
	if err != nil {
		return Result{}, fmt.Errorf("build openrouter request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpRequest.Header.Set("Content-Type", "application/json")

	response, err := p.httpClient.Do(httpRequest)
	if err != nil {
		return Result{}, classifyTransportError(err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBodyBytes))
		return Result{}, classifyStatusError(response.StatusCode, body)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBodyBytes))
	if err != nil {
		// A mid-body failure means the connection died, so it is a transport failure a retry can resolve, not a malformed answer.
		return Result{}, classifyTransportError(err)
	}

	return normalizeChatResponse(body)
}

func openRouterEndpoint(baseURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || !parsed.IsAbs() || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", fmt.Errorf("openrouter provider: base URL must be an absolute http or https URL with a host: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}
	// The endpoint is a naive path join, so userinfo, a query, or a fragment would be lost or leak into the request.
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("openrouter provider: base URL must not carry userinfo, a query, or a fragment: %w (%w)", ErrInvalidConfig, ErrPermanent)
	}

	return strings.TrimSuffix(parsed.String(), "/") + chatCompletionsPath, nil
}

type chatRequest struct {
	Model          string             `json:"model"`
	Messages       []chatMessage      `json:"messages"`
	MaxTokens      int                `json:"max_tokens"`
	ResponseFormat chatResponseFormat `json:"response_format"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponseFormat struct {
	Type       string         `json:"type"`
	JSONSchema chatJSONSchema `json:"json_schema"`
}

type chatJSONSchema struct {
	Name   string `json:"name"`
	Strict bool   `json:"strict"`
	Schema any    `json:"schema"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     *int32 `json:"prompt_tokens"`
		CompletionTokens *int32 `json:"completion_tokens"`
		TotalTokens      *int32 `json:"total_tokens"`
	} `json:"usage"`
}

// structuredResponseFormat asks the provider for the structured summary schema; its field names mirror the structured summary the application stores.
func structuredResponseFormat() chatResponseFormat {
	return chatResponseFormat{
		Type: "json_schema",
		JSONSchema: chatJSONSchema{
			Name:   summarySchemaName,
			Strict: true,
			Schema: summarySchema(),
		},
	}
}

func summarySchema() map[string]any {
	stringList := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}

	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"overview":           map[string]any{"type": "string"},
			"key_points":         stringList,
			"important_findings": stringList,
			"conclusions":        stringList,
			"notable_details":    stringList,
		},
		"required":             []string{"overview", "key_points", "important_findings", "conclusions", "notable_details"},
		"additionalProperties": false,
	}
}

// normalizeChatResponse decodes one successful provider answer, reporting ErrMalformedResponse when the answer leaves the documented contract.
func normalizeChatResponse(body []byte) (Result, error) {
	var decoded chatResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return Result{}, fmt.Errorf("decode openrouter response: %w: %w (%w)", err, ErrMalformedResponse, ErrPermanent)
	}

	if len(decoded.Choices) == 0 {
		return Result{}, fmt.Errorf("openrouter response carries no choice: %w (%w)", ErrMalformedResponse, ErrPermanent)
	}

	text := strings.TrimSpace(decoded.Choices[0].Message.Content)
	if text == "" {
		return Result{}, fmt.Errorf("openrouter response carries no content: %w (%w)", ErrMalformedResponse, ErrPermanent)
	}
	if decoded.Model == "" {
		return Result{}, fmt.Errorf("openrouter response carries no model: %w (%w)", ErrMalformedResponse, ErrPermanent)
	}

	return Result{
		Text:         text,
		Model:        decoded.Model,
		InputTokens:  decoded.Usage.PromptTokens,
		OutputTokens: decoded.Usage.CompletionTokens,
		TotalTokens:  decoded.Usage.TotalTokens,
	}, nil
}

func classifyTransportError(err error) error {
	var netErr net.Error

	switch {
	case errors.Is(err, context.Canceled):
		// A canceled context means the caller is gone, so a retry can only burn attempts.
		return fmt.Errorf("openrouter request canceled by the caller: %w (%w)", err, ErrPermanent)
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		return fmt.Errorf("openrouter request timed out: %w: %w (%w)", err, ErrTimeout, ErrRetryable)
	default:
		return fmt.Errorf("openrouter request could not be completed: %w: %w (%w)", err, ErrProviderUnavailable, ErrRetryable)
	}
}

func classifyStatusError(status int, body []byte) error {
	excerpt := excerptProviderError(body)

	switch status {
	case http.StatusTooManyRequests:
		return fmt.Errorf("openrouter returned status %d%s: %w (%w)", status, excerpt, ErrRateLimited, ErrRetryable)
	case http.StatusUnauthorized:
		return fmt.Errorf("openrouter returned status %d%s: %w (%w)", status, excerpt, ErrInvalidCredentials, ErrPermanent)
	case http.StatusForbidden:
		return fmt.Errorf("openrouter returned status %d%s: %w (%w)", status, excerpt, ErrInvalidCredentials, ErrPermanent)
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
		return fmt.Errorf("openrouter returned status %d%s: %w (%w)", status, excerpt, ErrUnsupportedModel, ErrPermanent)
	case http.StatusPaymentRequired:
		return fmt.Errorf("openrouter refused the request for insufficient credits (status %d)%s: %w (%w)", status, excerpt, ErrInvalidConfig, ErrPermanent)
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return fmt.Errorf("openrouter returned status %d%s: %w (%w)", status, excerpt, ErrTimeout, ErrRetryable)
	default:
		if status >= 500 {
			return fmt.Errorf("openrouter returned status %d%s: %w (%w)", status, excerpt, ErrProviderUnavailable, ErrRetryable)
		}

		return fmt.Errorf("openrouter returned unexpected status %d%s: %w (%w)", status, excerpt, ErrUnexpectedStatus, ErrPermanent)
	}
}

// excerptProviderError keeps a short excerpt of the provider's own error message, since the provider controls that text.
func excerptProviderError(body []byte) string {
	var providerError struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &providerError); err != nil || providerError.Error.Message == "" {
		return ""
	}

	return ": " + sanitizeProviderMessage(providerError.Error.Message)
}

// sanitizeProviderMessage strips control characters, collapses whitespace, and bounds the length so provider-controlled text cannot forge log lines or flood an error.
func sanitizeProviderMessage(message string) string {
	var printable strings.Builder
	for _, letter := range message {
		if unicode.IsPrint(letter) {
			printable.WriteRune(letter)
		}
	}

	return truncate(strings.Join(strings.Fields(printable.String()), " "), maxErrorMessageChars)
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}

	return strings.ToValidUTF8(text[:limit], "") + "..."
}
