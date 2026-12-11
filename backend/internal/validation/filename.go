package validation

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxFilenameLength is the rune limit a filename is truncated to, matching the column that stores it as display metadata.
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

// pathBase keeps the last component of a name a client may have sent with path separators of either family.
func pathBase(name string) string {
	if index := strings.LastIndexAny(name, `/\`); index >= 0 {
		return name[index+1:]
	}

	return name
}

// truncateRunes cuts s to at most limit characters without splitting a multi-byte rune, so the stored value stays valid UTF-8.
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
