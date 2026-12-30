package media

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestBaseLanguage(t *testing.T) {
	for in, want := range map[string]string{
		"en": "en", "eng": "en", "ENG": "en", "en-US": "en", "pt-BR": "pt", "por": "pt", "pob": "pt",
		"es-419": "es", "es-ES": "es", "spa": "es", "ger": "de", "deu": "de", "fre": "fr", "fra": "fr",
		"zh-Hant": "zh", "chi": "zh", "zho": "zh", "iw": "he", "cmn": "zh", "cmn-Hans": "zh", "fil": "tl",
		// Whisper's Norwegian is Bokmål too, and Nynorsk it has apart.
		"nob": "no", "nb": "no", "nb-NO": "no", "nor": "no", "no": "no", "nno": "nn", "nn-NO": "nn",
		"mr": "mr", "mar": "mr", "kn": "kn", "kan": "kn", "kn-IN": "kn",
		"guj": "gu", "bel": "be", "mao": "mi", "mri": "mi", "jav": "jw", "jv": "jw", "haw": "haw", "tib": "bo",
		// In HolyArrs's table, but not in Whisper.
		"ga": "", "gle": "", "ku": "", "ckb": "", "epo": "",
		"und": "", "zxx": "", "mul": "", "": "", "xx": "", "klingon": "",
	} {
		if got := BaseLanguage(in); got != want {
			t.Errorf("BaseLanguage(%q) = %q, want %q", in, got, want)
		}
	}
}

func audio(num uint64, lang, codec string, ch uint64, bps int64, def bool, name string) Track {
	return Track{Number: num, Audio: true, Enabled: true, Language: lang, CodecID: codec, Channels: ch, BPS: bps, Default: def, Name: name}
}

