package plugin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"whisper-subtitles/internal/media"
)

// otherVocab is text in another language, for subtitles that don't match
// the speech.
var otherVocab = strings.Fields(`casa perro gato ventana ciudad camino tiempo mujer hombre noche dia agua fuego tierra cielo libro mesa silla puerta calle mercado escuela hermano hermana madre padre amigo trabajo dinero viaje playa montana bosque rio lluvia viento sol luna estrella cancion baile fiesta comida cena desayuno manana tarde`)

func withTextOf(cues, donor []Cue) []Cue {
	out := make([]Cue, len(cues))
	for i, c := range cues {
		out[i] = Cue{StartMs: c.StartMs, EndMs: c.EndMs, Text: donor[(i+len(donor)/3)%len(donor)].Text}
	}
	return out
}

func otherLanguage(cues []Cue) []Cue {
	r := lcg(99)
	out := make([]Cue, len(cues))
	for i, c := range cues {
		n := len(strings.Fields(c.Text))
		var w []string
		for range n {
			w = append(w, otherVocab[r.next()%uint64(len(otherVocab))])
		}
		out[i] = Cue{StartMs: c.StartMs, EndMs: c.EndMs, Text: strings.Join(w, " ")}
	}
	return out
}

func keepOneIn(cues []Cue, n int) []Cue {
	var out []Cue
	for i, c := range cues {
		if i%n == 0 {
			out = append(out, c)
		}
	}
	return out
}

func endingAt(cues []Cue, ms int64) []Cue {
	var out []Cue
	for _, c := range cues {
		if c.StartMs < ms {
			out = append(out, c)
		}
	}
	return out
}

func moved(cues []Cue, f func(i int, ms int64) int64) []Cue {
	out := make([]Cue, len(cues))
	for i, c := range cues {
		s := max(0, f(i, c.StartMs))
		out[i] = Cue{StartMs: s, EndMs: s + c.EndMs - c.StartMs, Text: c.Text}
	}
	return out
}

// TestIntegrityVariants is the offline evaluation's variants on synthetic
// films, with word and with phrase timings: subtitles that only need a
// sync are never flagged, and broken ones are, each for its own reason.
func TestIntegrityVariants(t *testing.T) {
	ntsc := 24000.0 / 1001
	for _, words := range []bool{true, false} {
		for _, seed := range []uint64{3, 17, 41} {
			cues := film(seed, filmMs)
			wins := hearAs(cues, filmMs, 1, 0, "en", seed, words)
			cases := []struct {
				name string
				sub  []Cue
				want []string // flags; nil for none
			}{
				{"as is", cues, nil},
				{"2.5 s late", moved(cues, func(_ int, ms int64) int64 { return ms + 2500 }), nil},
				{"1.2 s early", moved(cues, func(_ int, ms int64) int64 { return ms - 1200 }), nil},
				// Far off: synced within HolyArrs's 10 minute limit, or
				// refused over it but still agreed on, so read shifted.
				{"6:40 late", moved(cues, func(_ int, ms int64) int64 { return ms + 400_000 }), nil},
				{"11 minutes late", moved(cues, func(_ int, ms int64) int64 { return ms + 660_000 }), nil},
				{"made for 25 fps", moved(cues, func(_ int, ms int64) int64 { return int64(math.Round(float64(ms) * ntsc / 25)) }), nil},
				{"two breaks", moved(cues, func(i int, ms int64) int64 {
					switch {
					case i < len(cues)*2/5:
						return ms - 1000
					case i < len(cues)*3/4:
						return ms + 3500
					}
					return ms + 1500
				}), nil},
				{"one line in 3", keepOneIn(cues, 3), nil},
				{"ends at half way", endingAt(cues, filmMs/2), []string{integEndsEarly}},
				{"ends at 70%", endingAt(cues, filmMs*7/10), []string{integEndsEarly}},
				{"one line in 25", keepOneIn(cues, 25), []string{integSparseTxt}},
				{"another film's text", withTextOf(cues, filmText(seed+100)), []string{integNoMatch}},
				{"another language's text", otherLanguage(cues), []string{integNoMatch}},
			}
			for _, c := range cases {
				ig := checkIntegrity(c.sub, "en", wins)
				if !ig.Judged {
					t.Errorf("words %v, film %d, %s: not judged (%d speech windows)", words, seed, c.name, ig.Speech)
					continue
				}
				if strings.Join(ig.Flags, ",") != strings.Join(c.want, ",") {
					t.Errorf("words %v, film %d, %s: flags %q, want %q (%+v)", words, seed, c.name, ig.Flags, c.want, ig)
				}
			}
		}
	}
}

