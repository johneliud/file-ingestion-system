package validation

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func pngBytes() []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), []byte("\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")...)
}

func pdfBytes() []byte {
	return []byte("%PDF-1.7\n" +
		"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"xref\n0 2\ntrailer<</Size 2/Root 1 0 R>>\n" +
		"startxref\n123\n%%EOF\n")
}

func pdfWithSize(t *testing.T, total int) []byte {
	t.Helper()

	const (
		header  = "%PDF-1.7\n"
		trailer = "startxref\n0\n%%EOF\n"
	)
	padding := total - len(header) - len(trailer)
	if padding < 0 {
		t.Fatalf("a PDF cannot be shorter than %d bytes, got %d", len(header)+len(trailer), total)
	}

	filler := ""
	if padding > 0 {
		filler = strings.Repeat("%", padding-1) + "\n"
	}

	return []byte(header + filler + trailer)
}

func digestOf(content []byte) string {
	sum := sha256.Sum256(content)

	return hex.EncodeToString(sum[:])
}