func TestPickAudio(t *testing.T) {
	video := Track{Number: 0, Audio: false, Enabled: true, Language: "eng"}
	cases := []struct {
		name     string
		tracks   []Track
		sub      string
		want     uint64
		untagged bool
		err      string // part of the error; "" for a pick
	}{
		// The test library's own layouts.
		{"main DTS, not the cheaper commentary", []Track{video,
			audio(1, "eng", "A_DTS", 6, 1_536_000, true, "Main Audio DTS 5.1 @ 1.5 mbps"),
			audio(2, "eng", "A_VORBIS", 2, 0, false, "Commentary Vorbis 2.0")}, "en", 1, false, ""},
		{"main AAC 5.1, not the two AAC 2.0 commentaries", []Track{video,
			audio(1, "eng", "A_AAC", 6, 0, true, ""),
			audio(2, "eng", "A_AAC", 2, 0, false, "Commentary 1"),
			audio(3, "eng", "A_AAC", 2, 0, false, "Commentary 2")}, "en", 1, false, ""},
		{"two dialogue tracks: English subtitle takes the English track", []Track{video,
			audio(1, "spa", "A_EAC3", 6, 576_000, true, ""),
			audio(2, "eng", "A_EAC3", 6, 640_000, false, "")}, "en", 2, false, ""},
		{"two dialogue tracks: Spanish subtitle takes the Spanish default", []Track{video,
			audio(1, "es-ES", "A_EAC3", 6, 576_000, true, ""),
			audio(2, "eng", "A_EAC3", 6, 640_000, false, "")}, "es-419", 1, false, ""},
		// Smallest of the matching dialogue tracks.
		{"stated bitrates: AC-3 over TrueHD", []Track{
			audio(1, "eng", "A_TRUEHD", 8, 4_500_000, true, ""),
			audio(2, "eng", "A_AC3", 6, 640_000, false, "")}, "en", 2, false, ""},
		{"no bitrates: codec order", []Track{
			audio(1, "eng", "A_DTS/LOSSLESS", 6, 0, true, ""),
			audio(2, "eng", "A_EAC3", 6, 0, false, ""),
			audio(3, "eng", "A_AC3", 6, 0, false, "")}, "en", 3, false, ""},
		{"one bitrate missing: codec order, not a mixed compare", []Track{
			audio(1, "eng", "A_AC3", 6, 0, false, ""),
			audio(2, "eng", "A_AAC", 2, 128_000, false, "")}, "en", 2, false, ""},
		{"same codec: fewer channels, then default", []Track{
			audio(1, "eng", "A_AAC", 6, 0, false, ""),
			audio(2, "eng", "A_AAC", 2, 0, false, ""),
			audio(3, "eng", "A_AAC", 2, 0, true, "")}, "en", 3, false, ""},
		{"pt-BR subtitle matches por", []Track{audio(1, "por", "A_AC3", 6, 0, true, "")}, "pt-BR", 1, false, ""},
		// A small track beside the only default, a surround one.
		{"an unmarked AC-3 2.0 is not taken for the film", []Track{video,
			audio(1, "eng", "A_DTS", 6, 0, true, ""),
			audio(2, "eng", "A_AC3", 2, 0, false, "")}, "en", 1, false, ""},
		{"nor by its stated bitrate, nor a mono one with no channels stated", []Track{
			audio(1, "eng", "A_EAC3", 8, 1_536_000, true, ""),
			audio(2, "eng", "A_AC3", 2, 192_000, false, ""),
			audio(3, "eng", "A_AAC", 0, 96_000, false, "")}, "en", 1, false, ""},
		{"the small surround copy, not the stereo track", []Track{
			audio(1, "eng", "A_DTS/LOSSLESS", 6, 4_000_000, true, ""),
			audio(2, "eng", "A_AC3", 6, 448_000, false, ""),
			audio(3, "eng", "A_AC3", 2, 224_000, false, "Stereo")}, "en", 2, false, ""},
		{"two defaults say nothing: the smallest", []Track{
			audio(1, "eng", "A_DTS", 6, 0, true, ""),
			audio(2, "eng", "A_AC3", 2, 0, true, "")}, "en", 2, false, ""},
		{"no default says nothing: the smallest", []Track{
			audio(1, "eng", "A_DTS", 6, 0, false, ""),
			audio(2, "eng", "A_AC3", 2, 0, false, "")}, "en", 2, false, ""},
		{"a stereo default is the film, a smaller one may not be", []Track{
			audio(1, "eng", "A_FLAC", 2, 0, true, ""),
			audio(2, "eng", "A_AAC", 2, 0, false, "")}, "en", 1, false, ""},
		{"a mono default too, also beside a surround one", []Track{
			audio(1, "eng", "A_FLAC", 1, 900_000, true, ""),
			audio(2, "eng", "A_AAC", 2, 128_000, false, ""),
			audio(3, "eng", "A_AC3", 6, 448_000, false, "")}, "en", 1, false, ""},
		{"untagged ones: the default, as before", []Track{
			audio(1, "und", "A_DTS", 6, 0, false, ""),
			audio(2, "und", "A_AC3", 2, 0, true, "")}, "en", 2, true, ""},
		{"untagged ones with no default: the first, as before", []Track{
			audio(1, "und", "A_AC3", 2, 0, false, ""),
			audio(2, "und", "A_DTS", 6, 0, false, "")}, "en", 1, true, ""},
		{"a default in another language doesn't count", []Track{
			audio(1, "ita", "A_AC3", 6, 0, true, ""),
			audio(2, "eng", "A_DTS", 6, 0, false, ""),
			audio(3, "eng", "A_AAC", 2, 0, false, "")}, "en", 3, false, ""},
		// Misspelled, or a score, in real files.
		{"Comentary, Commetary and an isolated score", []Track{
			audio(1, "eng", "A_AC3", 2, 0, false, "Comentary by  Director: Jane Doe"),
			audio(2, "eng", "A_AC3", 2, 0, false, "Commetary By John Doe"),
			audio(3, "eng", "A_AC3", 6, 0, false, "Isolated Score (Compatibility Track)"),
			audio(4, "eng", "A_DTS", 6, 0, false, "")}, "en", 4, false, ""},
		// Commentary and description by flag, and by name in other languages.
		{"commentary flag", []Track{
			func() Track { t := audio(1, "eng", "A_AAC", 2, 0, true, "Director"); t.Commentary = true; return t }(),
			audio(2, "eng", "A_DTS", 6, 0, false, "")}, "en", 2, false, ""},
		{"visually impaired flag", []Track{
			func() Track { t := audio(1, "eng", "A_AAC", 2, 0, true, ""); t.Described = true; return t }(),
			audio(2, "eng", "A_AC3", 6, 0, false, "")}, "en", 2, false, ""},
		{"Kommentar and audio description by name", []Track{
			audio(1, "ger", "A_AAC", 2, 0, true, "Kommentar des Regisseurs"),
			audio(2, "ger", "A_AAC", 2, 0, false, "Audiodeskription"),
			audio(3, "ger", "A_AC3", 6, 0, false, "Deutsch DD 5.1")}, "de", 3, false, ""},
		// Untagged tracks, and disabled ones.
		{"untagged when no track matches", []Track{
			audio(1, "und", "A_AC3", 6, 0, false, ""),
			audio(2, "", "A_AAC", 2, 0, true, "")}, "en", 2, true, ""},
		{"a tagged match beats an untagged track", []Track{
			audio(1, "und", "A_AAC", 2, 0, true, ""),
			audio(2, "eng", "A_DTS", 6, 0, false, "")}, "en", 2, false, ""},
		{"disabled track is never picked", []Track{
			func() Track { t := audio(1, "eng", "A_AAC", 2, 0, true, ""); t.Enabled = false; return t }(),
			audio(2, "eng", "A_DTS", 6, 0, false, "")}, "en", 2, false, ""},
		// Skips.
		{"only other languages", []Track{
			audio(1, "spa", "A_EAC3", 6, 0, true, ""),
			audio(2, "fre", "A_AC3", 6, 0, false, "")}, "en", 0, false, "the subtitle is en, the audio is spa, fre"},
		{"only a commentary in the language", []Track{
			audio(1, "spa", "A_EAC3", 6, 0, true, ""),
			audio(2, "eng", "A_AAC", 2, 0, false, "Commentary")}, "en", 0, false, "eng (commentary or description)"},
		// A tag that is set but not known names some language, just not one
		// this reader knows: never taken for an unrelated subtitle.
		{"an unknown tag is not untagged", []Track{audio(1, "xyz", "A_AAC", 2, 0, true, "")}, "en", 0, false, "the audio is xyz"},
		{"an ISO 639-3 tag of a known language matches", []Track{audio(1, "cmn", "A_AAC", 2, 0, true, "")}, "zh", 1, false, ""},
		{"und with a script is untagged", []Track{audio(1, "und-Latn", "A_AAC", 2, 0, true, "")}, "en", 1, true, ""},
		{"untagged beats an unknown tag", []Track{
			audio(1, "tlh", "A_AAC", 2, 0, true, ""),
			audio(2, "mis", "A_AAC", 2, 0, false, "")}, "en", 2, true, ""},
		{"untagged commentary is not dialogue", []Track{audio(1, "und", "A_AAC", 2, 0, true, "Commentary")}, "en", 0, false, "commentary"},
		{"no audio", []Track{video}, "en", 0, false, "no audio track"},
		{"unknown subtitle language", []Track{audio(1, "eng", "A_AAC", 2, 0, true, "")}, "xx", 0, false, "Whisper doesn't have the subtitle's language"},
	}
	for _, c := range cases {
		got, err := PickAudio(c.tracks, c.sub)
		if c.err != "" {
			if !errors.Is(err, ErrNoTrack) || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: %+v, %v; want ErrNoTrack naming %q", c.name, got, err, c.err)
			}
			continue
		}
		if err != nil || got.Track.Number != c.want || got.Untagged != c.untagged {
			t.Errorf("%s: track %d untagged %t, %v; want track %d untagged %t", c.name, got.Track.Number, got.Untagged, err, c.want, c.untagged)
		}
	}
}