func filmText(seed uint64) []Cue { return film(seed, filmMs) }

// Fewer than 4 windows with speech: too little to judge, so no flag even
// for a subtitle that holds almost nothing.
func TestIntegrityTooLittleSpeech(t *testing.T) {
	cues := film(5, filmMs)
	wins := hearWords(cues, filmMs, 1, 0, "en", 5)
	for i := range wins {
		if i >= 3 {
			wins[i].Tr.Segments = []Segment{{Start: 1, End: 2, Text: "music"}}
		}
	}
	ig := checkIntegrity(keepOneIn(cues, 25), "en", wins)
	if ig.Judged || len(ig.Flags) > 0 || ig.Speech != 3 {
		t.Errorf("got %+v, want not judged with 3 speech windows", ig)
	}
	// Windows in another language, or failed, don't count either.
	wins = hearWords(cues, filmMs, 1, 0, "en", 5)
	for i := range wins {
		switch i % 4 {
		case 0:
			wins[i].Tr.Language = "fr"
		case 1, 2:
			wins[i].Err = errors.New("lost")
		}
	}
	if ig := checkIntegrity(keepOneIn(cues, 25), "en", wins); ig.Judged {
		t.Errorf("judged on %d speech windows: %+v", ig.Speech, ig)
	}
}

func TestIntegrityReason(t *testing.T) {
	ig := integrity{Judged: true, Flags: []string{integEndsEarly, integSparseTxt, integNoMatch}, Speech: 11, Uncovered: 4, Tail: 4,
		Density: 0.04, Match: 0.01, LastLineMs: 3_030_500}
	got := ig.String()
	for _, want := range []string{"doesn't fit the speech: ", "it ends early: no lines after 00:50:30,500, and 4 of the 11 windows with speech were heard after that",
		"it is too sparse: its lines hold 4% as many words as were heard in 11 windows with speech",
		"it doesn't match the speech: 1% of the segments heard in 7 windows match one of its lines (wrong language, film or episode)"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

// misfitRig is a check of a subtitle cut at half way against the whole
// film's speech.
func misfitRig(t *testing.T, sub func([]Cue) []Cue) *checkRig {
	t.Helper()
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), sub(cues))
	r.c.Fetched = true
	return r
}

func halfway(c []Cue) []Cue { return endingAt(c, filmMs/2) }

func (r *checkRig) turnDowns() []string {
	r.ft.mu.Lock()
	defer r.ft.mu.Unlock()
	return append([]string(nil), r.ft.turnDowns...)
}

func TestCheckMisfitReported(t *testing.T) {
	r := misfitRig(t, halfway)
	out := &syncOutcome{}
	err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "doesn't fit the speech: it ends early") {
		t.Fatalf("got %v", err)
	}
	if len(r.ft.syncs) != 0 || len(r.turnDowns()) != 0 {
		t.Errorf("synced %v, turned down %v: turn_down_misfits is off", r.ft.syncs, r.turnDowns())
	}
	if !out.Misfit || out.TurnedDown || out.WouldTurnDown {
		t.Errorf("outcome %+v", out)
	}
	// The 12 windows, and two of them again without a language (fits):
	// nothing more was asked for it.
	if r.av.calls != 14 {
		t.Errorf("%d uploads, want 14", r.av.calls)
	}
	if e := syncEntryFor(r.c, out, err, timeZero); e.Outcome != "doesn't fit" || !strings.HasPrefix(e.Note, "doesn't fit the speech: ") {
		t.Errorf("status entry %+v", e)
	}
	r.noWindowFiles(t)
}

