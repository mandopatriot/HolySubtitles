package media

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An audio description marked only by its flag is not taken for the film's
// dialogue, and a track for the hard of hearing is dialogue. The files are a
// muxer's own, so the flags are the ones it writes: track 1 is the film's,
// track 2 has FlagVisualImpaired (and is the smallest), track 3
// FlagHearingImpaired. docs/DEVELOPMENT.md says how they are made.
func TestAudioDescriptionFlag(t *testing.T) {
	files, _ := filepath.Glob("testdata/flags-*.mkv")
	if len(files) == 0 {
		t.Fatal("no testdata/flags-*.mkv")
	}
	for _, p := range files {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		m, err := OpenMKV(f, fi.Size())
		if err != nil || len(m.Tracks) != 3 {
			t.Fatalf("%s: %v", p, err)
		}
		for i, tr := range m.Tracks {
			if tr.Described != (i == 1) || tr.Commentary || tr.Dialogue() == tr.Described {
				t.Errorf("%s, track %d: described %t, commentary %t, dialogue %t", p, i+1, tr.Described, tr.Commentary, tr.Dialogue())
			}
		}
		pick := func(what string, tracks []Track, want ...uint64) {
			c, err := PickAudio(tracks, "en")
			for _, n := range want {
				if err == nil && c.Track.Number == n {
					return
				}
			}
			if len(want) > 0 || !errors.Is(err, ErrNoTrack) {
				t.Errorf("%s, %s: picked %d (%v), want one of %v", p, what, c.Track.Number, err, want)
			}
		}
		untagged := m.Tracks[0]
		untagged.Language = "und"
		pick("all three", m.Tracks, 1, 3)
		pick("only the one for the hard of hearing", m.Tracks[2:], 3)
		pick("only the audio description", m.Tracks[1:2])
		pick("the audio description and an untagged track", []Track{untagged, m.Tracks[1]}, 1)
	}
}
