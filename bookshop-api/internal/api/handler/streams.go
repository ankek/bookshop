package handler

import (
	"fmt"
	"strconv"
	"strings"
)

// inflateSlots is the number of deflated archive entries that may be streamed
// at once (NFR-004). Every Book handler shares this one channel, so the REST
// and OPDS routes draw on the same budget. Stored entries and loose files never
// take a slot.
const inflateSlots = 8

var inflateSem = make(chan struct{}, inflateSlots)

// tryAcquireInflate takes a slot without blocking; false means all are busy.
func tryAcquireInflate() bool {
	select {
	case inflateSem <- struct{}{}:
		return true
	default:
		return false
	}
}

// releaseInflate returns a slot taken by tryAcquireInflate.
func releaseInflate() { <-inflateSem }

// parseEntryCRC parses the "crc32:%08x" hash an archive entry row carries.
func parseEntryCRC(hash string) (uint32, error) {
	h, ok := strings.CutPrefix(hash, "crc32:")
	if !ok {
		return 0, fmt.Errorf("entry hash %q is not crc32:<hex>", hash)
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("entry hash %q: %w", hash, err)
	}
	return uint32(v), nil
}