func TestCheckMisfitTurnedDown(t *testing.T) {
	r := misfitRig(t, halfway)
	r.k.turnDown = true
	out := &syncOutcome{}
	err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
	if !errors.Is(err, errRule) || !strings.HasSuffix(err.Error(), "; turned down, so HolyArrs looks for another") {
		t.Fatalf("got %v", err)
	}
	td := r.turnDowns()
	if len(td) != 1 || len(r.ft.syncs) != 0 {
		t.Fatalf("turned down %v, synced %v", td, r.ft.syncs)
	}
	var body struct {
		Reason string `json:"reason"`
	}
	dec := json.NewDecoder(strings.NewReader(td[0]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || !strings.HasPrefix(body.Reason, "HolySubtitles: doesn't fit the speech: it ends early") {
		t.Errorf("body %s (%v)", td[0], err)
	}
	if !out.TurnedDown {
		t.Errorf("outcome %+v", out)
	}
	if e := syncEntryFor(r.c, out, err, timeZero); e.Outcome != "turned down" {
		t.Errorf("status entry %+v", e)
	}
}

// A stop or the time limit during a turn-down doesn't lose what HolyArrs did:
// it is on the status page and in the report as turned down.
func TestTurnedDownWhileStopping(t *testing.T) {
	for _, over := range []error{context.Canceled, context.DeadlineExceeded} {
		r := misfitRig(t, halfway)
		r.ft.row = siteRow()
		set := readySettings()
		set.TurnDown = true
		a, err := newApp(t.TempDir(), set, r.k.ha, []Folder{{"movies", filepath.Dir(filepath.Dir(r.loc.Video))}}, r.log)
		if err != nil {
			t.Fatal(err)
		}
		a.checker.asr, a.checker.open = r.av, r.k.open
		ctx, stop := withJobClock(context.Background(), time.Hour)
		defer stop()
		r.ft.turningDown = func() { ctx.(*jobClock).end(over); time.Sleep(100 * time.Millisecond) }
		retry := a.runJob(ctx, Job{EventID: 1, TitleID: 7, Kind: "movie", FileID: 70, Path: r.c.SubRel})
		rep, _ := a.reports.get(700)
		if s, _ := a.status.recent(); len(r.turnDowns()) != 1 || len(retry) != 0 || len(s) != 1 || s[0].Outcome != "turned down" || rep == nil || rep.Outcome != "turned down" {
			t.Errorf("%v: turned down %d times, tried again %v, status %+v, report %+v", over, len(r.turnDowns()), retry, s, rep)
		}
	}
}

// sharedFile is a second video of title 7 with row's file beside it too.
func sharedFile(row SubRow) FileView {
	row.ID, row.FileID, row.Origin, row.SiteKey = 711, 71, "found", nil
	return FileView{FileID: 71, RelativePath: "Film/Film.mp4", Subtitles: []SubRow{row}}
}

type longVideo struct {
	video
	ms int64
}

func (v longVideo) Duration() int64 { return v.ms }

// sharedRig is a film whose subtitle Film.mp4 has too, which is longer by ms.
// With err that one is Film.webm, and opening it ends so.
func sharedRig(t *testing.T, ms int64, err error) *checkRig {
	cues := film(21, filmMs)
	return shareSub(t, newRig(t, newFakeAV(cues, 1, 2500), cues), ms, err)
}

// shareSub is r, of a film as long as filmMs, with that second video.
func shareSub(t *testing.T, r *checkRig, ms int64, err error) *checkRig {
	lib := filepath.Dir(filepath.Dir(r.loc.Video))
	apart := t.TempDir()
	touch(t, filepath.Join(apart, "Another/Another.mkv")) // an empty folder counts as away
	r.k.folders, r.ft.extra = []Folder{{"other", apart}, {"movies", lib}}, []FileView{sharedFile(r.ft.row)}
	if err != nil {
		r.ft.extra[0].RelativePath = "Film/Film.webm"
	}
	// An mvhd of 1000 units a second in a moov, all an MP4 is read for.
	b := binary.BigEndian.AppendUint32(append([]byte("\x00\x00\x00\x24moov\x00\x00\x00\x1cmvhd"), make([]byte, 12)...), 1000)
	overwrite(t, filepath.Join(lib, r.ft.extra[0].RelativePath), string(binary.BigEndian.AppendUint32(b, uint32(filmMs+ms))))
	r.k.open = func(p string) (video, io.Closer, error) {
		if filepath.Base(p) != "Film.mkv" {
			return longVideo{r.av, filmMs + ms}, io.NopCloser(nil), err
		}
		return r.av, io.NopCloser(nil), nil
	}
	return r
}

var errTestDisk = &fs.PathError{Op: "read", Path: "Film.webm", Err: syscall.EIO}

func TestOtherCut(t *testing.T) {
	const unknown = "Film.mp4 has the same subtitle file, and whether both videos are as long can't be told"
	for _, c := range []struct {
		name string
		ms   int64
		err  error
		set  func(r *checkRig)
		want string
	}{
		{"as long", 0, nil, nil, ""},
		{"a second longer", 1000, nil, nil, ""},
		{"a second shorter", -1000, nil, nil, ""},
		{"a bit more than a second longer", 1001, nil, nil, "Film.mp4 has the same subtitle file and is 1:40:01 long, this video 1:40:00"},
		{"three minutes shorter", -180_000, nil, nil, "Film.mp4 has the same subtitle file and is 1:37:00 long, this video 1:40:00"},
		{"its length isn't in it", -filmMs, nil, nil, unknown},
		{"this one's length isn't in it", 0, nil, func(r *checkRig) { r.av.dur = 0 }, unknown},
		{"one the plugin can't read", 0, fmt.Errorf("%w: can't read it", errRule), nil, strings.ReplaceAll(unknown, "mp4", "webm")},
		{"its file is gone", 0, nil, func(r *checkRig) { os.Remove(strings.TrimSuffix(r.loc.Video, "mkv") + "mp4") }, unknown},
		{"the folder isn't known", 0, nil, func(r *checkRig) { r.k.folders = r.k.folders[:1] }, unknown},
		{"the second other one", 0, nil, func(r *checkRig) {
			r.ft.extra = append(r.ft.extra, FileView{FileID: 72, RelativePath: "Film/Film.avi"})
		}, strings.ReplaceAll(unknown, "mp4", "avi")},
	} {
		r := sharedRig(t, c.ms, c.err)
		if c.set != nil {
			c.set(r)
		}
		if got, err := r.k.otherCut(r.loc, r.ft.extra); got != c.want || err != nil {
			t.Errorf("%s: %q, %v, want %q", c.name, got, err, c.want)
		}
	}
	for name, set := range map[string]func(r *checkRig){
		"the disk fails":              func(*checkRig) {},
		"this one's folder went away": func(r *checkRig) { r.k.folders[1].Path = filepath.Join(t.TempDir(), "gone") },
		"this video is gone": func(r *checkRig) {
			r.k.open = func(p string) (video, io.Closer, error) { _, err := os.Open(p + "x"); return nil, nil, err }
		},
	} {
		r := sharedRig(t, 0, errTestDisk)
		set(r)
		if got, err := r.k.otherCut(r.loc, r.ft.extra); got != "" || !stoppedByLimit(context.Background(), err) {
			t.Errorf("%s: %q, %v, want another try", name, got, err)
		}
	}
}

// An MP4 is known by its name, in small or capital letters.
func TestVideoLength(t *testing.T) {
	r := sharedRig(t, 0, nil)
	b := readFile(t, filepath.Join(r.k.folders[1].Path, "Film/Film.mp4"))
	r.k.open = openVideo
	for name, want := range map[string]int64{"a.mp4": filmMs, "a.MP4": filmMs, "a.m4v": filmMs, "a.M4V": filmMs, "a.avi": 0, "a.mkv": 0} {
		p := filepath.Join(t.TempDir(), name)
		overwrite(t, p, b)
		if ms, err := r.k.length(p); ms != want || (err == nil) != (want > 0) {
			t.Errorf("%s: %d ms, %v, want %d", name, ms, err, want)
		}
	}
	if _, err := r.k.length(filepath.Join(t.TempDir(), "a.mp4")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an MP4 that is gone: %v", err)
	}
}

// Reading the lengths can take seconds: a subtitle that changed meanwhile isn't
// synced by what was heard before.
func TestCheckSharedFileChangedMeanwhile(t *testing.T) {
	r := sharedRig(t, 0, nil)
	open, opened := r.k.open, 0
	r.k.open = func(p string) (video, io.Closer, error) {
		if opened++; opened == 2 { // the first is the check's own
			writeSRT(t, r.loc.Sub, film(4, filmMs))
		}
		return open(p)
	}
	err := r.run()
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "the file changed since it was read") || opened != 2 {
		t.Errorf("%v, opened %d times", err, opened)
	}
	r.noSync(t)
}

// The app's own checker knows the folders, and so finds the other video.
func TestAppSyncsSharedFile(t *testing.T) {
	for ms, synced := range map[int64]int{0: 1, 180_000: 0} {
		r := sharedRig(t, ms, nil)
		a, err := newApp(t.TempDir(), readySettings(), r.k.ha, r.k.folders, r.log)
		if err != nil {
			t.Fatal(err)
		}
		a.checker.asr, a.checker.open = r.av, r.k.open
		a.runJob(context.Background(), Job{EventID: 1, TitleID: 7, Kind: "movie", FileID: 70, Path: r.c.SubRel})
		if len(r.ft.syncs) != synced || strings.Contains(r.log.String(), "can't be told") {
			t.Errorf("%d ms longer: synced %v, log:\n%s", ms, r.ft.syncs, r.log)
		}
	}
}

func overwrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A sync changes the file for each video that has it, so it's only made when
// all of them are as long, as two copies of one cut are.
func TestCheckSharedFile(t *testing.T) {
	for _, c := range []struct {
		name string
		ms   int64
		err  error
		set  func(r *checkRig)
		want string // "synced", "would sync", "left alone" or "failed"
	}{
		{"as long", 0, nil, nil, "synced"},
		{"longer", 180_000, nil, nil, "left alone"},
		{"longer, check only", 180_000, nil, func(r *checkRig) { r.k.checkOnly = true }, "left alone"},
		{"the disk fails", 0, errTestDisk, nil, "failed"},
	} {
		r := sharedRig(t, c.ms, c.err)
		if c.set != nil {
			c.set(r)
		}
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		e := syncEntryFor(r.c, out, err, time.Now())
		if e.Outcome != c.want || (len(r.ft.syncs) == 1) != (c.want == "synced") {
			t.Errorf("%s: %s (%s), synced %v, want %s", c.name, e.Outcome, e.Note, r.ft.syncs, c.want)
		}
		if c.want != "left alone" {
			continue
		}
		// The page shows a note up to its semicolon. The report has the fix as
		// one held back, and measures the file as it still is.
		if note, _, _ := strings.Cut(e.Note, ";"); note != "only reported, as Film.mp4 has the same subtitle file and is 1:43:00 long, this video 1:40:00" {
			t.Errorf("%s: %q", c.name, note)
		}
		rep := out.Report
		if rep == nil || rep.Fix != nil || rep.Unsent == nil || rep.Unsent.Why != unsentShared || abs64(rep.Unsent.Ms-2500) > 30 {
			t.Fatalf("%s: report %+v", c.name, rep)
		}
		if s := scoreSync(rep); s.Score >= refreshBelow || rep.LinesIn1000 > 0 {
			t.Errorf("%s: 2.5 s off and left so, it scores %d, with %d lines within a second", c.name, s.Score, rep.LinesIn1000)
		}
	}
	// With a break and at an odd speed the report says what was held back too:
	// of several parts the furthest shift.
	cues := film(47, filmMs)
	for name, c := range map[string]struct {
		rig  *checkRig
		want unsentFix
	}{
		"a break": {breakRig(t, cues, func(ms int64) (float64, bool) {
			if ms < cues[700].StartMs {
				return float64(ms) + 2000, true
			}
			return float64(ms) + 6500, true
		}, true, 47), unsentFix{Why: unsentShared, Ms: 6500, Parts: true}},
		"an odd speed": {speedRig(t, 1.096, func(int) bool { return false }), unsentFix{Why: unsentShared, Speed: true}},
	} {
		r := shareSub(t, c.rig, 180_000, nil)
		out := &syncOutcome{}
		err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
		if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "only reported, as") || len(r.ft.syncs) != 0 || out.Report == nil {
			t.Fatalf("%s: %v, synced %v", name, err, r.ft.syncs)
		}
		got := out.Report.Unsent
		if got == nil || out.Report.Fix != nil || got.Why != c.want.Why || got.Parts != c.want.Parts || got.Speed != c.want.Speed || c.want.Ms != 0 && abs64(got.Ms-c.want.Ms) > 30 {
			t.Errorf("%s: %+v, want %+v; fix %v", name, got, c.want, out.Report.Fix)
		}
	}
}

