package library

import (
	"strings"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// Decision is what to do with a request given what the library already holds.
type Decision int

const (
	// DecisionDownload: nothing usable in the library, download fresh.
	DecisionDownload Decision = iota
	// DecisionUseExisting: the stored file is at least as good as asked for.
	DecisionUseExisting
	// DecisionReplace: the request is for a better rendition; download and
	// replace the stored file.
	DecisionReplace
)

func (d Decision) String() string {
	switch d {
	case DecisionUseExisting:
		return "use_existing"
	case DecisionReplace:
		return "replace"
	default:
		return "download"
	}
}

// qualityRank orders the linear quality ladder. Atmos is handled separately
// because it is a different rendition, not a higher tier (see platform.Quality).
func qualityRank(q platform.Quality) int {
	switch q {
	case platform.QualityStandard:
		return 0
	case platform.QualityHigh:
		return 1
	case platform.QualityLossless:
		return 2
	case platform.QualityHiRes:
		return 3
	default:
		return -1
	}
}

// ParseStoredQuality parses a stored quality string; ok is false for empty or
// unknown values.
func ParseStoredQuality(s string) (platform.Quality, bool) {
	q, err := platform.ParseQuality(strings.ToLower(strings.TrimSpace(s)))
	if err != nil {
		return platform.QualityStandard, false
	}
	return q, true
}

// Decide compares the stored quality (hasExisting=false when the library has
// no usable file) with the requested one.
//
// Rules: a higher tier on the standard..hires ladder replaces a lower one; an
// equal or lower request reuses the file. An explicit Atmos request replaces a
// non-Atmos file, but a non-Atmos request never replaces an Atmos file, so
// requests at the default quality cannot flip a file back and forth.
func Decide(hasExisting bool, existing, requested platform.Quality) Decision {
	if !hasExisting {
		return DecisionDownload
	}
	if existing == platform.QualityAtmos {
		return DecisionUseExisting
	}
	if requested == platform.QualityAtmos {
		return DecisionReplace
	}
	if qualityRank(requested) > qualityRank(existing) {
		return DecisionReplace
	}
	return DecisionUseExisting
}
