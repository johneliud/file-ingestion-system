package summarization

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

const (
	testAPIKey  = "test-openrouter-key"
	testModel   = "test-model"
	testContent = `{"overview":"A summary.","key_points":["one"]}`
)

func testConfig(baseURL string) config.OpenRouterConfig {
	return config.OpenRouterConfig{
		APIKey:          testAPIKey,
		BaseURL:         baseURL,
		Model:           testModel,
		Timeout:         5 * time.Second,
		MaxInputTokens:  1000,
		MaxOutputTokens: 512,
	}
}

// capturedRequest is what the fake OpenRouter server records of one call.
type capturedRequest struct {
	Model          string          `json:"model"`
	MaxTokens      int             `json:"max_tokens"`
	Messages       []chatMessage   `json:"messages"`
	ResponseFormat json.RawMessage `json:"response_format"`
	Authorization  string
}

func newProvider(t *testing.T, cfg config.OpenRouterConfig) *OpenRouterProvider {
	t.Helper()

	provider, err := NewOpenRouterProvider(cfg)
	if err != nil {
		t.Fatalf("NewOpenRouterProvider() error = %v", err)
	}

	return provider
}

func successResponse(t *testing.T) []byte {
	t.Helper()

	response := map[string]any{
		"id":    "response-1",
		"model": "provider/actual-model",
		"choices": []map[string]any{{
			"index": 0,
			"message": map[string]any{
				"role":    "assistant",
				"content": testContent,
			},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{
			"prompt_tokens":     120,
			"completion_tokens": 40,
			"total_tokens":      160,
		},
	}

	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal success response: %v", err)
	}

	return encoded
}

func TestOpenRouterProviderSummarizesAndNormalizesTheResponse(t *testing.T) {
	captured := &capturedRequest{}
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		captured.Authorization = r.Header.Get("Authorization")
		captured.Model = ""
		if err := json.NewDecoder(r.Body).Decode(captured); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(successResponse(t))
	}))
	defer server.Close()

	provider := newProvider(t, testConfig(server.URL))

	result, err := provider.Summarize(context.Background(), Request{
		SystemPrompt:    "You summarize documents.",
		UserPrompt:      "<document>Text</document>",
		MaxInputTokens:  1000,
		MaxOutputTokens: 512,
	})
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}

	if result.Text != testContent {
		t.Errorf("Result.Text = %q, want %q", result.Text, testContent)
	}
	if result.Model != "provider/actual-model" {
		t.Errorf("Result.Model = %q, want %q", result.Model, "provider/actual-model")
	}
	if result.InputTokens == nil || *result.InputTokens != 120 {
		t.Errorf("Result.InputTokens = %v, want 120", result.InputTokens)
	}
	if result.OutputTokens == nil || *result.OutputTokens != 40 {
		t.Errorf("Result.OutputTokens = %v, want 40", result.OutputTokens)
	}
	if result.TotalTokens == nil || *result.TotalTokens != 160 {
		t.Errorf("Result.TotalTokens = %v, want 160", result.TotalTokens)
	}

	if captured.Authorization != "Bearer "+testAPIKey {
		t.Errorf("Authorization header = %q, want %q", captured.Authorization, "Bearer "+testAPIKey)
	}
	if path != chatCompletionsPath {
		t.Errorf("request path = %q, want %q", path, chatCompletionsPath)
	}
	if captured.Model != testModel {
		t.Errorf("request model = %q, want %q", captured.Model, testModel)
	}
	if captured.MaxTokens != 512 {
		t.Errorf("request max_tokens = %d, want 512", captured.MaxTokens)
	}
	if len(captured.Messages) != 2 || captured.Messages[0].Role != "system" || captured.Messages[1].Role != "user" {
		t.Errorf("request messages = %+v, want a system and a user message", captured.Messages)
	}
	if captured.Messages[0].Content != "You summarize documents." || captured.Messages[1].Content != "<document>Text</document>" {
		t.Errorf("request message contents = %+v, want the caller prompts verbatim", captured.Messages)
	}

	assertResponseSchema(t, captured.ResponseFormat)
}

