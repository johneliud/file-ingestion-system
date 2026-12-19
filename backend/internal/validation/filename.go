package validation

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxFilenameLength = 255

// SanitizeFilename reduces a client-supplied filename to display metadata: it strips directory components, rejects control characters and invalid UTF-8, and truncates on a rune boundary.
func SanitizeFilename(name string) (string, error) {
	sanitized := pathBase(name)
	if sanitized == "" || sanitized == "." || sanitized == ".." {
		return "", fmt.Errorf("%w: %q has no usable name", ErrInvalidFilename, name)
	}
	if !utf8.ValidString(sanitized) {
		return "", fmt.Errorf("%w: %q is not valid UTF-8", ErrInvalidFilename, name)
	}
	for _, character := range sanitized {
		if unicode.IsControl(character) {
			return "", fmt.Errorf("%w: %q contains control characters", ErrInvalidFilename, name)
		}
	}
	if utf8.RuneCountInString(sanitized) > MaxFilenameLength {
		sanitized = truncateRunes(sanitized, MaxFilenameLength)
	}

	return sanitized, nil
}

func pathBase(name string) string {
	if index := strings.LastIndexAny(name, `/\`); index >= 0 {
		return name[index+1:]
	}

	return name
}

func truncateRunes(s string, limit int) string {
	counted := 0
	for index := range s {
		if counted == limit {
			return s[:index]
		}
		counted++
	}

	return s
}