func TestCheckMisfitNotTurnedDown(t *testing.T) {
	share := func(r *checkRig) { r.ft.extra = []FileView{sharedFile(r.ft.row)} }
	cases := []struct {
		name string
		sub  func([]Cue) []Cue
		set  func(r *checkRig)
		want string
		out  string
	}{
		{"check only", halfway, func(r *checkRig) { r.k.checkOnly = true }, "(check only: would turn it down)", "would turn down"},
		{"chosen by a person", halfway, func(r *checkRig) { r.c.Fetched = false }, "(only reported: only a subtitle HolyArrs fetched from a site on its own, made by a person, is turned down)", "doesn't fit"},
		{"waited for room", halfway, func(r *checkRig) { r.c.Late = true }, "(only reported: this check had to wait for room in the queue)", "doesn't fit"},
		{"only too sparse", func(c []Cue) []Cue { return keepOneIn(c, 25) }, func(*checkRig) {}, "(only reported: a subtitle that is only too sparse is never turned down)", "doesn't fit"},
		{"shared with another video", halfway, share, "(only reported: another video has the same subtitle file, and it may fit that one)", "doesn't fit"},
		{"shared, check only", halfway, func(r *checkRig) { share(r); r.k.checkOnly = true }, "(only reported: another video has the same subtitle file, and it may fit that one)", "doesn't fit"},
		{"HolyArrs refuses", halfway, func(r *checkRig) { r.ft.turnDownErr = http.StatusBadRequest },
			"(turning it down failed: HolyArrs answered 400: only a subtitle HolyArrs fetched from a site can be turned down)", "doesn't fit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := misfitRig(t, c.sub)
			r.k.turnDown = true
			c.set(r)
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			if !errors.Is(err, errRule) || !strings.HasSuffix(err.Error(), c.want) {
				t.Fatalf("got %v, want it to end %q", err, c.want)
			}
			if len(r.turnDowns()) != 0 || len(r.ft.syncs) != 0 {
				t.Errorf("turned down %v, synced %v", r.turnDowns(), r.ft.syncs)
			}
			if e := syncEntryFor(r.c, out, err, timeZero); e.Outcome != c.out {
				t.Errorf("status entry %+v, want %q", e, c.out)
			}
		})
	}
}

