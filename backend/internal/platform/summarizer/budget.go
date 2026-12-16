package summarizer

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// DefaultCharactersPerToken is the fallback estimate of how many characters one token holds; it is a coarse estimate of common English prose, not a count a provider reports.
const DefaultCharactersPerToken = 4

// The defaults below bound one attempt when the configuration leaves a value unset; they are engine decisions, not provider or specification values.
const (
	// DefaultSystemPromptTokens estimates the prompt overhead every call pays, which the input budget reserves for it.
	DefaultSystemPromptTokens = 512

	// DefaultOutputReserveTokens reserves the input budget the provider spends on its answer.
	DefaultOutputReserveTokens = 512

	// DefaultSafetyMarginTokens absorbs the error of the characters-per-token estimate.
	DefaultSafetyMarginTokens = 128

	// DefaultSectionOutputTokens bounds the answer of one section call, which is a note rather than the final summary.
	DefaultSectionOutputTokens = 512

	// DefaultMaxSections bounds how many sections one document is divided into, so a document the budget cannot hold fails instead of spending unbounded provider calls.
	DefaultMaxSections = 8
)

// Config bounds one summarization attempt. A zero field falls back to its named default, and the token budgets come from the provider configuration.
type Config struct {
	// MaxInputTokens is the input budget a provider request may not cross.
	MaxInputTokens int

	// MaxOutputTokens is the output budget the final answer may not cross.
	MaxOutputTokens int

	// CharactersPerToken estimates how many characters one token holds.
	CharactersPerToken int

	// SystemPromptTokens estimates the prompt overhead one call pays.
	SystemPromptTokens int

	// OutputReserveTokens reserves the input budget the provider's answer consumes.
	OutputReserveTokens int

	// SafetyMarginTokens absorbs the error of the characters-per-token estimate.
	SafetyMarginTokens int

	// SectionOutputTokens bounds the answer of one section call.
	SectionOutputTokens int

	// MaxSections is the largest number of sections one document is divided into.
	MaxSections int
}

// budget is the resolved token arithmetic of one attempt, computed once so a misconfigured engine fails at construction instead of mid-document.
type budget struct {
	maxInputTokens      int
	sectionInputTokens  int
	sectionOutputTokens int
	combineOutputTokens int
	charactersPerToken  int
}

// ErrInputOverBudget reports that one call would have to carry more document text than the usable input budget allows, so the attempt fails instead of the content being truncated.
var ErrInputOverBudget = errors.New("document text exceeds the usable input budget of one call")

// sectionOverBudget names the first planned section whose estimated document text exceeds the usable per-call input budget, which only a chunk that alone exceeds the budget can cause because the packing already respects that budget everywhere else.
func sectionOverBudget(sections []section, limits budget) error {
	for position, planned := range sections {
		estimated := 0
		for _, chunk := range planned.chunks {
			estimated += estimateTokens(utf8.RuneCountInString(chunk.Text), limits.charactersPerToken)
		}
		if estimated > limits.sectionInputTokens {
			return fmt.Errorf("section %d needs an estimated %d tokens of document text against the usable per-call input budget of %d: %w",
				position+1, estimated, limits.sectionInputTokens, ErrInputOverBudget)
		}
	}

	return nil
}

// estimateTokens estimates the token count of characters, rounding up because an estimate must never understate a cost the budget has to carry.
func estimateTokens(characters, charactersPerToken int) int {
	if characters <= 0 {
		return 0
	}

	return (characters + charactersPerToken - 1) / charactersPerToken
}

// sectionInputBudget computes the tokens one section may spend on document text: the input budget minus the prompt overhead, the reserved output tokens, and the safety margin.
func sectionInputBudget(maxInputTokens, systemPromptTokens, outputReserveTokens, safetyMarginTokens int) int {
	remaining := maxInputTokens - systemPromptTokens - outputReserveTokens - safetyMarginTokens
	if remaining < 0 {
		return 0
	}

	return remaining
}

// resolveBudget validates the configuration and resolves its defaults, refusing values that would leave an attempt unbounded or leave no room for document text.
func resolveBudget(config Config) (budget, error) {
	systemPromptTokens := config.SystemPromptTokens
	if systemPromptTokens == 0 {
		systemPromptTokens = DefaultSystemPromptTokens
	}
	outputReserveTokens := config.OutputReserveTokens
	if outputReserveTokens == 0 {
		outputReserveTokens = DefaultOutputReserveTokens
	}
	safetyMarginTokens := config.SafetyMarginTokens
	if safetyMarginTokens == 0 {
		safetyMarginTokens = DefaultSafetyMarginTokens
	}

	resolved := budget{
		maxInputTokens:      config.MaxInputTokens,
		combineOutputTokens: config.MaxOutputTokens,
		charactersPerToken:  config.CharactersPerToken,
		sectionOutputTokens: config.SectionOutputTokens,
	}
	if resolved.charactersPerToken == 0 {
		resolved.charactersPerToken = DefaultCharactersPerToken
	}
	if resolved.sectionOutputTokens == 0 {
		resolved.sectionOutputTokens = DefaultSectionOutputTokens
	}

	switch {
	case resolved.maxInputTokens < 1:
		return budget{}, errors.New("summarizer configuration: maximum input tokens must be positive")
	case resolved.combineOutputTokens < 1:
		return budget{}, errors.New("summarizer configuration: maximum output tokens must be positive")
	case resolved.sectionOutputTokens < 1:
		return budget{}, errors.New("summarizer configuration: section output tokens must be positive")
	case resolved.charactersPerToken < 1:
		return budget{}, errors.New("summarizer configuration: characters per token must be positive")
	case systemPromptTokens < 0:
		return budget{}, errors.New("summarizer configuration: system prompt tokens must not be negative")
	case outputReserveTokens < 0:
		return budget{}, errors.New("summarizer configuration: output reserve tokens must not be negative")
	case safetyMarginTokens < 0:
		return budget{}, errors.New("summarizer configuration: safety margin tokens must not be negative")
	}

	resolved.sectionInputTokens = sectionInputBudget(
		resolved.maxInputTokens, systemPromptTokens, outputReserveTokens, safetyMarginTokens,
	)
	if resolved.sectionInputTokens < 1 {
		return budget{}, errors.New("summarizer configuration: the input budget leaves no room for document text")
	}

	return resolved, nil
}
