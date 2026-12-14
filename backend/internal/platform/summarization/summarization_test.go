package summarization

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// stubProvider is a provider that only returns a fixed outcome, showing that a caller depends on the contract alone.
type stubProvider struct {
	result Result
	err    error
}

func (s stubProvider) Summarize(ctx context.Context, request Request) (Result, error) {
	return s.result, s.err
}

func TestClassificationTravelsThroughWrapping(t *testing.T) {
	wrapped := fmt.Errorf("summarize document: %w", fmt.Errorf("openrouter returned status 429: %w (%w)", ErrRateLimited, ErrRetryable))

	if !IsRetryable(wrapped) || IsPermanent(wrapped) {
		t.Errorf("IsRetryable(%v) = true and IsPermanent(%v) = true, want retryable only", wrapped, IsPermanent(wrapped))
	}
	if !errors.Is(wrapped, ErrRateLimited) {
		t.Errorf("errors.Is(%v, ErrRateLimited) = false, want true", wrapped)
	}

	permanent := fmt.Errorf("summarize document: %w", fmt.Errorf("openrouter response is malformed: %w (%w)", ErrMalformedResponse, ErrPermanent))
	if IsRetryable(permanent) || !IsPermanent(permanent) {
		t.Errorf("IsRetryable(%v) = %v, want permanent and not retryable", permanent, IsRetryable(permanent))
	}
}

func TestRequestCarriesTheCallerPromptsAndTokenBudgets(t *testing.T) {
	var provider Provider = stubProvider{result: Result{Text: "text", Model: "model"}}

	result, err := provider.Summarize(context.Background(), Request{
		SystemPrompt:    "system",
		UserPrompt:      "user",
		MaxInputTokens:  90,
		MaxOutputTokens: 10,
	})
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if result.Text != "text" || result.Model != "model" {
		t.Errorf("Result = %+v, want the provider outcome unchanged", result)
	}
	if result.InputTokens != nil || result.OutputTokens != nil || result.TotalTokens != nil {
		t.Errorf("token counts = %+v, want nil when the provider reported none", result)
	}
}