// PickForWriting takes a track with a centre channel over a mono or stereo one,
// which PickAudio, for a sync check, doesn't.
func TestPickForWriting(t *testing.T) {
	stereo := audio(1, "eng", "A_AAC", 2, 128_000, true, "")
	flag := func(t Track, f func(*Track)) Track { f(&t); return t }
	for _, c := range []struct {
		name        string
		tracks      []Track
		sub         string
		want, check uint64 // for writing, and PickAudio's
		untagged    bool
	}{
		{"both kinds", []Track{stereo, audio(2, "eng", "A_AC3", 6, 640_000, false, "")}, "en", 2, 1, false},
		{"both kinds, no default", []Track{audio(1, "eng", "A_AC3", 6, 384_000, false, ""), audio(2, "eng", "A_AAC", 2, 156_000, false, "")}, "en", 1, 2, false},
		{"a mono one with no channels stated", []Track{audio(1, "eng", "A_AAC", 0, 0, true, ""), audio(2, "eng", "A_AC3", 6, 0, false, "")}, "en", 2, 1, false},
		{"a surround default is taken for both", []Track{audio(1, "eng", "A_EAC3", 6, 640_000, true, ""), audio(2, "eng", "A_AAC", 2, 128_000, false, "")}, "en", 1, 1, false},
		{"only stereo", []Track{stereo, audio(2, "eng", "A_AC3", 2, 192_000, false, "")}, "en", 1, 1, false},
		{"only surround", []Track{audio(1, "eng", "A_DTS", 6, 1_509_000, true, "")}, "en", 1, 1, false},
		{"the smallest of several with a centre", []Track{stereo, audio(2, "eng", "A_EAC3", 8, 1_536_000, false, ""), audio(3, "eng", "A_AC3", 6, 448_000, false, "")}, "en", 3, 1, false},
		{"four channels may have no centre", []Track{stereo, audio(2, "eng", "A_AC3", 4, 448_000, false, "")}, "en", 1, 1, false},
		// Its size.
		{"lossless", []Track{stereo, audio(2, "eng", "A_TRUEHD", 8, 2_000_000, false, ""), audio(3, "eng", "A_FLAC", 6, 1_800_000, false, ""),
			audio(4, "eng", "A_DTS/LOSSLESS", 6, 0, false, ""), audio(5, "eng", "A_PCM/INT/LIT", 6, 0, false, "")}, "en", 1, 1, false},
		{"a lossy one beside a lossless one", []Track{stereo, audio(2, "eng", "A_TRUEHD", 8, 4_000_000, false, ""), audio(3, "eng", "A_AC3", 6, 640_000, false, "")}, "en", 3, 1, false},
		{"as large as may be", []Track{stereo, audio(2, "eng", "A_AAC", 8, centreMaxBPS, false, "")}, "en", 2, 1, false},
		{"too large", []Track{stereo, audio(2, "eng", "A_AAC", 8, centreMaxBPS+1, false, "")}, "en", 1, 1, false},
		{"DTS", []Track{stereo, audio(2, "eng", "A_DTS", 6, 1_508_000, false, "")}, "en", 2, 1, false},
		{"E-AC-3 of a size nobody states", []Track{stereo, audio(2, "eng", "A_EAC3", 6, 0, false, "")}, "en", 1, 1, false},
		{"DTS that may be lossless inside", []Track{stereo, audio(2, "eng", "A_DTS", 6, 0, false, "")}, "en", 1, 1, false},
		// What it carries.
		{"a commentary by name", []Track{stereo, audio(2, "eng", "A_AC3", 6, 448_000, false, "Commentary")}, "en", 1, 1, false},
		{"by flag", []Track{stereo, flag(audio(2, "eng", "A_AC3", 6, 448_000, false, ""), func(t *Track) { t.Commentary = true })}, "en", 1, 1, false},
		{"audio description", []Track{stereo, flag(audio(2, "eng", "A_AC3", 6, 448_000, false, ""), func(t *Track) { t.Described = true })}, "en", 1, 1, false},
		{"disabled", []Track{stereo, flag(audio(2, "eng", "A_AC3", 6, 448_000, false, ""), func(t *Track) { t.Enabled = false })}, "en", 1, 1, false},
		{"another language", []Track{stereo, audio(2, "fre", "A_AC3", 6, 448_000, false, "")}, "en", 1, 1, false},
		{"the same language from another country", []Track{audio(1, "es-ES", "A_AAC", 2, 128_000, true, ""), audio(2, "es-419", "A_AC3", 6, 448_000, false, "")}, "es", 1, 1, false},
		// Untagged ones are offered by what a check heard in that very track.
		{"untagged ones", []Track{audio(1, "", "A_AAC", 2, 0, true, ""), audio(2, "", "A_AC3", 6, 0, false, "")}, "en", 1, 1, true},
		{"an untagged one beside a tagged one", []Track{stereo, audio(2, "und", "A_AC3", 6, 448_000, false, "")}, "en", 1, 1, false},
	} {
		got, err := PickForWriting(c.tracks, c.sub)
		check, _ := PickAudio(c.tracks, c.sub)
		if err != nil || got.Track.Number != c.want || got.Untagged != c.untagged || check.Track.Number != c.check {
			t.Errorf("%s: track %d untagged %t for writing (%v), %d for a check; want %d, %t and %d",
				c.name, got.Track.Number, got.Untagged, err, check.Track.Number, c.want, c.untagged, c.check)
		}
	}
	if _, err := PickForWriting([]Track{stereo}, "fr"); !errors.Is(err, ErrNoTrack) {
		t.Errorf("no track in the language: %v", err)
	}
}

