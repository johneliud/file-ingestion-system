package summarizer

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

type Chunk struct {
	Index      int
	PageNumber *int
	Text       string
}

type section struct {
	chunks []Chunk
}

var ErrTooManySections = errors.New("content needs more sections than the configured maximum")

func orderedChunks(chunks []Chunk) []Chunk {
	ordered := make([]Chunk, len(chunks))
	copy(ordered, chunks)
	sort.SliceStable(ordered, func(first, second int) bool { return ordered[first].Index < ordered[second].Index })

	return ordered
}

func splitSections(chunks []Chunk, inputBudget, charactersPerToken, maxSections int) ([]section, error) {
	if inputBudget < 1 {
		return nil, errors.New("split sections: section input budget must be positive")
	}
	if maxSections < 1 {
		return nil, errors.New("split sections: maximum sections must be positive")
	}

	var sections []section
	for start := 0; start < len(chunks); {
		end := packChunks(chunks, start, inputBudget, charactersPerToken)
		if end < len(chunks) && samePage(chunks[end-1], chunks[end]) {
			end = pageBoundary(chunks, start, end)
		}
		sections = append(sections, section{chunks: chunks[start:end]})
		start = end
	}

	if len(sections) > maxSections {
		return nil, fmt.Errorf("split sections: %d sections exceed the configured maximum of %d: %w",
			len(sections), maxSections, ErrTooManySections)
	}

	return sections, nil
}

func packChunks(chunks []Chunk, start, inputBudget, charactersPerToken int) int {
	end := start
	tokens := 0
	for end < len(chunks) {
		cost := estimateTokens(utf8.RuneCountInString(chunks[end].Text), charactersPerToken)
		if end > start && tokens+cost > inputBudget {
			break
		}
		tokens += cost
		end++
	}

	return end
}

func pageBoundary(chunks []Chunk, start, end int) int {
	for index := end - 1; index > start; index-- {
		if !samePage(chunks[index-1], chunks[index]) {
			return index
		}
	}

	return end
}

func samePage(first, second Chunk) bool {
	if first.PageNumber == nil || second.PageNumber == nil {
		return first.PageNumber == nil && second.PageNumber == nil
	}

	return *first.PageNumber == *second.PageNumber
}

func (s section) text() string {
	texts := make([]string, 0, len(s.chunks))
	for _, chunk := range s.chunks {
		texts = append(texts, chunk.Text)
	}

	return strings.Join(texts, "\n\n")
}

func (s section) chunkIndices() []int32 {
	indices := make([]int32, 0, len(s.chunks))
	for _, chunk := range s.chunks {
		indices = append(indices, int32(chunk.Index))
	}

	return indices
}

func sameChunkIndices(planned section, stored []int32) bool {
	if len(planned.chunks) != len(stored) {
		return false
	}

	for position, chunk := range planned.chunks {
		if int32(chunk.Index) != stored[position] {
			return false
		}
	}

	return true
}

func hasContent(chunks []Chunk) bool {
	for _, chunk := range chunks {
		if strings.TrimSpace(chunk.Text) != "" {
			return true
		}
	}

	return false
}
