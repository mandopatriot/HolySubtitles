package media

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
)

// mp4Boxes is the most boxes looked at. Real files have a few dozen up to the
// end of their moov; a damaged one can have any number.
const mp4Boxes = 2000

// MP4Length is how long an MP4 of size bytes says it is, in ms: its longest
// track, from moov/mvhd. That is all the plugin reads of an MP4. It is 0 for a
// file that doesn't say so in a way to trust: no moov, one cut off or damaged,
// or a fragmented one, whose mvhd doesn't count the fragments. Only a file that
// can't be read is an error.
func MP4Length(r io.ReaderAt, size int64) (ms int64, err error) {
	at, end, inMoov := int64(0), size, false
	for range mp4Boxes {
		if at == end && inMoov {
			return ms, nil
		}
		// A box: its size, with these 8 bytes, its kind, and a longer size for 1.
		var b [16]byte
		if end-at < 8 {
			return 0, nil
		}
		if _, err := r.ReadAt(b[:min(16, end-at)], at); err != nil {
			return 0, mp4Error(err)
		}
		head, n := int64(8), uint64(binary.BigEndian.Uint32(b[:]))
		switch n {
		case 0: // to the end
			n = uint64(end - at)
		case 1:
			head, n = 16, binary.BigEndian.Uint64(b[8:])
		}
		if n < uint64(head) || n > uint64(end-at) {
			return 0, nil
		}
		switch kind := string(b[4:8]); {
		case kind == "moov" && !inMoov:
			at, end, inMoov = at+head, at+int64(n), true
			continue
		case kind == "mvhd" && inMoov:
			if ms, err = mp4Header(r, at+head, at+int64(n)); err != nil {
				return 0, mp4Error(err)
			}
		case kind == "mvex" && inMoov: // fragments follow
			return 0, nil
		}
		at += int64(n)
	}
	return 0, nil
}

// mp4Error is err, or nil for a file that is shorter than it was.
func mp4Error(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// mp4Header is the length in the mvhd whose content is from at to end, or 0. It
// has a version, flags, two times, the units a second and the length in them.
func mp4Header(r io.ReaderAt, at, end int64) (int64, error) {
	var b [32]byte
	if _, err := r.ReadAt(b[:min(32, end-at)], at); err != nil {
		return 0, err
	}
	need, unit, long := int64(20), uint64(binary.BigEndian.Uint32(b[12:])), uint64(binary.BigEndian.Uint32(b[16:]))
	if b[0] == 1 {
		need, unit, long = 32, uint64(binary.BigEndian.Uint32(b[20:])), binary.BigEndian.Uint64(b[24:])
	}
	if end-at < need || b[0] > 1 || b[0] == 0 && long == math.MaxUint32 || unit == 0 || long/unit > 1e6 { // not known, or over 11 days
		return 0, nil
	}
	return int64(long * 1000 / unit), nil
}
