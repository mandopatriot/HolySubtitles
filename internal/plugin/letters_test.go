package plugin

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// inLetters rewrites the text of cues with r, times kept.
func inLetters(cues []Cue, r *strings.Replacer) []Cue {
	out := slices.Clone(cues)
	for i := range out {
		out[i].Text = r.Replace(out[i].Text)
	}
	return out
}

// A subtitle and Whisper can write one text with other letters: Serbian in
// its Latin or its Cyrillic alphabet, an accent in its letter or after it. It
// fits the speech and is synced like any other, and another film's text in
// such letters is still turned down.
func TestCheckOtherLetters(t *testing.T) {
	cyrillic := strings.NewReplacer("a", "а", "b", "б", "c", "ц", "d", "д", "e", "е", "f", "ф", "g", "г", "h", "х",
		"i", "и", "j", "ј", "k", "к", "l", "л", "m", "м", "n", "н", "o", "о", "p", "п", "r", "р", "s", "с", "t", "т",
		"u", "у", "v", "в", "z", "з")
	joined := strings.NewReplacer("a", "ả", "e", "ế", "i", "ị", "o", "ợ", "u", "ừ", "y", "ỹ")
	// Only the tone apart, as some Vietnamese keyboards type it, and every accent.
	tones := strings.NewReplacer("a", "a\u0309", "e", "ê\u0301", "i", "i\u0323", "o", "ơ\u0323", "u", "ư\u0300", "y", "y\u0303")
	apart := strings.NewReplacer("a", "a\u0309", "e", "e\u0302\u0301", "i", "i\u0323", "o", "o\u031b\u0323", "u", "u\u031b\u0300", "y", "y\u0303")
	latin := strings.NewReplacer()
	for _, c := range []struct {
		name, lang string
		sub, heard *strings.Replacer
	}{
		{"Serbian in Latin letters, heard in Cyrillic", "sr", latin, cyrillic},
		{"Serbian in Cyrillic letters, heard in Latin", "sr", cyrillic, latin},
		{"Vietnamese with its tones apart", "vi", tones, joined},
		{"Vietnamese with every accent apart", "vi", apart, joined},
	} {
		for _, other := range []bool{false, true} {
			cues, spoken := film(21, filmMs), film(21, filmMs)
			if other {
				spoken = film(36, filmMs)
			}
			av := newFakeAV(inLetters(spoken, c.heard), 1, 2500)
			av.tracks[0].Language = c.lang
			for k, tr := range av.heard {
				tr.Language = c.lang
				av.heard[k] = tr
			}
			r := newRig(t, av, inLetters(cues, c.sub))
			r.c.Language, r.ft.row.Language, r.c.Fetched, r.k.turnDown = c.lang, c.lang, true, true
			out := &syncOutcome{}
			err := r.k.check(withOutcome(context.Background(), out), r.c, r.loc)
			switch {
			case other && (!out.TurnedDown || len(r.ft.syncs) != 0):
				t.Errorf("%s, another film's text: turned down %t, %d syncs: %v", c.name, out.TurnedDown, len(r.ft.syncs), err)
			case !other && (err != nil || out.TurnedDown || len(r.ft.syncs) != 1 || abs64(out.Fix.OffsetMS-2500) > 100):
				t.Errorf("%s: %d syncs by %s, turned down %t: %v", c.name, len(r.ft.syncs), out.Fix, out.TurnedDown, err)
			}
		}
	}
}

func TestLetters(t *testing.T) {
	for in, want := range map[string][]string{
		"Tie\u0302\u0301ng Viê\u0323t":    {"tiếng", "việt"},
		"E\u0301te\u0301 a\u030a n\u0303": {"été", "å", "ñ"},
		"и\u0306 е\u0308":                 {"й", "ё"},
		// Marks no letter takes stay, and so do those of other scripts.
		"q\u0301 का كَ": {"q\u0301", "का", "كَ"},
	} {
		if got := tokenList(in); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"Љубав, џез и њих Ђура": "LJubav, džez i njih Đura",
		"ЊЕГОШ: Ћао, шта ће?":   "NJEGOŠ: Ćao, šta će?",
		"Ljubav, džez, ćao":     "Ljubav, džez, ćao",
	} {
		if got := latinCues([]Cue{{Text: in}}, "sr")[0].Text; got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if got := latinCues([]Cue{{Text: in}}, "mk")[0].Text; got != in {
			t.Errorf("Macedonian %q became %q", in, got)
		}
	}
}
