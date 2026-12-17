package validation

import (
	"bytes"
	"fmt"
)

const (
	// pdfSignature is the header ISO 32000 requires every PDF to open with.
	pdfSignature = "%PDF-"

	// pdfStartxrefKeyword is the trailer keyword a reader follows to the cross-reference table.
	pdfStartxrefKeyword = "startxref"

	// pdfEOFMarker is the line every PDF trailer must end with.
	pdfEOFMarker = "%%EOF"

	// pdfTailBytes bounds the stream tail kept for the EOF check.
	pdfTailBytes = 64

	// pdfPadding is the trailing whitespace a conforming writer may leave after the EOF marker.
	pdfPadding = "\r\n\t\f\v "
)

// pdfTrailer holds the streaming facts a PDF structure check needs: the header signature, the trailer keyword, and a bounded tail of the stream.
type pdfTrailer struct {
	total        int64
	carry        []byte
	sawStartxref bool
	tail         []byte
}

// Write inspects one chunk of the PDF stream: the first chunk must open with the ISO 32000 signature, and every chunk feeds the trailer tracking.
func (p *pdfTrailer) Write(chunk []byte) (int, error) {
	if p.total == 0 && len(chunk) > 0 && !bytes.HasPrefix(chunk, []byte(pdfSignature)) {
		return 0, fmt.Errorf("%w: the content does not start with %q", ErrInvalidPDF, pdfSignature)
	}
	p.total += int64(len(chunk))

	if !p.sawStartxref {
		p.carry = append(p.carry, chunk...)
		if bytes.Contains(p.carry, []byte(pdfStartxrefKeyword)) {
			p.sawStartxref = true
		}
		// The keyword may straddle a chunk boundary, so only its first bytes are kept as carry.
		if carry := len(pdfStartxrefKeyword) - 1; len(p.carry) > carry {
			p.carry = p.carry[len(p.carry)-carry:]
		}
	}
	p.tail = append(p.tail, chunk...)
	if len(p.tail) > pdfTailBytes {
		p.tail = p.tail[len(p.tail)-pdfTailBytes:]
	}

	return len(chunk), nil
}

// validate reports whether the streamed chunks carried the PDF structure; the cross-reference offset is not dereferenced because a streaming read cannot seek to it.
func (p *pdfTrailer) validate() error {
	if !p.sawStartxref {
		return fmt.Errorf("%w: the trailer has no %q keyword", ErrInvalidPDF, pdfStartxrefKeyword)
	}
	if !bytes.HasSuffix(bytes.TrimRight(p.tail, pdfPadding), []byte(pdfEOFMarker)) {
		return fmt.Errorf("%w: the content does not end with an %q marker", ErrInvalidPDF, pdfEOFMarker)
	}

	return nil
}
