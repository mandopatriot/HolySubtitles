package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"strings"
	"syscall"
	"testing"
)

// box is an MP4 box; long gives it the 64-bit size.
func box(long bool, kind string, in ...string) string {
	s := strings.Join(in, "")
	if long {
		return "\x00\x00\x00\x01" + kind + string(binary.BigEndian.AppendUint64(nil, uint64(len(s)+16))) + s
	}
	return string(binary.BigEndian.AppendUint32(nil, uint32(len(s)+8))) + kind + s
}

// mvhd is the film header: unit parts a second, and long of them.
func mvhd(version byte, unit uint32, long uint64) string {
	b := []byte{version, 0, 0, 0}
	if version == 1 {
		b = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint32(append(b, make([]byte, 16)...), unit), long)
	} else {
		b = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(append(b, make([]byte, 8)...), unit), uint32(long))
	}
	return box(false, "mvhd", string(b), strings.Repeat("\x00", 80))
}

type failsAt struct {
	*bytes.Reader
	at int64
}

func (f failsAt) ReadAt(b []byte, at int64) (int, error) {
	if at >= f.at {
		return 0, &fs.PathError{Op: "read", Path: "a.mp4", Err: syscall.EIO}
	}
	return f.Reader.ReadAt(b, at)
}

func TestMP4Length(t *testing.T) {
	const min90 = 5_400_000
	head, trak, data := box(false, "ftyp", "isom\x00\x00\x02\x00"), box(false, "trak", strings.Repeat("x", 500)), box(false, "mdat", strings.Repeat("\x00", 4000))
	film := mvhd(0, 600, min90*600/1000)
	last := head + data + box(false, "moov", film, trak)
	for name, x := range map[string]struct {
		file string
		want int64
	}{
		"moov first":              {head + box(false, "moov", film, trak) + data, min90},
		"moov last":               {last, min90},
		"after a 64-bit mdat":     {head + box(true, "mdat", strings.Repeat("\x00", 4000)) + box(true, "moov", trak, film), min90},
		"version 1":               {head + box(false, "moov", mvhd(1, 90_000, min90*90)), min90},
		"version 1, over 32 bits": {box(false, "moov", mvhd(1, math.MaxUint32, 5400*math.MaxUint32)), min90},
		"moov to the end":         {head + "\x00\x00\x00\x00moov" + film + trak, min90},
		"parts of a ms":           {box(false, "moov", mvhd(0, 24_000, 1001)), 41},

		"empty":                   {"", 0},
		"not an MP4":              {strings.Repeat("no video", 100), 0},
		"no moov":                 {head + data, 0},
		"an mvhd outside a moov":  {head + film, 0},
		"mdat to the end":         {head + "\x00\x00\x00\x00mdat" + box(false, "moov", film), 0},
		"cut off in the moov":     {last[:len(last)-1], 0},
		"cut off before the moov": {last[:3000], 0},
		"cut off in a box's head": {(head + data)[:len(head)+5], 0},
		"no units":                {box(false, "moov", mvhd(0, 0, 100)), 0},
		"no length":               {box(false, "moov", mvhd(0, 600, 0)), 0},
		"length not known":        {box(false, "moov", mvhd(0, 1000, math.MaxUint32)), 0},
		"length not known, 64":    {box(false, "moov", mvhd(1, 1000, math.MaxUint64)), 0},
		"a hundred years":         {box(false, "moov", mvhd(1, 1, 3_000_000_000)), 0},
		"another version":         {box(false, "moov", mvhd(2, 600, 600)), 0},
		"a short mvhd":            {box(false, "moov", box(false, "mvhd", mvhd(0, 600, 600)[8:27])), 0},
		"a short mvhd, version 1": {box(false, "moov", box(false, "mvhd", mvhd(1, 600, 600)[8:39])), 0},
		"in fragments":            {head + box(false, "moov", film, trak, box(false, "mvex", "x")) + data, 0},
		"a box of size 4":         {head + "\x00\x00\x00\x04free" + last, 0},
		"a 64-bit size of 8":      {head + "\x00\x00\x00\x01free" + "\x00\x00\x00\x00\x00\x00\x00\x08" + last, 0},
		"a size past any file":    {"\x00\x00\x00\x01free" + strings.Repeat("\xff", 8) + last, 0},
		"a size past the moov":    {box(false, "moov", film, "\x00\x00\xff\xfftrak") + data, 0},
		"boxes without end":       {strings.Repeat("\x00\x00\x00\x08free", mp4Boxes) + last, 0},
	} {
		if ms, err := MP4Length(strings.NewReader(x.file), int64(len(x.file))); ms != x.want || err != nil {
			t.Errorf("%s: %d ms, %v, want %d", name, ms, err, x.want)
		}
	}
	// A file that got shorter since its size was read, at any place, and one on
	// a disk that fails there.
	for at := range len(last) {
		if ms, err := MP4Length(strings.NewReader(last[:at]), int64(len(last))); err != nil || ms != 0 && ms != min90 {
			t.Fatalf("%d bytes left: %d ms, %v", at, ms, err)
		}
		ms, err := MP4Length(failsAt{bytes.NewReader([]byte(last)), int64(at)}, int64(len(last)))
		var pe *fs.PathError
		if err != nil && (ms != 0 || !errors.As(err, &pe)) || err == nil && ms != min90 || at == 0 && err == nil {
			t.Fatalf("the disk fails at %d: %d ms, %v", at, ms, err)
		}
	}
}
