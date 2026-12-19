package extraction

import (
	"bytes"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

var (
	pdfPasswordPad = [32]byte{
		0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41, 0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
		0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80, 0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
	}

	twoPageDocument = [][]byte{textStream("Page one alpha"), textStream("Page two beta")}
)

func pdfDocument(t *testing.T, contents [][]byte, extraTrailer string) []byte {
	t.Helper()

	return documentWithPageCount(t, contents, len(contents), extraTrailer)
}

func documentWithPageCount(t *testing.T, contents [][]byte, pageCount int, extraTrailer string) []byte {
	t.Helper()

	const (
		catalogNumber   = 1
		pageTreeNumber  = 2
		fontNumber      = 3
		firstPageNumber = 4
	)

	pageNumbers := make([]int, len(contents))
	total := firstPageNumber
	for index, content := range contents {
		pageNumbers[index] = total
		total++
		if content != nil {
			total++
		}
	}

	var body bytes.Buffer
	offsets := make([]int, total)
	write := func(number int, dictionary string) {
		offsets[number] = body.Len()
		fmt.Fprintf(&body, "%d 0 obj\n%s\nendobj\n", number, dictionary)
	}
	writeStream := func(number int, dictionary string, content []byte) {
		offsets[number] = body.Len()
		fmt.Fprintf(&body, "%d 0 obj\n%sstream\n", number, dictionary)
		body.Write(content)
		body.WriteString("\nendstream\nendobj\n")
	}
	body.WriteString("%PDF-1.7\n")
	write(catalogNumber, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pageTreeNumber))
	write(pageTreeNumber, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", pageCount, kidReferences(pageNumbers)))
	write(fontNumber, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")

	for index, content := range contents {
		page := pageNumbers[index]
		contentsEntry := ""
		if content != nil {
			writeStream(page+1, fmt.Sprintf("<< /Length %d >>", len(content)), content)
			contentsEntry = fmt.Sprintf(" /Contents %d 0 R", page+1)
		}
		write(page, fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >>%s >>", pageTreeNumber, fontNumber, contentsEntry))
	}

	startOfXref := body.Len()
	_, _ = fmt.Fprintf(&body, "xref\n0 %d\n", total)
	body.WriteString("0000000000 65535 f \n")
	for number := 1; number < total; number++ {
		_, _ = fmt.Fprintf(&body, "%010d 00000 n \n", offsets[number])
	}
	_, _ = fmt.Fprintf(&body, "trailer\n<< /Size %d /Root %d 0 R%s >>\nstartxref\n%d\n%%%%EOF\n", total, catalogNumber, extraTrailer, startOfXref)

	return body.Bytes()
}

func inflatedCountDocument(t *testing.T, contents [][]byte, count int) []byte {
	t.Helper()

	if count <= len(contents) {
		t.Fatalf("declared count %d must exceed the %d pages the tree holds", count, len(contents))
	}

	return documentWithPageCount(t, contents, count, "")
}

func kidReferences(pageNumbers []int) string {
	references := make([]string, len(pageNumbers))
	for index, page := range pageNumbers {
		references[index] = fmt.Sprintf("%d 0 R", page)
	}

	return strings.Join(references, " ")
}

func textStream(lines ...string) []byte {
	var content bytes.Buffer
	content.WriteString("BT /F1 12 Tf 72 720 Td\n")
	for _, line := range lines {
		fmt.Fprintf(&content, "(%s) Tj\n", line)
	}
	content.WriteString("ET\n")

	return content.Bytes()
}

func graphicsStream() []byte {
	return []byte("0 0 100 100 re f\n")
}

func encryptedPDF(t *testing.T, userPassword string) []byte {
	t.Helper()

	const (
		ownerPassword = "owner-password"
		permissions   = int32(-44)
	)
	fileID := bytes.Repeat([]byte{0x5a}, 16)

	ownerEntry := rc4Crypt(t, md5Sum(paddedPassword(ownerPassword))[:5], paddedPassword(userPassword))
	fileKey := md5Sum(paddedPassword(userPassword), ownerEntry, permissionsBytes(permissions), fileID)[:5]
	userEntry := rc4Crypt(t, fileKey, pdfPasswordPad[:])

	trailer := fmt.Sprintf(" /ID [<%x>] /Encrypt << /Filter /Standard /V 1 /R 2 /Length 40 /O <%x> /U <%x> /P %d >>",
		fileID, ownerEntry, userEntry, permissions)

	return pdfDocument(t, [][]byte{textStream("encrypted page text")}, trailer)
}

func encryptedPDFWithDictionary(t *testing.T, encryption string) []byte {
	t.Helper()

	return pdfDocument(t, [][]byte{textStream("encrypted page text")}, " /Encrypt "+encryption)
}

func paddedPassword(password string) []byte {
	if len(password) >= len(pdfPasswordPad) {
		return []byte(password[:len(pdfPasswordPad)])
	}

	return append([]byte(password), pdfPasswordPad[len(password):]...)
}

func md5Sum(parts ...[]byte) []byte {
	digest := md5.New()
	for _, part := range parts {
		digest.Write(part)
	}

	return digest.Sum(nil)
}

func rc4Crypt(t *testing.T, key, data []byte) []byte {
	t.Helper()

	cipher, err := rc4.NewCipher(key)
	if err != nil {
		t.Fatalf("rc4.NewCipher() error = %v", err)
	}
	out := make([]byte, len(data))
	cipher.XORKeyStream(out, data)

	return out
}

func permissionsBytes(permissions int32) []byte {
	rendered := make([]byte, 4)
	binary.LittleEndian.PutUint32(rendered, uint32(permissions))

	return rendered
}
