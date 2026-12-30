package plugin

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"whisper-subtitles/internal/media"
)

// How the chunks of a film are joined into one subtitle (transcribe.go asks for
// them): where each one ends, what speech is its own, and which words heard on
// both sides of a cut are written.
const (
	// cutPauseMs is how far from its planned end a chunk may end instead.
	cutPauseMs = 7_000
	// echoSlackMs: a segment at the start of a chunk that starts this much
	// before the end of the last kept one has the previous chunk's speech
	// in it, heard again.
	echoSlackMs = 200
	// sameWordMs is how far apart the two hearings of a word may put it;
	// sameWordsMs for two words or more in a row that came without times.
	sameWordMs  = 1000
	sameWordsMs = 5000
	// Whisper makes up a lone thanks or "you" where audio starts: at an
	// upload's start and at each engineStepMs the engine decodes in. Such a
	// line starting within edgeSlackMs of one is dropped.
	engineStepMs = 30_000
	edgeSlackMs  = 250
)

// edgeFillers are the whole lines, lowercased and without punctuation, that
// are dropped at a piece edge. Anywhere else they are kept: people say them.
var edgeFillers = map[string]bool{"you": true, "thank you": true, "thank": true, "thanks for watching": true, "thank you for watching": true}

// fillerLine says whether text is one of edgeFillers.
func fillerLine(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	return edgeFillers[strings.Join(words, " ")]
}

// atEdge says whether relMs, a time inside an upload, is within
// edgeSlackMs of the upload's start or of a engineStepMs mark in it.
func atEdge(relMs int64) bool {
	if relMs < 0 {
		return false
	}
	m := relMs % engineStepMs
	return m <= edgeSlackMs || engineStepMs-m <= edgeSlackMs
}

// ownChunk is the chunk owning the speech in tr from start to a pause near
// ownEnd, or to the end of the video when tr reaches it. tr is what was heard
// of win; prev and left are chunk's.
func ownChunk(tr Transcript, win media.Window, start, ownEnd, dur int64, prev, left []tSeg, settled *wordTiming) chunkFile {
	last := ownEnd+chunkPadMs >= dur
	// The make's settled word timing, or this chunk's own if it can tell;
	// until then DTW is assumed (decideWordTiming's default).
	var timing string
	var lead float64
	sure := settled != nil
	if tr.Words {
		wt := decideWordTiming([]Transcript{tr})
		if settled != nil {
			wt = *settled
		}
		tr, lead, sure = moveWords(tr, wt.lead), wt.lead, wt.sure
		timing = wt.why
		// A mixed answer's reason already says how each mark moved (also
		// when restored from a kept chunk); one figure would be wrong.
		if !wt.perSegment && !strings.Contains(timing, " moved ") {
			timing = fmt.Sprintf("%s; word times moved %+.2f s", wt.why, wt.lead)
		}
	} else if settled != nil {
		timing, lead = settled.why, settled.lead
	}
	next := dur
	switch {
	case win.BrokenTo > 0:
		// The video can't be read from here to BrokenTo, where the next
		// chunk starts: this one keeps all it heard. A line that starts
		// after the sound is made up.
		ownEnd, next = win.EndMs, min(max(win.BrokenTo, start+1000), dur)
	case last:
		ownEnd = math.MaxInt64 // the last chunk keeps everything after start
	default:
		ownEnd = cutInPause(tr, win.BaseMs, ownEnd, win.EndMs)
		next = ownEnd
	}
	if win.BaseMs >= start {
		prev, left = nil, nil // no sound from before the cut is in it, so nothing is heard again
	}
	kept, dropped, fillers := ownSegments(tr, win.BaseMs, start, ownEnd, prev, left)
	if win.BrokenTo > 0 {
		endBy(kept, win.EndMs)
	}
	ch := chunkFile{Start: start, Next: next, Segs: kept, Timing: timing, Lead: lead, Settled: sure}
	if win.BrokenAtStart && win.BaseMs-start > 1000 { // no chunk before it met this damage
		ch.damaged(start, win.BaseMs)
	}
	if win.BrokenTo > 0 {
		ch.damaged(min(win.EndMs, next), next)
	}
	var heard []tSeg
	for _, s := range byStart(tr.Segments) {
		if seg := segAt(s, win.BaseMs); !notSpeech(s) && seg.Text != "" {
			heard = append(heard, seg)
			if seg.StartMs >= ownEnd && win.BrokenTo == 0 {
				ch.Left = append(ch.Left, seg)
			}
		}
	}
	if n := lostWords(left, heard, append(slices.Clone(prev[max(0, len(prev)-3):]), kept...)); n > 1 {
		ch.Notes = append(ch.Notes, fmt.Sprintf("%d words heard in both chunks around %s are in neither one's lines", n, srtStamp(start)))
	}
	if dropped > 0 {
		ch.Notes = append(ch.Notes, droppedNote+strconv.Itoa(dropped))
	}
	if len(fillers) > 0 {
		ch.Notes = append(ch.Notes, fillers...)
		ch.Notes = append(ch.Notes, fillerNote+strconv.Itoa(len(fillers)))
	}
	if tr.Overruns > 0 {
		ch.Notes = append(ch.Notes, fmt.Sprintf("%d segments ran past the audio and were dropped", tr.Overruns))
	}
	return ch
}

