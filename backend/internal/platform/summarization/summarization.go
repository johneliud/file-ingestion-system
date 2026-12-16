package summarization

import (
	"context"
	"errors"
)

var (
	// ErrRetryable marks a failure the same request can retry: the provider rate limited the call, had a temporary outage, or the request timed out.
	ErrRetryable = errors.New("summarization failure is retryable")

	// ErrPermanent marks a failure a retry cannot resolve without a change in credentials, model, configuration, or provider behavior.
	ErrPermanent = errors.New("summarization failure is permanent")

	// ErrRateLimited reports that the provider rate limited the call.
	ErrRateLimited = errors.New("provider rate limit reached")

	// ErrProviderUnavailable reports that the provider could not be reached or is under a temporary outage.
	ErrProviderUnavailable = errors.New("provider is temporarily unavailable")

	// ErrTimeout reports that the provider request exceeded its time bound.
	ErrTimeout = errors.New("provider request timed out")

	// ErrInvalidCredentials reports that the provider rejected the configured credentials.
	ErrInvalidCredentials = errors.New("provider rejected the configured credentials")

	// ErrUnsupportedModel reports that the provider refuses the configured model.
	ErrUnsupportedModel = errors.New("provider does not support the configured model")

	// ErrInvalidConfig reports that the provider configuration or request is incomplete.
	ErrInvalidConfig = errors.New("provider configuration is invalid")

	// ErrMalformedResponse reports that the provider answered outside its documented contract.
	ErrMalformedResponse = errors.New("provider response is malformed")

	// ErrUnexpectedStatus reports that the provider answered with a status its documented contract does not define.
	ErrUnexpectedStatus = errors.New("provider returned an unexpected status")
)

// Request is one summarization call: the prompts the caller built and the token budgets the call may not cross. A provider enforces the output budget, while the caller bounds the input because only the caller can chunk content.
type Request struct {
	SystemPrompt    string
	UserPrompt      string
	MaxInputTokens  int
	MaxOutputTokens int
}

// Result is the normalized outcome of one summarization call; a nil token count records a count the provider did not report.
type Result struct {
	Text         string
	Model        string
	InputTokens  *int32
	OutputTokens *int32
	TotalTokens  *int32
}

// ProviderName is the identifier a stored summary records for the OpenRouter provider this package adapts.
const ProviderName = "openrouter"

// Provider summarizes content behind a provider-neutral contract, keeping callers independent of provider-specific response formats.
type Provider interface {
	// Summarize sends the request to the provider and returns the normalized result, or an error classified with IsRetryable or IsPermanent.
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
