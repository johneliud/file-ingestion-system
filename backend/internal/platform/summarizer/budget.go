package summarizer

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

const DefaultCharactersPerToken = 4

const (
	DefaultSystemPromptTokens = 512

	DefaultOutputReserveTokens = 512

	DefaultSafetyMarginTokens = 128

	DefaultSectionOutputTokens = 512

	DefaultMaxSections = 8
)

type Config struct {
	MaxInputTokens int

	MaxOutputTokens int

	CharactersPerToken int

	SystemPromptTokens int

	OutputReserveTokens int

	SafetyMarginTokens int

	SectionOutputTokens int

	MaxSections int
}

type budget struct {
	maxInputTokens      int
	sectionInputTokens  int
	sectionOutputTokens int
	combineOutputTokens int
	charactersPerToken  int
}

var ErrInputOverBudget = errors.New("document text exceeds the usable input budget of one call")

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

func estimateTokens(characters, charactersPerToken int) int {
	if characters <= 0 {
		return 0
	}

	return (characters + charactersPerToken - 1) / charactersPerToken
}

func sectionInputBudget(maxInputTokens, systemPromptTokens, outputReserveTokens, safetyMarginTokens int) int {
	remaining := maxInputTokens - systemPromptTokens - outputReserveTokens - safetyMarginTokens
	if remaining < 0 {
		return 0
	}

	return remaining
}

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