func TestUntaggedDialogue(t *testing.T) {
	a := func(n uint64, lang string) Track { return Track{Number: n, Audio: true, Enabled: true, Language: lang} }
	def := a(5, "")
	def.Default = true
	com := a(6, "und")
	com.Commentary = true
	ad := a(7, "und")
	ad.Name = "Audio Description"
	off := a(8, "und")
	off.Enabled = false
	tracks := []Track{a(1, "eng"), a(2, "und"), a(3, "zxx"), com, def, ad, off, a(9, "mul"), a(10, "xyz")} // xyz: set, just not known
	var got []uint64
	for _, t := range UntaggedDialogue(tracks) {
		got = append(got, t.Number)
	}
	if fmt.Sprint(got) != "[5 2 3 9]" {
		t.Errorf("untagged dialogue %v, want the default first, then 2, 3 and 9", got)
	}
	if !TaggedDialogueLanguage(tracks, "en") || TaggedDialogueLanguage(tracks, "fr") || TaggedDialogueLanguage(tracks, "") {
		t.Error("TaggedDialogueLanguage")
	}
	com.Language = "fre"
	if TaggedDialogueLanguage([]Track{com}, "fr") {
		t.Error("a commentary counted as dialogue")
	}
}

// PickVoice prefers the title's own language, then the default track's, and
// takes the smallest track there.
func TestPickVoice(t *testing.T) {
	jpnBig, jpn := audio(1, "jpn", "A_DTS", 6, 0, false, ""), audio(2, "ja", "A_AAC", 2, 0, false, "")
	ger, spa := audio(3, "ger", "A_AC3", 6, 0, true, ""), audio(4, "spa", "A_AAC", 2, 0, false, "")
	odd, oddDefault := audio(5, "qaa", "A_AAC", 2, 0, false, ""), audio(6, "qab", "A_AAC", 2, 0, true, "")
	talk := audio(7, "jpn", "A_AAC", 2, 0, true, "Commentary")
	for _, c := range []struct {
		name   string
		tracks []Track
		made   string
		want   uint64
		lang   string
	}{
		{"the original's", []Track{ger, jpnBig, jpn}, "ja", 2, "ja"},
		{"the original isn't there", []Track{spa, ger}, "ja", 3, "de"},
		{"no original known", []Track{spa, ger, jpn}, "", 3, "de"},
		{"no default", []Track{spa, jpn}, "", 4, "es"},
		{"never a commentary", []Track{talk, spa}, "ja", 4, "es"},
		{"a known tag before an unknown one", []Track{oddDefault, spa}, "", 4, "es"},
		{"only unknown tags", []Track{odd, oddDefault}, "ja", 6, ""},
		{"only a commentary", []Track{talk}, "ja", 0, ""},
	} {
		got, lang, ok := PickVoice(c.tracks, c.made)
		if got.Number != c.want || lang != c.lang || ok != (c.want != 0) {
			t.Errorf("%s: track %d told %q (%t), want %d told %q", c.name, got.Number, lang, ok, c.want, c.lang)
		}
	}
}
