package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"whisper-subtitles/internal/media"
)

// dubLowMatch: a subtitle that matches less of the speech than this may
// follow another version. Its reason then says so, and it gets no score.
// Right ones in the language heard matched 0.36 and more, of nine that
// translate the original beside a dub four matched 0.13 to 0.30.
const dubLowMatch = 1.0 / 3

// otherVersion says why a subtitle that matches little or none of the speech
// may be right all the same: it may follow another version of the title than
// the audio heard. An English subtitle that translates the Japanese
// original matches a freely worded English dub as little as another film's
// would, and it is right for whoever watches the original. That can be when
// the title wasn't made in the language heard or, when HolyArrs doesn't know
// the title's language, when the video has audio in another one. "" is a
// subtitle that can only be judged by what was heard. audio is the language of
// that version, and has says whether the video has it. The error is HolyArrs
// failing for now; when it has no answer at all, as for a title that is gone,
// nothing is judged either.
func (k *checker) otherVersion(ctx context.Context, c Candidate, tracks []media.Track) (why, audio string, has bool, err error) {
	t, err := k.ha.Title(ctx, c.TitleID)
	switch {
	case err != nil && (holyArrsFailing(err) || ctx.Err() != nil):
		return "", "", false, fmt.Errorf("asking HolyArrs which language the title was made in: %w", err)
	case err != nil:
		return "HolyArrs can't say which language the title was made in, so the subtitle may follow another version", "", false, nil
	}
	heard := media.BaseLanguage(c.Language)
	made := madeIn(t.OriginalLanguage)
	if b := media.BaseLanguage(made); b == heard {
		return "", "", false, nil
	} else if b != "" && made != "yue" {
		made = b
	}
	others := slices.DeleteFunc(media.DialogueLanguages(tracks), func(l string) bool { return l == heard })
	switch {
	case made != "" && slices.Contains(others, media.BaseLanguage(made)):
		return fmt.Sprintf("the title was made in %s and the video has that audio too, so the subtitle may follow that", languageName(made)), made, true, nil
	case made != "":
		return fmt.Sprintf("the title was made in %s, so the subtitle may follow that version", languageName(made)), made, false, nil
	case len(others) > 0:
		names := make([]string, len(others))
		for i, l := range others {
			names[i] = languageName(l)
		}
		return fmt.Sprintf("the video also has audio in %s, so the subtitle may follow that", strings.Join(names, ", ")), others[0], true, nil
	}
	return "", "", false, nil
}

// madeIn is the language HolyArrs says a title was made in, "" for none.
func madeIn(lang string) string {
	switch lang = strings.ToLower(strings.TrimSpace(lang)); lang {
	case "xx", "und": // TMDB's "no language"
		return ""
	case "cn": // TMDB's code for Cantonese
		return "yue"
	}
	return lang
}

// byVoice checks the timing of a subtitle that may follow the version with
// audio in another language. No words match then, but both versions speak at
// the same moments, so the subtitle is placed by the voice in wins. A fix is
// only sent when a few pieces of the other audio put it there too, and no
// words, the lines that do match, speak against it. say is what was found, to
// go after the reason.
func (k *checker) byVoice(ctx context.Context, c Candidate, v video, cues []Cue, wins []WindowText, words []anchor, audio string, has bool) (say string, fix *SyncFix, err error) {
	if v.Duration() < media.ShortMs {
		return "the video is too short to check its timing by the voice", nil, nil
	}
	sure := makeSure{words: words, and: " and " + languageName(audio), not: " but not in " + languageName(audio),
		agrees: func(p voicePlace) (bool, error) { return k.otherAudioAgrees(ctx, c, v, cues, p, audio) }}
	switch {
	case !has && audio == "":
		sure.no = ", and nothing else in the video can make sure"
	case !has:
		sure.no = fmt.Sprintf(", and the video has no %s audio to make sure", languageName(audio))
	}
	return k.placed(cues, wins, languageName(media.BaseLanguage(c.Language)), sure)
}

// makeSure is how a place found by the voice is made sure of before a fix is
// sent, with what to say after "against the voice in English".
type makeSure struct {
	words  []anchor // the lines whose words match, as they are
	no     string   // why it can't be, "" when it can
	and    string   // it agreed
	not    string   // it didn't
	agrees func(voicePlace) (bool, error)
}

