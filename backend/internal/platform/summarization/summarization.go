package summarization

import (
	"context"
	"errors"
)

var (
	ErrRetryable = errors.New("summarization failure is retryable")

	ErrPermanent = errors.New("summarization failure is permanent")

	ErrRateLimited = errors.New("provider rate limit reached")

	ErrProviderUnavailable = errors.New("provider is temporarily unavailable")

	ErrTimeout = errors.New("provider request timed out")

	ErrInvalidCredentials = errors.New("provider rejected the configured credentials")

	ErrUnsupportedModel = errors.New("provider does not support the configured model")

	ErrInvalidConfig = errors.New("provider configuration is invalid")

	ErrMalformedResponse = errors.New("provider response is malformed")

	ErrUnexpectedStatus = errors.New("provider returned an unexpected status")
)

type Request struct {
	SystemPrompt    string
	UserPrompt      string
	MaxInputTokens  int
	MaxOutputTokens int
}

type Result struct {
	Text         string
	Model        string
	InputTokens  *int32
	OutputTokens *int32
	TotalTokens  *int32
}

const ProviderName = "openrouter"

type Provider interface {
	Summarize(ctx context.Context, request Request) (Result, error)
}

// IsRetryable reports whether the failure is one a bounded retry of the same request can resolve.
func IsRetryable(err error) bool {
	return errors.Is(err, ErrRetryable)
}

// IsPermanent reports whether the failure is one retrying cannot resolve.
func IsPermanent(err error) bool {
	return errors.Is(err, ErrPermanent)
}
