package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"whisper-subtitles/internal/media"
)

// A subtitle in a language the video has no audio in, such as an English one
// for a film in Japanese only: no words can be compared, but its lines are up
// while somebody speaks. So it is placed by the voice (voice.go), and that is
// all it is checked for: it is never turned down and gets no score.

// voiceTrack picks the track to hear for such a subtitle, and what to tell
// Whisper it speaks. none is why there was no track in its language. A title
// made in the subtitle's own language, with audio tagged only as others, may
// have a wrong tag, so Whisper is told nothing then and says what it hears.
func (k *checker) voiceTrack(ctx context.Context, c Candidate, v video, none error) (media.Track, string, error) {
	if c.Forced || c.Machine || v.Duration() < media.ShortMs {
		return media.Track{}, "", fmt.Errorf("%w: %v", errRule, none)
	}
	made := ""
	switch t, err := k.ha.Title(ctx, c.TitleID); {
	case err != nil && (holyArrsFailing(err) || ctx.Err() != nil):
		return media.Track{}, "", fmt.Errorf("asking HolyArrs which language the title was made in: %w", err)
	case err == nil:
		made = madeIn(t.OriginalLanguage)
	}
	t, lang, ok := media.PickVoice(v.AllTracks(), made)
	if !ok {
		return media.Track{}, "", fmt.Errorf("%w: %v", errRule, none)
	}
	if b := media.BaseLanguage(made); b != "" && b == media.BaseLanguage(c.Language) {
		lang = ""
	}
	return t, lang, nil
}

// heardOther is the language most of wins were heard in, when it isn't the
// subtitle's and too few are in that to compare any words. "" is a check that
// goes on as usual. Beside a close language it takes as many as a fix by the
// words needs: with fewer only the voice can place the subtitle.
func heardOther(wins []WindowText, subLang string) string {
	in := map[string]int{}
	for _, w := range wins {
		if b := media.BaseLanguage(w.Tr.Language); w.Err == nil && w.Tr.Probability >= fitLangProbMin {
			in[b]++
		}
	}
	want := media.BaseLanguage(subLang)
	own := in[want]
	delete(in, want)
	delete(in, "")
	most := ""
	for l, n := range in {
		if c := cmp.Compare(n, in[most]); c > 0 || c == 0 && l < most {
			most = l
		}
	}
	enough := fitMinLangWindows
	if closeLanguages(most, want) {
		enough = fitMinInliers
	}
	if in[most] < fitMinLangWindows || want != "" && own >= enough {
		return ""
	}
	return most
}

// whyNoWords is why no words of a subtitle in language sub can be compared, with
// track t of tracks heard in the language heard.
func whyNoWords(sub string, tracks []media.Track, t media.Track, heard string) string {
	switch base := media.BaseLanguage(sub); {
	case base == "":
		return fmt.Sprintf("Whisper doesn't know the subtitle's language (%s), so the words can't be compared", strings.ToLower(sub))
	case slices.ContainsFunc(media.UntaggedDialogue(tracks), func(o media.Track) bool { return o.Number != t.Number }):
		return fmt.Sprintf("the audio track that was heard is in %s and none is tagged %s, so the words can't be compared", languageName(heard), languageName(base))
	default:
		return fmt.Sprintf("the video has no %s audio, so the words can't be compared", languageName(base))
	}
}

// voiceAlone checks the timing of a subtitle none of whose words can be
// compared, by the voice in wins, which are of track t in the language heard.
// A fix is only sent when pieces at other places of the track agree, or in a
// short video, which has none, each half of the usual ones by itself. The
// verdict comes first, as the status page shows a note's first part.
func (k *checker) voiceAlone(ctx context.Context, c Candidate, v video, t media.Track, lang string, durMs int64, cues []Cue, wins []WindowText, heard string) (say string, fix *SyncFix, err error) {
	sure := makeSure{
		not: ", but other places in the video don't agree",
		agrees: func(p voicePlace) (bool, error) {
			more, err := k.hearVoice(ctx, c.String()+", another place", v, t, lang, durMs, otherPlaces(v.Duration()))
			return err == nil && voiceAgrees(cues, more, p), err
		},
	}
	if v.Duration() < voiceOtherMinMs {
		sure.not = ", but not clearly enough in so short a video"
		sure.agrees = func(p voicePlace) (bool, error) { return halvesAgree(cues, wins, p), nil }
	}
	return k.placed(cues, wins, languageName(heard), sure)
}

