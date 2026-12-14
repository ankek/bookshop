package archive

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
)

// maxForwardDiscard is how far a forward seek may skip on the live inflater
// before reopening is cheaper in memory and latency terms (R-7).
const maxForwardDiscard = 1 << 20

// reinflateSeeker gives a deflated entry io.ReadSeeker semantics by
// re-opening the inflater. Seeking is lazy: nothing is opened or read until
// the next Read. A read that starts at offset 0 and continues without skipping
// withholds the final byte until the stdlib CRC check at EOF has passed, so
// http.ServeContent ends one byte short of Content-Length on a corrupt entry
// (R-7, A37).
type reinflateSeeker struct {
	open func() (io.ReadCloser, error)
	size int64
	pos  int64 // logical position

	rc     io.ReadCloser
	rcPos  int64 // position of the live inflater
	verify bool  // rc runs from offset 0 without skipping: CRC will be checked
	err    error // first read error, sticky
}

// newReinflateSeeker builds a seeker over an entry of the declared size; open
// returns a fresh inflater positioned at offset 0 (zip.File.Open).
func newReinflateSeeker(open func() (io.ReadCloser, error), size int64) *reinflateSeeker {
	return &reinflateSeeker{open: open, size: size}
}

// Seek follows bytes.Reader: positions past the end are allowed, negative
// ones are an error.
func (s *reinflateSeeker) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = s.pos + offset
	case io.SeekEnd:
		abs = s.size + offset
	default:
		return 0, errors.New("archive: invalid whence")
	}
	if abs < 0 {
		return 0, errors.New("archive: negative position")
	}
	s.pos = abs
	return abs, nil
}

// position brings the inflater to s.pos, reopening when it cannot get there
// by discarding a bounded distance.
func (s *reinflateSeeker) position() error {
	delta := s.pos - s.rcPos
	if s.rc == nil || delta < 0 || delta > maxForwardDiscard {
		if s.rc != nil {
			s.rc.Close()
			s.rc = nil
		}
		rc, err := s.open()
		if err != nil {
			return err
		}
		s.rc, s.rcPos, s.verify = rc, 0, true
		delta = s.pos
	}
	if delta > 0 {
		s.verify = false
		n, err := io.CopyN(io.Discard, s.rc, delta)
		s.rcPos += n
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func (s *reinflateSeeker) fail(err error) error {
	if errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = fmt.Errorf("%w: %w", ErrSizeMismatch, err)
	}
	s.err = err
	return err
}

func (s *reinflateSeeker) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if s.pos >= s.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if err := s.position(); err != nil {
		return 0, s.fail(err)
	}
	limit := len(p)
	if s.verify && s.pos+int64(limit) >= s.size {
		limit = int(s.size - 1 - s.pos)
	}
	if limit == 0 {
		return s.finish(p)
	}
	n, err := s.rc.Read(p[:limit])
	s.pos += int64(n)
	s.rcPos += int64(n)
	if !s.verify && errors.Is(err, zip.ErrChecksum) {
		// A skipped-ahead read makes no CRC claim: the stdlib check at EOF
		// covers bytes this reader never delivered, so it ends cleanly.
		err = io.EOF
	}
	switch {
	case err == nil:
		return n, nil
	case err == io.EOF:
		if n > 0 || s.pos >= s.size {
			return n, nil
		}
		err = io.ErrUnexpectedEOF
	}
	return n, s.fail(err)
}

// finish delivers the final byte of a verified read: the stdlib reader checks
// size and CRC when it reports EOF, so the byte is held until that passes.
func (s *reinflateSeeker) finish(p []byte) (int, error) {
	var last [1]byte
	if _, err := io.ReadFull(s.rc, last[:]); err != nil {
		return 0, s.fail(err)
	}
	var probe [1]byte
	for i := 0; ; i++ {
		n, err := s.rc.Read(probe[:])
		if n > 0 {
			return 0, s.fail(fmt.Errorf("%w: entry inflates past its declared size", ErrSizeMismatch))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, s.fail(err)
		}
		if i > 100 {
			return 0, s.fail(io.ErrNoProgress)
		}
	}
	p[0] = last[0]
	s.pos++
	s.rcPos++
	return 1, nil
}

func (s *reinflateSeeker) Close() error {
	if s.rc == nil {
		return nil
	}
	err := s.rc.Close()
	s.rc = nil
	return err
}

// Err returns the first read error (CRC, size) seen so far.
func (s *reinflateSeeker) Err() error { return s.err }