// A subtitle changed while it was checked is neither turned down nor
// reported as a misfit of the new file.
func TestCheckMisfitChangedMeanwhile(t *testing.T) {
	r := misfitRig(t, halfway)
	r.k.turnDown = true
	r.av.onCall = func(n int) error {
		if n == 12 {
			writeSRT(t, r.loc.Sub, film(21, filmMs))
		}
		return nil
	}
	out := &syncOutcome{}
	err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "changed") || len(r.turnDowns()) != 0 {
		t.Fatalf("got %v, turned down %v", err, r.turnDowns())
	}
	if e := syncEntryFor(r.c, out, err, timeZero); e.Outcome != "left alone" {
		t.Errorf("status entry %+v, want left alone", e)
	}
}

// A forced subtitle holds only some lines on purpose: it is never checked
// for fit, and goes on to the sync.
func TestCheckForcedNotChecked(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), halfway(cues))
	r.c.Forced, r.c.Fetched, r.k.turnDown = true, true, true
	if err := r.run(); err != nil {
		t.Fatalf("forced subtitle: %v", err)
	}
	if len(r.turnDowns()) != 0 || len(r.ft.syncs) != 1 {
		t.Errorf("turned down %v, synced %v: want synced like any other", r.turnDowns(), r.ft.syncs)
	}
	// Not forced, the same subtitle ends early and is left alone.
	r = newRig(t, newFakeAV(cues, 1, 2500), halfway(cues))
	if err := r.run(); err == nil || !strings.Contains(err.Error(), "it ends early") || len(r.ft.syncs) != 0 {
		t.Errorf("not forced: %v, synced %v", err, r.ft.syncs)
	}
}

