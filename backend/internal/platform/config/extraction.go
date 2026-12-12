package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	extractionTimeoutVariable     = "EXTRACTION_TIMEOUT"
	extractionMaxPDFBytesVariable = "EXTRACTION_MAX_PDF_BYTES"
	extractionMaxPagesVariable    = "EXTRACTION_MAX_PAGES"

	defaultExtractionTimeout     = 90 * time.Second
	defaultExtractionMaxPDFBytes = int64(25 * 1024 * 1024)
	defaultExtractionMaxPages    = 1000
)

// ExtractionConfig holds the bounds one extraction may not cross, which only the worker process loads because only the worker extracts.
type ExtractionConfig struct {
	Timeout     time.Duration
	MaxPDFBytes int64
	MaxPages    int
}

// loadExtractionConfig loads the extraction limits, falling back to the specification defaults for the variables that are absent.
func loadExtractionConfig() (ExtractionConfig, error) {
	timeout := defaultExtractionTimeout
	if value, ok := os.LookupEnv(extractionTimeoutVariable); ok {
		parsed, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || parsed <= 0 {
			return ExtractionConfig{}, fmt.Errorf("%s must be a positive duration", extractionTimeoutVariable)
		}
		timeout = parsed
	}

	maxPDFBytes := defaultExtractionMaxPDFBytes
	if value, ok := os.LookupEnv(extractionMaxPDFBytesVariable); ok {
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || parsed <= 0 {
			return ExtractionConfig{}, fmt.Errorf("%s must be a positive number of bytes", extractionMaxPDFBytesVariable)
		}
		maxPDFBytes = parsed
	}

	maxPages := defaultExtractionMaxPages
	if value, ok := os.LookupEnv(extractionMaxPagesVariable); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 1 {
			return ExtractionConfig{}, fmt.Errorf("%s must be an integer greater than zero", extractionMaxPagesVariable)
		}
		maxPages = parsed
	}

	return ExtractionConfig{
		Timeout:     timeout,
		MaxPDFBytes: maxPDFBytes,
		MaxPages:    maxPages,
	}, nil
}