// placed is where the voice in wins, in the language named heard, puts the
// subtitle: say is what was found, and fix what to send when it is sure.
func (k *checker) placed(cues []Cue, wins []WindowText, heard string, sure makeSure) (say string, fix *SyncFix, err error) {
	p := placeByVoice(cues, wins)
	if n, first := lostWindows(wins); n > 0 && p.why == voiceTooLittle {
		return "", nil, fmt.Errorf("%w: %d of %d windows were lost (%v); %s", errCutOff, n, len(wins), first, p.why)
	}
	if !p.sure {
		if n, _ := lostWindows(wins); n > 0 { // they may be why, but another try costs up to 24 pieces
			p.why += fmt.Sprintf(", and %d of %d windows were lost", n, len(wins))
		}
		return fmt.Sprintf("its timing couldn't be checked by the voice alone (%s)", p.why), nil, nil
	}
	is, was := fmt.Sprintf("are %s%s against", secsWord(p.ms), earlyLate(p.ms)), fmt.Sprintf("were %s%s against", secsWord(p.ms), earlyLate(p.ms))
	switch {
	case p.from != 0:
		is, was = "are at another frame rate than", "ran at another frame rate than"
	case abs64(p.ms) < voiceInStepMs:
		return "its lines are mostly in step with the voice, but a part of them can still be off", nil, nil
	case abs64(p.ms) < voiceFixMinMs:
		return fmt.Sprintf("its lines are about %s%s against the voice, too little to fix this way", secsWord(p.ms), earlyLate(p.ms)), nil, nil
	}
	rates := ""
	if p.from != 0 {
		rates = fmt.Sprintf(" (%g to %g fps)", p.from, p.to)
	}
	if p.wordsElsewhere(sure.words) {
		return fmt.Sprintf("its lines %s the voice in %s%s, but the words that match put them elsewhere, so nothing was changed", is, heard, rates), nil, nil
	}
	if sure.no != "" {
		return fmt.Sprintf("its lines %s the voice in %s%s%s, so nothing was changed", is, heard, rates, sure.no), nil, nil
	}
	f := p.fix()
	early := 0
	for _, q := range cues {
		if fixedAt(f, q.StartMs) < 0 {
			early++
		}
	}
	if early > fitMaxNegativeCues {
		return fmt.Sprintf("its lines %s the voice in %s%s, but the fix would put %d lines before the video starts, so nothing was changed", is, heard, rates, early), nil, nil
	}
	if n, first := lostWindows(wins); n > 0 {
		return "", nil, fmt.Errorf("%w: %d of %d windows were lost (%v); no fix is sent for lines nobody heard", errCutOff, n, len(wins), first)
	}
	if n, first := unheardWindows(wins); n > 0 && p.unheardPart(wins) { // damaged or refused: another try hears no more
		return fmt.Sprintf("its lines %s the voice in %s%s, but %d of %d windows couldn't be heard (%v), so nothing was changed", is, heard, rates, n, len(wins), first), nil, nil
	}
	agrees, err := sure.agrees(p)
	if err != nil {
		return "", nil, err
	}
	if !agrees {
		return fmt.Sprintf("its lines %s the voice in %s%s%s, so nothing was changed", is, heard, rates, sure.not), nil, nil
	}
	return fmt.Sprintf("its lines %s the voice in %s%s%s", was, heard, sure.and, rates), &f, nil
}

// otherAudioAgrees hears a few pieces of the video's audio in another
// language, spread over those the place was found by, and says whether they
// put the subtitle at the same place.
func (k *checker) otherAudioAgrees(ctx context.Context, c Candidate, v video, cues []Cue, p voicePlace, audio string) (bool, error) {
	ch, err := media.PickAudio(v.AllTracks(), audio)
	if err != nil {
		return false, nil
	}
	durMs, err := windowDur(ch.Track)
	if err != nil {
		return false, nil
	}
	var wins []WindowText
	for i := range voiceOtherPieces {
		at := p.bases[(2*i+1)*len(p.bases)/(2*voiceOtherPieces)]
		w := k.window(ctx, fmt.Sprintf("%s, %s audio, window %d of %d", c, languageName(audio), i+1, voiceOtherPieces), v, ch.Track, at, durMs, media.BaseLanguage(audio))
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if errors.Is(w.Err, errASRTimeout) {
			return false, w.Err
		}
		if n, first := lostWindows([]WindowText{w}); n > 0 {
			return false, fmt.Errorf("%w: a window of the %s audio was lost (%v)", errCutOff, languageName(audio), first)
		}
		wins = append(wins, w)
	}
	return voiceAgrees(cues, wins, p), nil
}