func TestCandidateForcedFetched(t *testing.T) {
	rel, key := "Film/Film.en.srt", "os:123"
	f := FileView{FileID: 70, RelativePath: "Film/Film.mkv"}
	for _, c := range []struct {
		row                     SubRow
		forced, fetchd, machine bool
	}{
		{SubRow{ID: 1, RelativePath: &rel, Origin: "fetched", SiteKey: &key}, false, true, false},
		{SubRow{ID: 2, RelativePath: &rel, Origin: "fetched", SiteKey: &key, Forced: true}, true, true, false},
		{SubRow{ID: 3, RelativePath: &rel, Origin: "by_hand", SiteKey: &key}, false, false, false},
		{SubRow{ID: 4, RelativePath: &rel, Origin: "fetched"}, false, false, false},
		{SubRow{ID: 5, RelativePath: &rel, Origin: "fetched", SiteKey: new(string)}, false, false, false},
		// HolyArrs's own translation: saved as fetched, by its translator.
		{SubRow{ID: 6, RelativePath: &rel, Origin: "fetched", SiteKey: &key, Made: ptr("translated")}, false, false, true},
		{SubRow{ID: 7, RelativePath: &rel, Origin: "fetched", SiteKey: &key, Made: ptr("translated_partial")}, false, false, true},
		{SubRow{ID: 8, RelativePath: &rel, Origin: "by_hand", SiteKey: &key, Made: ptr("machine")}, false, false, true},
	} {
		got := candidate(f, c.row)
		if got.Forced != c.forced || got.Fetched != c.fetchd || got.Machine != c.machine {
			t.Errorf("row %d: forced %v fetched %v machine %v, want %v %v %v", c.row.ID, got.Forced, got.Fetched, got.Machine, c.forced, c.fetchd, c.machine)
		}
	}
}

func TestSettingsTurnDown(t *testing.T) {
	for v, want := range map[string]bool{"": false, "false": false, "true": true, "TRUE": true} {
		s, warn := readSettings(func(k string) string {
			if k == "HOLYARRS_PLUGIN_SETTING_TURN_DOWN_MISFITS" {
				return v
			}
			return ""
		})
		if s.TurnDown != want || len(warn) != 0 {
			t.Errorf("%q: %v %v, want %v", v, s.TurnDown, warn, want)
		}
	}
}