// endBy ends the segments said before end no later than that: Whisper can have
// the last line run on past the sound, over what the video has damaged after it.
func endBy(segs []tSeg, end int64) {
	for i, s := range segs {
		if s.StartMs >= end {
			continue
		}
		segs[i].EndMs = min(s.EndMs, end)
		for j, w := range s.Words {
			if w.StartMs < end {
				segs[i].Words[j].EndMs = min(w.EndMs, end)
			}
		}
	}
}

// cutInPause is where a chunk planned to end at end ends: in the middle of
// the widest pause Whisper heard within cutPauseMs of it, the nearest one when
// several are as wide. heardTo is where the upload ends.
func cutInPause(tr Transcript, baseMs, end, heardTo int64) int64 {
	lo, hi := end-cutPauseMs, min(end+cutPauseMs, heardTo)
	best, width := end, int64(-1)
	pause := func(from, to int64) {
		from, to = max(from, lo), min(to, hi)
		mid := (from + to) / 2
		if w := to - from; w > width || w == width && abs64(mid-end) < abs64(best-end) {
			best, width = mid, w
		}
	}
	said := baseMs
	for _, s := range byStart(tr.Segments) {
		if notSpeech(s) || cleanText(s.Text) == "" {
			continue
		}
		seg := segAt(s, baseMs)
		if seg.StartMs >= said {
			pause(said, seg.StartMs)
		}
		said = max(said, saidTo(seg))
	}
	pause(said, hi)
	return best
}

func byStart(segs []Segment) []Segment {
	segs = slices.Clone(segs)
	sort.SliceStable(segs, func(i, j int) bool { return segs[i].Start < segs[j].Start })
	return segs
}

// segAt is s in the video's time: the upload starts at baseMs.
func segAt(s Segment, baseMs int64) tSeg {
	at := func(sec float64) int64 { return baseMs + int64(math.Round(sec*1000)) }
	seg := tSeg{StartMs: at(s.Start), EndMs: at(s.End), Text: cleanText(s.Text)}
	for _, w := range s.Words {
		if w.End == 0 {
			continue // sent without times, in a line that starts with the upload
		}
		seg.Words = append(seg.Words, tWord{StartMs: at(w.Start), EndMs: at(w.End), Text: w.Word})
	}
	return seg
}

// saidTo is when a segment's last word ends: the segment's own end often
// runs on into the pause after it.
func saidTo(s tSeg) int64 {
	if n := len(s.Words); n > 0 {
		return max(s.StartMs, s.Words[n-1].EndMs)
	}
	return s.EndMs
}