func assertResponseSchema(t *testing.T, raw json.RawMessage) {
	t.Helper()

	if len(raw) == 0 {
		t.Fatalf("request carries no response_format")
	}

	var format struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name   string         `json:"name"`
			Strict bool           `json:"strict"`
			Schema map[string]any `json:"schema"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal(raw, &format); err != nil {
		t.Fatalf("decode response_format: %v", err)
	}
	if format.Type != "json_schema" {
		t.Errorf("response_format.type = %q, want json_schema", format.Type)
	}
	if !format.JSONSchema.Strict {
		t.Errorf("response_format.json_schema.strict = false, want true")
	}

	properties, ok := format.JSONSchema.Schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema properties missing from %v", format.JSONSchema.Schema)
	}
	for _, field := range []string{"overview", "key_points", "important_findings", "conclusions", "notable_details"} {
		if _, present := properties[field]; !present {
			t.Errorf("schema properties missing %q", field)
		}
	}
}

func TestOpenRouterProviderOmitsAbsentTokenUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"text"}}],"usage":{}}`))
	}))
	defer server.Close()

	provider := newProvider(t, testConfig(server.URL))

	result, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if result.InputTokens != nil || result.OutputTokens != nil || result.TotalTokens != nil {
		t.Errorf("token counts = %+v, want nil for every count the provider left out", result)
	}
}

func TestOpenRouterProviderClassifiesRetryableStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		cause  error
	}{
		{name: "rate limit", status: http.StatusTooManyRequests, cause: ErrRateLimited},
		{name: "internal outage", status: http.StatusInternalServerError, cause: ErrProviderUnavailable},
		{name: "bad gateway", status: http.StatusBadGateway, cause: ErrProviderUnavailable},
		{name: "request timeout", status: http.StatusRequestTimeout, cause: ErrTimeout},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"temporary provider failure"}}`))
			}))
			defer server.Close()

			provider := newProvider(t, testConfig(server.URL))

			_, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
			if err == nil {
				t.Fatalf("Summarize() error = nil, want a retryable failure")
			}
			if !IsRetryable(err) || IsPermanent(err) {
				t.Errorf("error = %v, want retryable and not permanent", err)
			}
			if !errors.Is(err, tt.cause) {
				t.Errorf("error = %v, want cause %v", err, tt.cause)
			}
		})
	}
}

func TestOpenRouterProviderClassifiesPermanentStatuses(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		cause       error
		wantExcerpt string
	}{
		{name: "unauthorized key", status: http.StatusUnauthorized, cause: ErrInvalidCredentials},
		{name: "forbidden key", status: http.StatusForbidden, cause: ErrInvalidCredentials},
		{name: "bad request", status: http.StatusBadRequest, cause: ErrUnsupportedModel},
		{name: "unknown model", status: http.StatusNotFound, cause: ErrUnsupportedModel},
		{name: "insufficient credits", status: http.StatusPaymentRequired, cause: ErrInvalidConfig, wantExcerpt: "insufficient credits"},
		{name: "unexpected status", status: http.StatusTeapot, cause: ErrUnexpectedStatus},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"no such model"}}`))
			}))
			defer server.Close()

			provider := newProvider(t, testConfig(server.URL))

			_, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
			if err == nil {
				t.Fatalf("Summarize() error = nil, want a permanent failure")
			}
			if IsRetryable(err) || !IsPermanent(err) {
				t.Errorf("error = %v, want permanent and not retryable", err)
			}
			if !errors.Is(err, tt.cause) {
				t.Errorf("error = %v, want cause %v", err, tt.cause)
			}
			if tt.wantExcerpt != "" && !strings.Contains(err.Error(), tt.wantExcerpt) {
				t.Errorf("error = %q, want it to mention %q", err, tt.wantExcerpt)
			}
		})
	}
}

func TestOpenRouterProviderRejectsMalformedResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: `not json at all`},
		{name: "no choices", body: `{"model":"m","choices":[]}`},
		{name: "empty content", body: `{"model":"m","choices":[{"message":{"content":"   "}}]}`},
		{name: "no model", body: `{"model":"","choices":[{"message":{"content":"text"}}]}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			provider := newProvider(t, testConfig(server.URL))

			_, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
			if err == nil {
				t.Fatalf("Summarize() error = nil, want a malformed response failure")
			}
			if IsRetryable(err) || !IsPermanent(err) {
				t.Errorf("error = %v, want permanent and not retryable", err)
			}
			if !errors.Is(err, ErrMalformedResponse) {
				t.Errorf("error = %v, want cause %v", err, ErrMalformedResponse)
			}
		})
	}
}

func TestOpenRouterProviderFailsConstructionWithoutValidConfiguration(t *testing.T) {
	valid := testConfig("https://openrouter.example/api/v1")
	missingKey := valid
	missingKey.APIKey = ""
	missingModel := valid
	missingModel.Model = "   "
	zeroTimeout := valid
	zeroTimeout.Timeout = 0
	zeroInputTokens := valid
	zeroInputTokens.MaxInputTokens = 0
	zeroOutputTokens := valid
	zeroOutputTokens.MaxOutputTokens = 0
	relativeBaseURL := valid
	relativeBaseURL.BaseURL = "openrouter.example/api/v1"
	queryBaseURL := valid
	queryBaseURL.BaseURL = "https://openrouter.example/api/v1?region=eu"
	fragmentBaseURL := valid
	fragmentBaseURL.BaseURL = "https://openrouter.example/api/v1#fragment"
	userinfoBaseURL := valid
	userinfoBaseURL.BaseURL = "https://user:pass@openrouter.example/api/v1"

	tests := []struct {
		name string
		cfg  config.OpenRouterConfig
	}{
		{name: "missing api key", cfg: missingKey},
		{name: "missing model", cfg: missingModel},
		{name: "zero timeout", cfg: zeroTimeout},
		{name: "zero input tokens", cfg: zeroInputTokens},
		{name: "zero output tokens", cfg: zeroOutputTokens},
		{name: "relative base url", cfg: relativeBaseURL},
		{name: "query base url", cfg: queryBaseURL},
		{name: "fragment base url", cfg: fragmentBaseURL},
		{name: "userinfo base url", cfg: userinfoBaseURL},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewOpenRouterProvider(tt.cfg)
			if err == nil {
				t.Fatalf("NewOpenRouterProvider() error = nil, want a failure")
			}
			if IsRetryable(err) || !IsPermanent(err) {
				t.Errorf("error = %v, want permanent and not retryable", err)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("error = %v, want cause %v", err, ErrInvalidConfig)
			}
			if strings.Contains(err.Error(), testAPIKey) {
				t.Errorf("error = %q, must not carry the api key", err)
			}
		})
	}
}

func TestOpenRouterProviderHonorsContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Second)
		_, _ = w.Write(successResponse(t))
	}))
	defer server.Close()

	provider := newProvider(t, testConfig(server.URL))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	_, err := provider.Summarize(ctx, Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
	if err == nil {
		t.Fatalf("Summarize() error = nil, want the canceled context to fail the call")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Summarize() ran for %s after cancellation, want it to stop immediately", elapsed)
	}
	// A canceled context means the caller is gone, so the failure is not one a retry can resolve.
	if IsRetryable(err) {
		t.Errorf("error = %v, want permanent, not retryable", err)
	}
}

func TestOpenRouterProviderEnforcesTheRequestTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer server.Close()

	cfg := testConfig(server.URL)
	cfg.Timeout = 50 * time.Millisecond
	provider := newProvider(t, cfg)

	start := time.Now()
	_, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("Summarize() error = nil, want the timeout to fail the call")
	}
	if elapsed > time.Second {
		t.Errorf("Summarize() ran for %s, want the 50ms timeout to stop it", elapsed)
	}
	if !IsRetryable(err) || !errors.Is(err, ErrTimeout) {
		t.Errorf("error = %v, want a retryable timeout", err)
	}
}

func TestOpenRouterProviderClassifiesAnUnreachableProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	endpoint := server.URL
	server.Close()

	provider := newProvider(t, testConfig(endpoint))

	_, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
	if err == nil {
		t.Fatalf("Summarize() error = nil, want a transport failure")
	}
	if !IsRetryable(err) || IsPermanent(err) {
		t.Errorf("error = %v, want retryable and not permanent", err)
	}
	if !errors.Is(err, ErrProviderUnavailable) {
		t.Errorf("error = %v, want cause %v", err, ErrProviderUnavailable)
	}
}

func TestOpenRouterProviderValidatesTheRequestBudgets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	endpoint := server.URL
	server.Close()

	tests := []struct {
		name    string
		request Request
	}{
		{name: "zero input tokens", request: Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 0, MaxOutputTokens: 8}},
		{name: "negative input tokens", request: Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: -1, MaxOutputTokens: 8}},
		{name: "zero output tokens", request: Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 0}},
		{name: "negative output tokens", request: Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: -1}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := newProvider(t, testConfig(endpoint))

			_, err := provider.Summarize(context.Background(), tt.request)
			if err == nil {
				t.Fatalf("Summarize() error = nil, want a validation failure")
			}
			if IsRetryable(err) || !IsPermanent(err) {
				t.Errorf("error = %v, want permanent and not retryable", err)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Errorf("error = %v, want cause %v", err, ErrInvalidConfig)
			}
		})
	}

	t.Run("accepts positive budgets", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(successResponse(t))
		}))
		defer server.Close()

		provider := newProvider(t, testConfig(server.URL))

		if _, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8}); err != nil {
			t.Fatalf("Summarize() error = %v, want positive budgets accepted", err)
		}
	})
}

func TestOpenRouterProviderClassifiesMidBodyTransportFailures(t *testing.T) {
	// The provider answers a partial body and then stops, so the failure happens while the client reads.
	stall := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"model":"m","choices":[`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}

	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(stall))
		defer server.Close()

		cfg := testConfig(server.URL)
		cfg.Timeout = 50 * time.Millisecond
		provider := newProvider(t, cfg)

		_, err := provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
		if err == nil {
			t.Fatalf("Summarize() error = nil, want the mid-body read to fail")
		}
		if !IsRetryable(err) {
			t.Errorf("error = %v, want retryable", err)
		}
		if !errors.Is(err, ErrTimeout) {
			t.Errorf("error = %v, want cause %v", err, ErrTimeout)
		}
		if errors.Is(err, ErrMalformedResponse) {
			t.Errorf("error = %v, want no malformed-response classification", err)
		}
	})

	t.Run("cancellation", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(stall))
		defer server.Close()

		provider := newProvider(t, testConfig(server.URL))

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		_, err := provider.Summarize(ctx, Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
		if err == nil {
			t.Fatalf("Summarize() error = nil, want the mid-body read to fail")
		}
		if IsRetryable(err) || !IsPermanent(err) {
			t.Errorf("error = %v, want permanent and not retryable", err)
		}
		if errors.Is(err, ErrMalformedResponse) {
			t.Errorf("error = %v, want no malformed-response classification", err)
		}
	})
}

