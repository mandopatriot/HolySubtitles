package plugin

import (
	"errors"
	"strings"
	"testing"

	"whisper-subtitles/internal/media"
)

// A window back without word timings, as a server answers after a crash, is
// lost when most have them: the others still fix what only words can, and a
// check that needs it is tried again. A server that gives none, or none as
// often as not, is timed by phrases, and never asked again for it.
func TestCheckWindowsWithoutWords(t *testing.T) {
	cues := film(5, filmMs)
	st := media.WindowStarts(filmMs)
	for _, c := range []struct {
		name    string
		without []int
		want    error // nil: fixed
		why     string
	}{
		{"none", nil, nil, ""},
		{"one", []int{5}, nil, ""},
		{"the last: nobody heard the end", []int{11}, errCutOff, "came back without word timings"},
		{"five in a row", []int{3, 4, 5, 6, 7}, errCutOff, "5 of 12 windows were lost"},
		{"half", []int{0, 2, 4, 6, 8, 10}, errRule, "with phrase timings"},
		{"all", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, errRule, "with phrase timings"},
	} {
		av := newFakeAV(cues, 1, -700)
		for _, i := range c.without {
			av.heard[st[i]] = noWords(av.heard[st[i]])
		}
		r := newRig(t, av, cues)
		err := r.run()
		if c.want == nil {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			} else if f := r.syncBody(t); abs64(f.OffsetMS+700) > 40 {
				t.Errorf("%s: sent %s", c.name, f)
			}
			continue
		}
		if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", c.name, err)
		}
		r.noSync(t)
	}
}
