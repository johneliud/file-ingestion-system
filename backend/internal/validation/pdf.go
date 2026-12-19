package validation

import (
	"bytes"
	"fmt"
)

const (
	pdfSignature = "%PDF-"

	pdfStartxrefKeyword = "startxref"

	pdfEOFMarker = "%%EOF"

	pdfTailBytes = 64

	pdfPadding = "\r\n\t\f\v "
)

type pdfTrailer struct {
	total        int64
	carry        []byte
	sawStartxref bool
	tail         []byte
}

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

func (p *pdfTrailer) validate() error {
	if !p.sawStartxref {
		return fmt.Errorf("%w: the trailer has no %q keyword", ErrInvalidPDF, pdfStartxrefKeyword)
	}
	if !bytes.HasSuffix(bytes.TrimRight(p.tail, pdfPadding), []byte(pdfEOFMarker)) {
		return fmt.Errorf("%w: the content does not end with an %q marker", ErrInvalidPDF, pdfEOFMarker)
	}

	return nil
}
