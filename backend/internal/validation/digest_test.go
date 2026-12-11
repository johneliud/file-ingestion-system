package validation

import (
	"bytes"
	"io"
	"testing"
)

func TestHashReaderPassesBytesThroughAndDigestsThem(t *testing.T) {
	content := ooxmlArchive(t, ExtensionDOCX, true)

	reader := NewHashReader(bytes.NewReader(content))
	passed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !bytes.Equal(passed, content) {
		t.Fatalf("the reader passed %d bytes, want the full %d of the content", len(passed), len(content))
	}
	if digest := reader.Sum(); digest != digestOf(content) {
		t.Errorf("Sum() = %q, want the independently computed %q", digest, digestOf(content))
	}
}

func TestHashReaderDigestsWhatHasBeenReadSoFar(t *testing.T) {
	prefix := pdfWithSize(t, 4096)

	reader := NewHashReader(bytes.NewReader(prefix))
	if _, err := io.ReadFull(reader, make([]byte, 1024)); err != nil {
		t.Fatalf("ReadFull() error = %v", err)
	}
	if digest := reader.Sum(); digest != digestOf(prefix[:1024]) {
		t.Errorf("Sum() = %q, want the digest of the 1024 bytes read so far", digest)
	}
}

func TestDigestOfMatchesThePublishedSha256(t *testing.T) {
	// The published digest of "abc" pins the helper to an independently computed value.
	const published = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

	if digest := digestOf([]byte("abc")); digest != published {
		t.Fatalf("digestOf(\"abc\") = %q, want %q", digest, published)
	}
}