// The reason is cut to what HolyArrs keeps, on a whole character.
func TestTurnDownReasonCut(t *testing.T) {
	ft := &fakeTitle{}
	ha := ft.server(t)
	long := strings.Repeat("é", 400) // 800 bytes
	if err := ha.TurnDown(context.Background(), 700, long); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(ft.turnDowns[0]), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Reason) != turnDownReasonMax || !utf8.ValidString(body.Reason) {
		t.Errorf("reason %d bytes, valid %v", len(body.Reason), utf8.ValidString(body.Reason))
	}
}

var timeZero = time.Unix(0, 0)

// A shift or frame rate fit refused for too few agreeing windows is not
// used to read the subtitle: fit fills them in anyway, and a wrong 25 to
// 23.976 fps change plus a 5 minute shift would move a film's last lines
// by 9 minutes, enough to read as ending early.
func TestFitReading(t *testing.T) {
	cases := []struct {
		name   string
		fit    FitResult
		at     int64 // where 100 min reads
		backed bool
	}{
		{"synced", FitResult{Sync: true, LangWindows: 12, OffsetMs: 2500}, 6_002_500, true},
		{"synced with a frame rate", FitResult{Sync: true, LangWindows: 12, FromFPS: 25, ToFPS: 23.976}, 6_256_256, true},
		{"already in sync", FitResult{LangWindows: 12, OffsetMs: 120}, 6_000_120, true},
		{"refused but agreed on", FitResult{LangWindows: 12, OffsetMs: 700_000}, 6_700_000, true},
		{"too few windows agree", FitResult{LangWindows: 12, TooFew: true, OffsetMs: -300_000, FromFPS: 23.976, ToFPS: 25}, 6_000_000, false},
		{"too few in the language", FitResult{LangWindows: 3, OffsetMs: -300_000}, 6_000_000, false},
	}
	for _, c := range cases {
		reads, backed := fitReading(c.fit)
		if got := reads[0](6_000_000); len(reads) != 1 || got != c.at || backed != c.backed {
			t.Errorf("%s: %d readings, reads 100 min as %d (backed %v), want %d (%v)", c.name, len(reads), got, backed, c.at, c.backed)
		}
	}
	// A fit with parts (another cut) reads with each part's shift, not
	// only the first part's.
	parts := FitResult{LangWindows: 12, OffsetMs: -540_000, Segments: []fitSegment{{OffsetMs: -540_000}, {OffsetMs: 1500}}}
	reads, backed := fitReading(parts)
	if len(reads) != 2 || !backed || reads[0](6_000_000) != 5_460_000 || reads[1](6_000_000) != 6_001_500 {
		t.Errorf("parts: %d readings, backed %v", len(reads), backed)
	}
}

// The whole-subtitle search through the token index finds what anchorsFor
// would with no search limit, window by window.
func TestIntegMatchesLikeAnchors(t *testing.T) {
	cues := film(13, filmMs)
	for _, words := range []bool{true, false} {
		wins := hearAs(cues, filmMs, 1, 0, "en", 13, words)
		counts := make([]bool, len(wins))
		for i := range counts {
			counts[i] = i%5 != 2
		}
		for _, sub := range [][]Cue{cues, keepOneIn(cues, 3), moved(cues, func(_ int, ms int64) int64 { return ms + 900_000 }),
			withTextOf(cues, film(14, filmMs)), append(append([]Cue(nil), cues...), cues[:200]...)} {
			want := make([]int, len(wins))
			for _, a := range anchorsWithin(candidates(sub), wins, counts, 1, false, 1e12) {
				want[a.window]++
			}
			if got := integMatches(sub, wins, counts); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("words %v, %d lines: %v, want %v", words, len(sub), got, want)
			}
		}
	}
}

// HolyArrs's own translations and sites' machine translations are worded
// unlike the speech: they are never reported as not matching it.
func TestCheckMachineMadeNotJudgedForMatch(t *testing.T) {
	cues := film(21, filmMs)
	r := newRig(t, newFakeAV(cues, 1, 2500), withTextOf(cues, film(22, filmMs)))
	r.c.Machine, r.k.turnDown = true, true
	err := r.run()
	if err != nil && strings.Contains(err.Error(), "doesn't fit") || len(r.turnDowns()) != 0 {
		t.Errorf("got %v, turned down %v", err, r.turnDowns())
	}
	// Ending early still counts.
	r = newRig(t, newFakeAV(cues, 1, 2500), halfway(cues))
	r.c.Machine = true
	if err := r.run(); err == nil || !strings.Contains(err.Error(), "it ends early") {
		t.Errorf("machine-made, cut at half way: %v", err)
	}
}

