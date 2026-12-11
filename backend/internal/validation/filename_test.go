package validation

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeFilenameStripsPathComponents(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		want     string
	}{
		{"a plain name", "report.pdf", "report.pdf"},
		{"a unix traversal", "../../etc/passwd", "passwd"},
		{"a windows traversal", `..\..\windows\evil.txt`, "evil.txt"},
		{"a windows path", `C:\Users\me\report.docx`, "report.docx"},
		{"a mixed path", `dir\sub\name.pptx`, "name.pptx"},
		{"a hidden file", ".config", ".config"},
		{"a name with spaces", "  my notes.txt  ", "  my notes.txt  "},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sanitized, err := SanitizeFilename(testCase.filename)
			if err != nil {
				t.Fatalf("SanitizeFilename(%q) error = %v, want none", testCase.filename, err)
			}
			if sanitized != testCase.want {
				t.Errorf("SanitizeFilename(%q) = %q, want %q", testCase.filename, sanitized, testCase.want)
			}
		})
	}
}

func TestSanitizeFilenameRejectsControlCharacters(t *testing.T) {
	for _, filename := range []string{
		"a\x00b.txt",
		"line\nbreak.txt",
		"tab\tseparated.txt",
		"delete\x7fchar.txt",
	} {
		t.Run("", func(t *testing.T) {
			if _, err := SanitizeFilename(filename); !errors.Is(err, ErrInvalidFilename) {
				t.Fatalf("SanitizeFilename(%q) error = %v, want %v", filename, err, ErrInvalidFilename)
			}
		})
	}
}

func TestSanitizeFilenameRejectsUnusableNames(t *testing.T) {
	for _, filename := range []string{
		"",
		"/",
		`\`,
		"../",
		".",
		"..",
		"./",
		"\xff\xfe invalid utf-8.txt",
	} {
		t.Run("", func(t *testing.T) {
			if _, err := SanitizeFilename(filename); !errors.Is(err, ErrInvalidFilename) {
				t.Fatalf("SanitizeFilename(%q) error = %v, want %v", filename, err, ErrInvalidFilename)
			}
		})
	}
}

func TestSanitizeFilenameEnforcesTheLengthLimit(t *testing.T) {
	t.Run("a name at the limit is kept", func(t *testing.T) {
		filename := strings.Repeat("a", MaxFilenameLength-4) + ".txt"

		sanitized, err := SanitizeFilename(filename)
		if err != nil {
			t.Fatalf("SanitizeFilename() error = %v, want none", err)
		}
		if utf8.RuneCountInString(sanitized) != MaxFilenameLength {
			t.Errorf("the sanitized name holds %d characters, want %d", utf8.RuneCountInString(sanitized), MaxFilenameLength)
		}
	})

	t.Run("a longer name is truncated on a rune boundary", func(t *testing.T) {
		// "é" is two bytes, so a byte-oriented cut would leave invalid UTF-8 behind.
		filename := strings.Repeat("é", MaxFilenameLength+1) + ".pdf"

		sanitized, err := SanitizeFilename(filename)
		if err != nil {
			t.Fatalf("SanitizeFilename() error = %v, want none", err)
		}
		if utf8.RuneCountInString(sanitized) != MaxFilenameLength {
			t.Errorf("the sanitized name holds %d characters, want %d", utf8.RuneCountInString(sanitized), MaxFilenameLength)
		}
		if !utf8.ValidString(sanitized) {
			t.Error("the sanitized name is not valid UTF-8, want a cut on a rune boundary")
		}
	})
}