const (
	// In a shorter video the pieces between the usual ones hold hardly a
	// sound those didn't.
	voiceOtherMinMs = 25 * 60_000
	// By how many spreads the place must beat every other in half of the
	// pieces. In 17 episodes of 21 to 26 minutes the right place did by 2.93
	// and more, and a subtitle of another episode by 0.94 at most.
	voiceHalfStandsOut = 2
)

// halvesAgree says whether every other piece alone puts the subtitle where p
// does, and so do the rest: a place found by a few odd ones is in one half only.
func halvesAgree(cues []Cue, wins []WindowText, p voicePlace) bool {
	v, lines := newVoice(voicePieces(wins), voiceStepMs), voiceLines(cues)
	for from := range 2 {
		half := voice{step: v.step}
		for i := from; i < len(v.pieces); i += 2 {
			half.pieces = append(half.pieces, v.pieces[i])
		}
		c := half.slide(lines, p.k, -voiceRangeMs, voiceRangeMs)
		fit := c.all()
		at, _ := c.best(fit)
		if abs64(c.ms(at)-p.ms) > voiceThirdMs || c.standsOut(fit, at) < voiceHalfStandsOut {
			return false
		}
	}
	return true
}

// otherPlaces are where the pieces that make sure of a place start: in the
// middle between two of the usual ones, spread over the video, with two to
// spare for places where nobody speaks.
func otherPlaces(durationMs int64) []int64 {
	at := media.WindowStarts(durationMs)
	var out []int64
	for _, i := range []int{1, 4, 7, 9, 2, 6} {
		if i+1 < len(at) {
			out = append(out, (at[i]+at[i+1])/2)
		}
	}
	return out
}

// hearVoice hears pieces of track t from the places in at, until as many as
// a fix needs have a voice. A piece that is lost ends the check for now.
func (k *checker) hearVoice(ctx context.Context, who string, v video, t media.Track, lang string, durMs int64, at []int64) ([]WindowText, error) {
	var wins []WindowText
	for i, from := range at {
		w := k.window(ctx, fmt.Sprintf("%s, piece %d", who, i+1), v, t, from, durMs, lang)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		outcomeOf(ctx).others = append(outcomeOf(ctx).others, w)
		if errors.Is(w.Err, errASRTimeout) {
			return nil, w.Err
		}
		if n, first := lostWindows([]WindowText{w}); n > 0 {
			return nil, fmt.Errorf("%w: %s, piece %d was lost (%v)", errCutOff, who, i+1, first)
		}
		if wins = append(wins, w); len(newVoice(voicePieces(wins), voiceStepMs).pieces) == voiceOtherPieces {
			break
		}
	}
	return wins, nil
}

// What was heard of the videos checked last is kept in the data folder: about
// 90 KB for each, for the next subtitle of the same video and for a sync after
// a look. A whole season often comes in one language after the other.
const (
	heardVideosMax = 50
	heardVideosFor = 24 * time.Hour
	heardMaxBytes  = 2 << 20 // for one video; only a broken server answers with more
	heardDirName   = "heard"
)

// heardVideos keeps the usual pieces of the videos heard last, so that the
// next check of the same one sends none.
type heardVideos struct{ dataDir, server string }

// heardMu is held from reading such a file to writing it: two checks of one
// video can end at the same moment, and none may lose the other's note.
var heardMu sync.Mutex

type heardVideo struct {
	Lead *float64 // what its word times were moved by (timeWords)
	Wins []heardPiece
	// Used names the checks of words that went by these pieces (heardUse).
	Used []string `json:",omitempty"`
}

type heardPiece struct {
	BaseMs, CutMs int64
	NoAudio       bool `json:",omitempty"` // the track has none there (errNoAudio)
	Tr            Transcript
}

// heardUse names a check of the words in a subtitle: its language, its hash and
// whether the check may change the file. No server says which model it runs, so
// the same check made twice hears the video anew: somebody may have changed the
// model. A sync after a look isn't the same.
func heardUse(lang string, sum [32]byte, look bool) string {
	return fmt.Sprintf("%s %t %x", lang, look, sum)
}

func (hs heardVideos) dir() string { return filepath.Join(hs.dataDir, heardDirName) }

// videoState is the video's size and time of change, to tell it from a
// better copy that takes its place, "" when it can't be looked at.
func videoState(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d %d", fi.Size(), fi.ModTime().UnixNano())
}

// name is the file for a track of the video in that state, heard by this
// server when told that language, "" without a state. It is a hash, as the
// server's address can hold a password.
func (hs heardVideos) name(path, state string, t media.Track, told string) string {
	if state == "" {
		return ""
	}
	return fmt.Sprintf("%x.json", sha256.Sum256(fmt.Appendf(nil, "2 %q %s %d %q %q %s", path, state, t.Number, told, hs.server, madeTiming)))
}

