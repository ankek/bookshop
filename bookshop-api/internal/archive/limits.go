// Package archive reads zip containers defensively: it indexes the central
// directory, filters hostile entries and classifies the archive. It performs
// no I/O beyond the injected io.ReaderAt (specs/005-zip-archive-support,
// contracts/archive-package.md).
package archive

import "time"

// IndexerVersion is bumped whenever the hostile filter changes; it is part of
// IndexSignature.
const IndexerVersion = 1

// Limits bound what a single archive may cost.
type Limits struct {
	MaxEntries     int
	MaxNameBytes   int
	MaxSegments    int
	RatioMinOutput int64
	MaxRatio       int64
	MemSpill       int64
	IndexTimeout   time.Duration
}

// DefaultLimits returns the code constants of A22 (no environment knobs).
func DefaultLimits() Limits {
	return Limits{
		MaxEntries:     10_000,
		MaxNameBytes:   1024,
		MaxSegments:    32,
		RatioMinOutput: 1 << 20,
		MaxRatio:       100,
		MemSpill:       16 << 20,
		IndexTimeout:   30 * time.Second,
	}
}