// ownSegments keeps the speech of one chunk: segments Whisper did not mark
// as not speech, with text, starting in [start, ownEnd), what is left of those
// across the cut at start (restOf), and what the chunk before left to this one
// though it is said before the cut (leftBehind). prev is the speech kept
// before, and left what that chunk heard after the cut.
// Times move from the upload's to the video's by baseMs. dropped counts the
// not-speech segments; fillers describes each filler line dropped at a piece
// edge.
func ownSegments(tr Transcript, baseMs, start, ownEnd int64, prev, left []tSeg) (kept []tSeg, dropped int, fillers []string) {
	before, theirs := endOf(prev), wordsOfAll(left[:min(3, len(left))])
	segs := byStart(tr.Segments)
	for i, s := range segs {
		seg := segAt(s, baseMs)
		if seg.StartMs < start && saidTo(seg) <= start {
			var next []tWord
			for j := i + 1; j < len(segs) && len(next) == 0; j++ {
				if !notSpeech(segs[j]) {
					next, _ = wordsIn(segAt(segs[j], baseMs))
				}
			}
			if seg, theirs = before.leftBehind(seg, next, theirs); seg.Text == "" {
				continue // the chunk before has it
			}
		}
		if seg.StartMs >= ownEnd {
			continue // the next chunk's
		}
		if notSpeech(s) {
			dropped++
			continue
		}
		if seg.Text == "" {
			continue
		}
		if rel := int64(math.Round(s.Start * 1000)); fillerLine(seg.Text) && atEdge(rel) {
			fillers = append(fillers, fmt.Sprintf("dropped %q at %s, %.1f s into the upload", seg.Text, srtStamp(seg.StartMs), float64(rel)/1000))
			continue
		}
		if seg.StartMs < start+chunkPadMs && seg.StartMs < before.echo {
			if seg = before.restOf(seg); seg.Text == "" {
				continue // heard again across the cut
			}
		}
		kept = append(kept, seg)
	}
	return kept, dropped, fillers
}

// keptEnd is how the speech kept before a cut ends: its last words, whether
// they came with times, and when the last one ends. A segment that starts
// before echo has some of them in it, heard again.
type keptEnd struct {
	words     []tWord
	timed     bool
	end, echo int64
}

func endOf(kept []tSeg) keptEnd {
	e := keptEnd{timed: true, end: -1, echo: -1}
	kept = slices.Clone(kept[max(0, len(kept)-3):])
	slices.SortStableFunc(kept, func(a, b tSeg) int { return cmp.Compare(saidTo(a), saidTo(b)) })
	for _, s := range kept {
		ws, ok := wordsIn(s)
		e.words, e.timed, e.end = append(e.words, ws...), e.timed && ok, saidTo(s)
	}
	if n := len(e.words); n > 0 {
		e.echo = max(e.end-echoSlackMs, (e.words[n-1].StartMs+e.words[n-1].EndMs)/2)
	}
	return e
}

// restOf is what a segment heard across a cut adds to the speech kept before
// it: the words after that speech's last ones, or those after its end when
// these aren't in it. Its Text is "" when nothing is left.
func (e keptEnd) restOf(s tSeg) tSeg {
	words, timed := wordsIn(s)
	from := 0
	for from < len(words) && (words[from].StartMs+words[from].EndMs)/2 < e.end {
		from++
	}
	// Where s says the last words again: most of them in a row, and of
	// those the nearest in time.
	tail := e.words
	run, near := 0, int64(0)
	for i := range words {
		n := 0
		for n <= i && n < len(tail) && sameWord(words[i-n].Text, tail[len(tail)-1-n].Text) {
			n++
		}
		if n == 0 {
			continue
		}
		most := int64(sameWordMs)
		if n > 1 && !(timed && e.timed) {
			most = sameWordsMs
		}
		if d := abs64(words[i].EndMs - tail[len(tail)-1].EndMs); d < most && (n > run || n == run && d < near) {
			run, near, from = n, d, i+1
		}
	}
	return s.from(words, from)
}

// saidLast says whether words are the last ones kept, heard again at about the
// same time: a "No." half a minute earlier is another one.
func (e keptEnd) saidLast(words []tWord, timed bool) bool {
	n := len(words)
	if n == 0 || n > len(e.words) || !slices.EqualFunc(words, e.words[len(e.words)-n:], func(a, b tWord) bool { return sameWord(a.Text, b.Text) }) {
		return false
	}
	most := int64(sameWordMs)
	if !timed || !e.timed {
		most = sameWordsMs
	}
	return abs64(words[n-1].EndMs-e.words[len(e.words)-1].EndMs) < most
}

