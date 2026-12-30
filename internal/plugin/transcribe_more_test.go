package plugin

import (
	"fmt"
	"math"
	"testing"

	"whisper-subtitles/internal/media"
)

// Whisper can have a piece's last line run on past the sound, which ends where
// the video is damaged. The lines right after the damage are no echo of it.
func TestMakeLineRunsOnOverDamage(t *testing.T) {
	const dur = 600_000
	r := newMakeRig(t, dur)
	r.av.broken = [][2]int64{{75_000, 77_000}}
	r.av.edit = func(n int, tr *Transcript) {
		tr.Words = false
		for i := range tr.Segments {
			tr.Segments[i].Words = nil
		}
		if n == 1 {
			tr.Segments[len(tr.Segments)-1].End = 89.98
			tr.Segments = append(tr.Segments, Segment{Start: 76, End: 89, Text: " Made up."})
		}
	}
	b, err := r.run()
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]bool{}
	for _, c := range parseSRTBack(t, b) {
		said[c.Text] = true
		if c.StartMs < 75_000 && c.EndMs > 75_500 {
			t.Errorf("%q stands over the damage, to %d", c.Text, c.EndMs)
		}
		if c.Text == "Made up." {
			t.Errorf("a line from after the sound is written at %d", c.StartMs)
		}
	}
	for i := int64(0); i*speechEvery+speechLen <= dur; i++ {
		at := i * speechEvery
		if text := fmt.Sprintf("Line %d is said here.", i); !said[text] && (at >= 77_000 || at+speechLen <= 75_000) {
			t.Errorf("%q, said at %d, is gone", text, at)
		}
	}
}

// The sound has a hole over the cut, so the next piece's starts after it and
// has nothing from before. A line in it is no echo of the last one before the
// hole, though Whisper had that one run on and both say the same.
func TestLineSaidAgainAfterHole(t *testing.T) {
	prev := []tSeg{{StartMs: 73_500, EndMs: 91_500, Text: "Close the door now."}}
	left := []tSeg{{StartMs: 91_000, EndMs: 92_300, Text: "Close the door now."}}
	tr := Transcript{Language: "en", Probability: 1, Duration: 100, Segments: []Segment{
		{Start: 0, End: 1.3, Text: " Close the door now."}, {Start: 5, End: 6, Text: " Now."}}}
	win := media.Window{BaseMs: 91_000, EndMs: 191_000, Blocks: 10}
	ch := ownChunk(tr, win, 90_000, 180_000, 600_000, prev, left, nil)
	if len(ch.Segs) != 2 || ch.Segs[0].Text != "Close the door now." || ch.Segs[0].StartMs != 91_000 {
		t.Errorf("%+v", ch.Segs)
	}
}

// What is left of a segment after a cut can be one short word, moved past the
// segment's end with its server's word timing. It is still written.
func TestLoneWordAtCutStays(t *testing.T) {
	s := tSeg{StartMs: 88_000, EndMs: 90_500, Text: "I told him no.", Words: []tWord{
		{88_000, 88_300, " I"}, {88_300, 88_700, " told"}, {88_700, 89_000, " him"}, {90_550, 90_670, " no."}}}
	if rest := s.from(s.Words, 3); rest.Text != "no." || rest.StartMs != 90_550 || rest.EndMs < 90_670 {
		t.Errorf("%+v", rest)
	}
}

// Kept pieces say how the server that heard them timed its words, which is no
// guide to another server's answers.
func TestMakeResumedOnAnotherServer(t *testing.T) {
	for _, next := range []string{"http://one:9000", "http://two:9000"} {
		r := newMakeRig(t, 400_000)
		r.m.server = "http://one:9000"
		aligned := true
		r.av.edit = func(n int, tr *Transcript) {
			for i := range tr.Segments {
				for j := range tr.Segments[i].Words {
					w := &tr.Segments[i].Words[j]
					w.Start, w.End = math.Round(w.Start*50)/50, math.Round(w.End*50)/50
					if aligned { // off the 20 ms grid
						w.Start, w.End = w.Start+0.007, w.End+0.007
					}
				}
			}
		}
		r.av.onCall = func(n int) error {
			if n == 3 {
				return fmt.Errorf("%w: cut off for the test", errASRLost)
			}
			return nil
		}
		if _, err := r.run(); err == nil {
			t.Fatal("want the make cut off at chunk 3")
		}
		id, want := madeID(r.req.FileID, r.req.Key), alignLeadSec
		if next != r.m.server {
			want = wordLeadSec
		}
		got := 0.0
		r.m.server, aligned = next, false
		r.av.onCall = func(n int) error {
			if n == 5 { // after chunk 3's answer, which the make then keeps
				ch, _ := r.m.cache.chunk(id, 2)
				got = ch.Lead
			}
			return nil
		}
		if _, err := r.run(); err != nil {
			t.Fatal(err)
		}
		if !near(got, want) {
			t.Errorf("resumed on %s: words moved %+.2f s, want %+.2f", next, got, want)
		}
	}
}
