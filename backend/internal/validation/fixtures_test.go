package validation

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// ooxmlParts are the package parts a minimal archive of each OOXML type carries; the directory entry is what makes the type recognisable.
var ooxmlParts = map[string]string{
	ExtensionDOCX: "word/document.xml",
	ExtensionXLSX: "xl/workbook.xml",
	ExtensionPPTX: "ppt/presentation.xml",
}

// zipEntry is one entry of a test archive.
type zipEntry struct {
	name string
	body []byte
}

// zipArchive builds a ZIP from the entries, deflating them when compress is set.
func zipArchive(t *testing.T, compress bool, entries ...zipEntry) []byte {
	t.Helper()

	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Store}
		if compress {
			header.Method = zip.Deflate
		}
		part, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("CreateHeader(%q) error = %v", entry.name, err)
		}
		if _, err := part.Write(entry.body); err != nil {
			t.Fatalf("Write(%q) error = %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	return buffer.Bytes()
}

// ooxmlArchive builds a minimal but structurally valid OOXML package for the extension.
func ooxmlArchive(t *testing.T, extension string, compress bool) []byte {
	t.Helper()

	part, ok := ooxmlParts[extension]
	if !ok {
		t.Fatalf("extension %q has no OOXML package part", extension)
	}

	return zipArchive(t, compress,
		zipEntry{name: contentTypesEntry, body: contentTypesBody()},
		zipEntry{name: part, body: partBody(part)},
	)
}

// contentTypesBody is the package part every OOXML format must carry.
func contentTypesBody() []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/></Types>`)
}

// partBody is deterministic filler so a fixture archive differs from its siblings.
func partBody(name string) []byte {
	return fmt.Appendf(nil, "<?xml version=\"1.0\"?><part source=%q/>\n", name)
}

// zeros fills an entry with bytes that deflate by a factor of a thousand.
func zeros(size int) []byte {
	return bytes.Repeat([]byte{0}, size)
}

// incompressibleBytes fills an entry with a deterministic pattern no deflate stage can shrink, so a package can push a part past mimetype's detection window.
func incompressibleBytes(size int) []byte {
	filled := make([]byte, size)
	seed := uint32(0x9e3779b9)
	for index := range filled {
		seed = seed*1664525 + 1013904223
		filled[index] = byte(seed >> 24)
	}

	return filled
}

// pngBytes builds the signature block of a PNG, the binary content mimetype grades as an image rather than text.
func pngBytes() []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), []byte("\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")...)
}

// pdfBytes builds a minimal PDF: the ISO 32000 header, the trailer keyword, and the EOF marker at the end.
func pdfBytes() []byte {
	return []byte("%PDF-1.7\n" +
		"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"xref\n0 2\ntrailer<</Size 2/Root 1 0 R>>\n" +
		"startxref\n123\n%%EOF\n")
}

// pdfWithSize pads a valid PDF with comment lines so it holds exactly total bytes, which exercises the peek boundary.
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

	// Comment lines keep the filler valid PDF syntax and cannot carry a trailer keyword.
	filler := ""
	if padding > 0 {
		filler = strings.Repeat("%", padding-1) + "\n"
	}

	return []byte(header + filler + trailer)
}

// truncatedArchive cuts the trailing bytes off an archive, which loses the central directory.
func truncatedArchive(archive []byte, length int) []byte {
	return archive[:max(0, len(archive)-length)]
}

// findRecord locates the first ZIP record with the signature, which is where a crafted archive is patched.
func findRecord(archive []byte, signature string) int {
	return bytes.Index(archive, []byte(signature))
}

// patchUint16 writes a little-endian field inside a record a test has located.
func patchUint16(archive []byte, offset int, value uint16) {
	binary.LittleEndian.PutUint16(archive[offset:offset+2], value)
}

// patchUint32 writes a little-endian field inside a record a test has located.
func patchUint32(archive []byte, offset int, value uint32) {
	binary.LittleEndian.PutUint32(archive[offset:offset+4], value)
}

// digestOf computes the SHA-256 of the content the way an independent tool would.
func digestOf(content []byte) string {
	sum := sha256.Sum256(content)

	return hex.EncodeToString(sum[:])
}

// deflateBytes compresses body the way a ZIP entry stores it, for hand-built archive records.
func deflateBytes(t *testing.T, body []byte) []byte {
	t.Helper()

	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate.NewWriter() error = %v", err)
	}
	if _, err := writer.Write(body); err != nil {
		t.Fatalf("flate Write() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("flate Close() error = %v", err)
	}

	return compressed.Bytes()
}
