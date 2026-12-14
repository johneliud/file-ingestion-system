package summarizer

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// ContentFingerprint hashes the concatenated chunk texts into the run fingerprint that tells a retry whether its stored sections still back the content it is about to summarize.
func ContentFingerprint(chunks []Chunk) string {
	var text strings.Builder
	for _, chunk := range chunks {
		text.WriteString(chunk.Text)
	}
	sum := sha256.Sum256([]byte(text.String()))

	return hex.EncodeToString(sum[:])
}
