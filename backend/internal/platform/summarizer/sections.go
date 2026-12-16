package summarizer

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Chunk is one ordered piece of extracted content the engine summarizes, numbered from one and naming the page it came from when the format has pages.
type Chunk struct {
	Index      int
	PageNumber *int
	Text       string
}

// section is one pack of consecutive chunks that a single provider call summarizes.
type section struct {
	chunks []Chunk
}

// ErrTooManySections reports that the content needs more sections than the configured maximum allows, so it fails instead of being truncated.
var ErrTooManySections = errors.New("content needs more sections than the configured maximum")

// orderedChunks returns the chunks in chunk_index order, because the fingerprint, the packing, and the stored source indices all derive from that order.
func orderedChunks(chunks []Chunk) []Chunk {
	ordered := make([]Chunk, len(chunks))
	copy(ordered, chunks)
	sort.SliceStable(ordered, func(first, second int) bool { return ordered[first].Index < ordered[second].Index })

	return ordered
}

// splitSections packs the ordered chunks into the fewest sections the input budget allows, breaking at a page boundary where it can and never emitting an empty section.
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
			// The budget broke the section inside a page, so the break moves back to where that page began and the page travels whole.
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

// packChunks returns the exclusive end of the run of chunks that fits the budget, where a first chunk that alone exceeds the budget still forms its own section so no content is dropped.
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

// pageBoundary returns the latest index inside a section where the page changes, which is where the page the budget broke inside began.
func pageBoundary(chunks []Chunk, start, end int) int {
	for index := end - 1; index > start; index-- {
		if !samePage(chunks[index-1], chunks[index]) {
			return index
		}
	}

	return end
}

// samePage reports whether two chunks carry the same source page, where a format without pages changes page nowhere.
func samePage(first, second Chunk) bool {
	if first.PageNumber == nil || second.PageNumber == nil {
		return first.PageNumber == nil && second.PageNumber == nil
	}

	return *first.PageNumber == *second.PageNumber
}

// text joins the chunk texts of the section in order, separated so a boundary between two chunks cannot fuse their words.
func (s section) text() string {
	texts := make([]string, 0, len(s.chunks))
	for _, chunk := range s.chunks {
		texts = append(texts, chunk.Text)
	}

	return strings.Join(texts, "\n\n")
}

// chunkIndices lists the chunk_index values the section covers, in order.
func (s section) chunkIndices() []int32 {
	indices := make([]int32, 0, len(s.chunks))
	for _, chunk := range s.chunks {
		indices = append(indices, int32(chunk.Index))
	}

	return indices
}

// sameChunkIndices reports whether the planned section covers exactly the chunk indices a stored section recorded.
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

// hasContent reports whether any chunk carries text, so a text-free extraction fails before a provider call is made.
func hasContent(chunks []Chunk) bool {
	for _, chunk := range chunks {
		if strings.TrimSpace(chunk.Text) != "" {
			return true
		}
	}

	return false
}