// leftBehind is the end of a segment before the cut that the chunk before
// heard too, but as the first words after it: theirs, what that chunk left to
// this one. A word that stands alone in a pause can be put at either end of
// it. It is "" when that chunk has the segment, or didn't hear it at all. next
// is what this chunk heard next: when that starts with the same words, they
// are said there. The second result is what remains of theirs.
func (e keptEnd) leftBehind(s tSeg, next, theirs []tWord) (tSeg, []tWord) {
	same := func(a, b tWord) bool { return sameWord(a.Text, b.Text) }
	words, timed := wordsIn(s)
	for from, w := range words {
		rest := words[from:]
		n := len(rest)
		if n > len(theirs) || !slices.EqualFunc(rest, theirs[:n], same) {
			continue
		}
		if (w.StartMs+w.EndMs)/2 < e.end || theirs[0].StartMs-w.StartMs > sameWordsMs ||
			e.saidLast(rest, timed) {
			break // the last words that chunk kept, or others
		}
		if len(next) > 0 && same(next[0], theirs[0]) && (n == len(theirs) || !same(next[0], theirs[n])) {
			break
		}
		return s.from(words, from), theirs[n:]
	}
	return tSeg{}, theirs
}

// wordsOfAll is the words of several segments in a row.
func wordsOfAll(segs []tSeg) (out []tWord) {
	for _, s := range segs {
		ws, _ := wordsIn(s)
		out = append(out, ws...)
	}
	return out
}

// from is what is left of a segment, whose words are words, from one of them
// on. Its Text is "" when that has no word in it.
func (s tSeg) from(words []tWord, from int) tSeg {
	if from == 0 {
		return s
	}
	rest := tSeg{EndMs: s.EndMs}
	var b strings.Builder
	for i, w := range words[from:] {
		if i == 0 {
			rest.StartMs = w.StartMs
		}
		b.WriteString(w.Text)
	}
	rest.Text = cleanText(b.String())
	if !hasWords(rest.Text) {
		return tSeg{}
	}
	// Words move with their server's timing (moveWords) and the segment's
	// end doesn't: a short word alone could end before it starts.
	rest.EndMs = max(rest.EndMs, words[len(words)-1].EndMs, rest.StartMs+1)
	for _, w := range s.Words {
		if w.StartMs >= rest.StartMs {
			rest.Words = append(rest.Words, w)
		}
	}
	return rest
}

// lostWords counts the words the chunk before left to this one (left), that
// this one heard too (heard), and that neither wrote (kept).
func lostWords(left, heard, kept []tSeg) int {
	in := func(segs []tSeg, w tWord) bool {
		return slices.ContainsFunc(segs, func(s tSeg) bool {
			if s.EndMs < w.StartMs-sameWordMs || s.StartMs > w.StartMs+sameWordMs {
				return false
			}
			ws, _ := wordsIn(s)
			return slices.ContainsFunc(ws, func(x tWord) bool { return abs64(x.StartMs-w.StartMs) < sameWordMs && sameWord(x.Text, w.Text) })
		})
	}
	n := 0
	for _, s := range left {
		ws, _ := wordsIn(s)
		for _, w := range ws {
			if in(heard, w) && !in(kept, w) {
				n++
			}
		}
	}
	return n
}

// wordsIn is a segment's words, and whether their times are the server's own.
func wordsIn(s tSeg) ([]tWord, bool) {
	if ws := timedText(s); ws != nil {
		return ws, true
	}
	return spreadText(s), false
}

// spreadText is a segment's words when none came with times: its time is
// shared by their letters. In a script written without spaces each letter is a
// word.
func spreadText(s tSeg) []tWord {
	text := []rune(s.Text)
	at := func(i int) int64 { return s.StartMs + (s.EndMs-s.StartMs)*int64(i)/int64(len(text)) }
	var out []tWord
	from := 0
	for i := range text {
		if i+1 == len(text) || text[i] == ' ' || unspacedRune(text[i+1]) {
			out = append(out, tWord{StartMs: at(from), EndMs: at(i + 1), Text: string(text[from : i+1])})
			from = i + 1
		}
	}
	return out
}

func sameWord(a, b string) bool {
	x, _ := lettersOf([]rune(a))
	y, _ := lettersOf([]rune(b))
	return len(x) > 0 && slices.Equal(x, y)
}