// providerExcerpt pulls the sanitized provider message out of the wrapped status error.
func providerExcerpt(t *testing.T, message string) string {
	t.Helper()

	prefix := fmt.Sprintf("openrouter returned status %d: ", http.StatusTooManyRequests)
	suffix := ": " + ErrRateLimited.Error() + " (" + ErrRetryable.Error() + ")"
	if !strings.HasPrefix(message, prefix) || !strings.HasSuffix(message, suffix) {
		t.Fatalf("error = %q, want the status wrapper around the provider excerpt", message)
	}

	return strings.TrimSuffix(strings.TrimPrefix(message, prefix), suffix)
}

func TestOpenRouterProviderSanitizesTheProviderErrorMessage(t *testing.T) {
	// The message runs past maxErrorMessageChars, so the length assertion below can fail when truncation stops.
	noisy := "\x1b[31mrate limited\nsecond\tline\x00 " + strings.Repeat("x", 400)
	encoded, err := json.Marshal(noisy)
	if err != nil {
		t.Fatalf("marshal provider error message: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":` + string(encoded) + `}}`))
	}))
	defer server.Close()

	provider := newProvider(t, testConfig(server.URL))

	_, err = provider.Summarize(context.Background(), Request{SystemPrompt: "s", UserPrompt: "u", MaxInputTokens: 1000, MaxOutputTokens: 8})
	if err == nil {
		t.Fatalf("Summarize() error = nil, want a rate limited failure")
	}
	if !IsRetryable(err) || !errors.Is(err, ErrRateLimited) {
		t.Errorf("error = %v, want a retryable rate limit failure", err)
	}

	message := err.Error()
	if strings.ContainsAny(message, "\x1b\n\t\r\x00") {
		t.Errorf("error = %q, want provider control characters stripped", message)
	}
	// The cap is spelled out instead of read from maxErrorMessageChars, so raising the provider bound must fail this test.
	excerpt := providerExcerpt(t, message)
	if got := utf8.RuneCountInString(excerpt); got > 200+len("...") {
		t.Errorf("provider excerpt = %d characters (%q), want at most 200 plus the ellipsis", got, excerpt)
	}
	if !strings.Contains(message, "rate limited") {
		t.Errorf("error = %q, want the provider explanation kept for operators", message)
	}
}
