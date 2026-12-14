package dedup

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

// groupConfidence rates a group's members: LOW if a member joined on ISBN-13
// alone with a title unlike the majority title, the majority title is at most
// two runes or all digits, or two members are blocked from each other (language
// or series number) yet joined through a third (A15); else HIGH.
func groupConfidence(members []Member) Confidence {
	titles := make([]string, len(members))
	for i := range members {
		titles[i] = NormalizeTitle(members[i].Title)
	}
	return confidenceFor(members, titles)
}

// confidenceFor is groupConfidence with the members' normalized titles
// already computed (titles[i] belongs to members[i]).
func confidenceFor(members []Member, titles []string) Confidence {
	major := majorityTitle(titles)
	if utf8.RuneCountInString(major) <= 2 || allDigits(major) {
		return ConfidenceLow
	}
	var lang, series string
	for i := range members {
		m := &members[i]
		if len(m.Reasons) == 1 && m.Reasons[0] == ReasonISBN13 && titles[i] != major {
			return ConfidenceLow
		}
		if l := m.Language; l != "" {
			if lang != "" && l != lang {
				return ConfidenceLow
			}
			lang = l
		}
		if s := m.SeriesNumber; s != "" {
			if series != "" && s != series {
				return ConfidenceLow
			}
			series = s
		}
	}
	return ConfidenceHigh
}

// majorityTitle is the most frequent title; ties go to the smallest.
func majorityTitle(titles []string) string {
	sorted := slices.Clone(titles)
	slices.Sort(sorted)
	best, bestN := "", 0
	for i := 0; i < len(sorted); {
		j := i
		for j < len(sorted) && sorted[j] == sorted[i] {
			j++
		}
		if j-i > bestN {
			best, bestN = sorted[i], j-i
		}
		i = j
	}
	return best
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
