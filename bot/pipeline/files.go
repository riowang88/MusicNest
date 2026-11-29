package pipeline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const appleMusicPlatformName = "applemusic"

// SanitizeFileName replaces path-hostile characters and bounds the name to a
// single filesystem component.
func SanitizeFileName(name string) string {
	replacer := strings.NewReplacer("/", " ", "?", " ", "*", " ", ":", " ", "|", " ", "\\", " ", "<", " ", ">", " ", "\"", " ")
	cleaned := strings.TrimSpace(replacer.Replace(name))
	if cleaned == "" {
		return "file"
	}
	const maxComponentBytes = 180
	ext := filepath.Ext(cleaned)
	base := strings.TrimSuffix(cleaned, ext)
	if ext == cleaned {
		base = cleaned
		ext = ""
	}
	if ext != "" && len(ext) > maxComponentBytes/2 {
		ext = TruncateUTF8Bytes(ext, maxComponentBytes/2)
	}
	baseBudget := maxComponentBytes - len(ext)
	if baseBudget <= 0 {
		baseBudget = maxComponentBytes
		ext = ""
	}
	base = strings.TrimSpace(base)
	if base == "" {
		base = "file"
	}
	return TruncateUTF8Bytes(base, baseBudget) + ext
}

func TruncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	truncated := s[:maxBytes]
	for !utf8.ValidString(truncated) && len(truncated) > 0 {
		truncated = truncated[:len(truncated)-1]
	}
	return strings.TrimSpace(truncated)
}

func CleanupFiles(paths ...string) error {
	var cleanupErrs []error
	for _, p := range paths {
		if p == "" {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("remove %q: %w", p, err))
		}
	}
	return errors.Join(cleanupErrs...)
}

func IsAppleMusicPlatform(platformName string) bool {
	return strings.EqualFold(strings.TrimSpace(platformName), appleMusicPlatformName)
}
