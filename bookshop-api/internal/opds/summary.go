package opds

import (
	"strconv"
	"strings"
)

const (
	summaryMaxRunes = 1000
	summaryEllipsis = "..."
	drmNote         = "DRM protected."
)

// SummaryInput is everything the entry summary is built from.
type SummaryInput struct {
	Description  string
	SeriesName   string
	SeriesNumber *float64
	DRM          bool
}

// BuildSummary assembles the plain-text entry summary.
func BuildSummary(in SummaryInput) string {
	text := strings.Join(strings.Fields(clean(stripMarkup(in.Description))), " ")
	if name := strings.Join(strings.Fields(clean(in.SeriesName)), " "); name != "" && in.SeriesNumber != nil {
		prefix := name + " #" + strconv.FormatFloat(*in.SeriesNumber, 'f', -1, 64) + "."
		if text != "" {
			prefix += " "
		}
		text = prefix + text
	}
	if r := []rune(text); len(r) > summaryMaxRunes {
		text = string(r[:summaryMaxRunes-len(summaryEllipsis)]) + summaryEllipsis
	}
	switch {
	case !in.DRM:
		return text
	case text == "":
		return drmNote
	}
	return text + " " + drmNote
}
