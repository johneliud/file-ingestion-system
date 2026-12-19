package validation

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
)

type HashReader struct {
	source io.Reader
	digest hash.Hash
}

// NewHashReader wraps source so every byte read through it is hashed.
func NewHashReader(source io.Reader) *HashReader {
	return &HashReader{source: source, digest: sha256.New()}
}

// Read fills p from the wrapped source and hashes the bytes it returns.
func (h *HashReader) Read(p []byte) (int, error) {
	read, err := h.source.Read(p)
	_, _ = h.digest.Write(p[:read])

	return read, err
}

// Sum returns the lower-case hex digest of everything read through the reader so far; call it once the stream reached EOF.
func (h *HashReader) Sum() string {
	return hex.EncodeToString(h.digest.Sum(nil))
}