// Check only reports nothing of a subtitle that changed while it was heard.
func TestCheckMisfitCheckOnlyChangedMeanwhile(t *testing.T) {
	r := misfitRig(t, halfway)
	r.k.turnDown, r.k.checkOnly = true, true
	r.av.onCall = func(n int) error {
		if n == 12 {
			writeSRT(t, r.loc.Sub, film(21, filmMs))
		}
		return nil
	}
	out := &syncOutcome{}
	err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "changed") || out.Misfit || out.WouldTurnDown {
		t.Fatalf("got %v, outcome %+v", err, out)
	}
}

// Read as it is, because too few windows back the fit, a subtitle is not
// judged for ending early: here its raw times stop at half way, and only 3
// windows were heard clearly enough to match.
func TestIntegrityUnbackedNotEndsEarly(t *testing.T) {
	cues := film(9, filmMs)
	wins := hearWords(cues, filmMs, 1, 0, "en", 9)
	for i := 3; i < len(wins); i++ {
		segs := make([]Segment, len(wins[i].Tr.Segments))
		for j, s := range wins[i].Tr.Segments {
			s.Text, s.Words = otherLanguage([]Cue{{Text: s.Text}})[0].Text, nil
			segs[j] = s
		}
		wins[i].Tr.Segments = segs
	}
	sub := endingAt(cues, filmMs/2)
	if fit := fitSubtitle(sub, "en", wins); !fit.TooFew {
		t.Fatalf("fit %+v, want too few", fit)
	}
	ig := checkIntegrity(sub, "en", wins)
	if !ig.Judged || ig.Tail < integTailWindows || ig.has(integEndsEarly) {
		t.Errorf("got %+v: want %d+ windows after its last line, and no ends early", ig, integTailWindows)
	}
}

// The last window of an episode with eight minutes of credits hears a song.
// The one before it hears nobody, so the subtitle doesn't end early; where
// that one hears people talk, it does.
func TestSongInLongCredits(t *testing.T) {
	const length = 30 * 60_000
	cues, song := film(5, 22*60_000), film(77, length)
	for _, talk := range []bool{false, true} {
		f := &fakeAV{dur: length, tracks: []media.Track{engTrack()}}
		f.hearAt = func(start int64) Transcript {
			said := cues
			if start > 24*60_000 || talk && start > 22*60_000 {
				said = song
			}
			r := lcg(uint64(start))
			return hearWindow(said, start, asSaidAt, "en", &r, true).Tr
		}
		r := newRig(t, f, cues)
		r.k.turnDown, r.c.Fetched, r.ft.made = true, true, "en"
		err := r.run()
		if early := err != nil && strings.Contains(err.Error(), "it ends early"); early != talk || len(r.turnDowns()) > 0 != talk {
			t.Errorf("people talk after its end %t: %v, turned down %v", talk, err, r.turnDowns())
		}
	}
}

func asSaidAt(ms int64) (float64, bool) { return float64(ms), true }

// Five windows agree that the subtitle is in sync, so it is this video's,
// however few of the other lines are worded as they are said (a dub, or a
// free translation). "Already in sync" is not "no shift fits".
func TestCheckInSyncNotTurnedDownForWording(t *testing.T) {
	cues := film(21, filmMs)
	said := otherLanguage(cues)
	st := media.WindowStarts(filmMs)
	for _, w := range []int{0, 2, 4, 6, 8} {
		n := 0
		for i, c := range cues {
			if n < 4 && c.StartMs >= st[w]+10_000 && c.StartMs < st[w]+80_000 {
				said[i].Text = c.Text
				n++
			}
		}
	}
	wins := plainWindows(said, filmMs, asSaid)
	if r := fitSubtitle(cues, "en", wins); r.Sync || r.TooFew || !strings.Contains(r.Reason, "already in sync") {
		t.Fatalf("not the case this test is for: %s", r)
	}
	if ig := checkIntegrity(cues, "en", wins); ig.has(integNoMatch) {
		t.Errorf("heard in sync in 5 windows, and yet: %s", ig)
	}
	av := newFakeAV(cues, 1, 0)
	for _, w := range wins {
		av.heard[w.BaseMs] = w.Tr
	}
	r := newRig(t, av, cues)
	r.c.Fetched, r.k.turnDown = true, true
	err := r.run()
	if td := r.turnDowns(); len(td) > 0 {
		t.Errorf("a subtitle heard in sync was turned down: %v", err)
	}
}