// keep saves wins, unless one of them has no answer or too few have a voice
// to say anything: then the next check asks the server again. So it does when
// the video isn't in state any more, the one it was opened in. use is the
// check of words they were heard for, "" for one by the voice. The checks noted
// before stay: each of them made again hears the video, or of two subtitles
// checked in turn the second would always go by what was heard for the first.
func (hs heardVideos) keep(ctx context.Context, path, state string, t media.Track, told, use string, wins []WindowText) error {
	name := hs.name(path, state, t, told)
	if state != videoState(path) {
		return nil
	}
	if n, _ := unheardWindows(wins); n > 0 || name == "" || len(newVoice(voicePieces(wins), voiceStepMs).pieces) < voiceMinPieces {
		return nil
	}
	heardMu.Lock()
	defer heardMu.Unlock()
	var h, old heardVideo
	if b, err := os.ReadFile(filepath.Join(hs.dir(), name)); err == nil && json.Unmarshal(b, &old) == nil {
		h.Used = old.Used
	}
	if use != "" && !slices.Contains(h.Used, use) {
		h.Used = append(h.Used, use)
	}
	if lead, ok := wordLeadFrom(ctx); ok {
		h.Lead = &lead
	}
	for _, w := range wins {
		h.Wins = append(h.Wins, heardPiece{w.BaseMs, w.cutMs, w.Err != nil, w.Tr})
	}
	b, err := json.Marshal(h)
	if err == nil && len(b) > heardMaxBytes {
		err = fmt.Errorf("%d bytes are too many", len(b))
	}
	if err == nil {
		err = os.MkdirAll(hs.dir(), 0o700)
	}
	if err == nil {
		err = writeFileAtomic(hs.dir(), name, b)
	}
	hs.prune()
	return err
}

// of is what was heard of the track, nil when it isn't kept or the check of
// words use went by it already, and ctx for the pieces heard later.
func (hs heardVideos) of(ctx context.Context, path, state string, t media.Track, told, use string) (context.Context, []WindowText) {
	hs.prune()
	var h heardVideo
	if b, err := os.ReadFile(filepath.Join(hs.dir(), hs.name(path, state, t, told))); err != nil || json.Unmarshal(b, &h) != nil || slices.Contains(h.Used, use) {
		return ctx, nil
	}
	var wins []WindowText
	for _, p := range h.Wins {
		w := WindowText{BaseMs: p.BaseMs, cutMs: p.CutMs, Tr: p.Tr}
		if p.NoAudio {
			w.Err = errNoAudio
		}
		wins = append(wins, w)
	}
	if h.Lead != nil {
		ctx = withWordLead(ctx, *h.Lead)
	}
	return ctx, wins
}

// used notes uses, checks that needn't go by what is kept of the track again. The file
// stays as old as it is, so its day isn't longer for it.
func (hs heardVideos) used(path, state string, t media.Track, told string, uses ...string) error {
	heardMu.Lock()
	defer heardMu.Unlock()
	name := hs.name(path, state, t, told)
	p := filepath.Join(hs.dir(), name)
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var h heardVideo
	if err := json.Unmarshal(b, &h); err != nil {
		return err
	}
	h.Used = append(h.Used, uses...)
	if b, err = json.Marshal(h); err != nil {
		return err
	}
	if err := writeFileAtomic(hs.dir(), name, b); err != nil {
		return err
	}
	return os.Chtimes(p, time.Time{}, fi.ModTime())
}

// prune removes what is a day old or, by a clock put back, from later than
// now, and the oldest past heardVideosMax.
func (hs heardVideos) prune() {
	ents, _ := os.ReadDir(hs.dir())
	at := map[string]int64{}
	for _, e := range ents {
		if fi, err := e.Info(); err != nil || !strings.HasSuffix(e.Name(), ".json") {
			continue // gone, or being written
		} else if ms := fi.ModTime().UnixMilli(); agedUnder(heardVideosFor, ms, time.Now()) {
			at[e.Name()] = ms
		} else {
			os.Remove(filepath.Join(hs.dir(), e.Name()))
		}
	}
	names := slices.SortedFunc(maps.Keys(at), func(a, b string) int { return cmp.Compare(at[b], at[a]) })
	for _, old := range names[min(len(names), heardVideosMax):] {
		os.Remove(filepath.Join(hs.dir(), old))
	}
}
