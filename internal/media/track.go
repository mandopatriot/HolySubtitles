package media

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// languages maps ISO 639-1 codes to their ISO 639-2 bibliographic and
// terminology codes. It is HolyArrs's own table (internal/subtitles/lang.go,
// AGPL-3.0), so a track's language is read as HolyArrs reads a subtitle's.
var languages = [][3]string{
	{"af", "afr", "afr"}, {"ar", "ara", "ara"}, {"bg", "bul", "bul"}, {"bn", "ben", "ben"}, {"bs", "bos", "bos"},
	{"ca", "cat", "cat"}, {"cs", "cze", "ces"}, {"cy", "wel", "cym"}, {"da", "dan", "dan"}, {"de", "ger", "deu"},
	{"el", "gre", "ell"}, {"en", "eng", "eng"}, {"eo", "epo", "epo"}, {"es", "spa", "spa"}, {"et", "est", "est"},
	{"eu", "baq", "eus"}, {"fa", "per", "fas"}, {"fi", "fin", "fin"}, {"fr", "fre", "fra"}, {"ga", "gle", "gle"},
	{"gl", "glg", "glg"}, {"he", "heb", "heb"}, {"hi", "hin", "hin"}, {"hr", "hrv", "hrv"}, {"hu", "hun", "hun"},
	{"hy", "arm", "hye"}, {"id", "ind", "ind"}, {"is", "ice", "isl"}, {"it", "ita", "ita"}, {"ja", "jpn", "jpn"},
	{"ka", "geo", "kat"}, {"kk", "kaz", "kaz"}, {"km", "khm", "khm"}, {"kn", "kan", "kan"}, {"ko", "kor", "kor"}, {"ku", "kur", "kur"},
	{"lt", "lit", "lit"}, {"lv", "lav", "lav"}, {"mk", "mac", "mkd"}, {"ml", "mal", "mal"}, {"mn", "mon", "mon"},
	{"mr", "mar", "mar"},
	{"ms", "may", "msa"}, {"my", "bur", "mya"}, {"nb", "nob", "nob"}, {"ne", "nep", "nep"}, {"nl", "dut", "nld"},
	{"nn", "nno", "nno"}, {"no", "nor", "nor"}, {"pa", "pan", "pan"}, {"pl", "pol", "pol"}, {"pt", "por", "por"},
	{"pt", "pob", "pob"}, {"ro", "rum", "ron"}, {"ru", "rus", "rus"}, {"si", "sin", "sin"}, {"sk", "slo", "slk"},
	{"sl", "slv", "slv"}, {"sq", "alb", "sqi"}, {"sr", "srp", "srp"}, {"sv", "swe", "swe"}, {"sw", "swa", "swa"},
	{"ta", "tam", "tam"}, {"te", "tel", "tel"}, {"th", "tha", "tha"}, {"tl", "tgl", "tgl"}, {"tr", "tur", "tur"},
	{"uk", "ukr", "ukr"}, {"ur", "urd", "urd"}, {"uz", "uzb", "uzb"}, {"vi", "vie", "vie"}, {"zh", "chi", "zho"},
	{"zh", "chs", "chs"}, {"zh", "cht", "cht"}, {"zh", "yue", "yue"},
}

// whisperOnly are the languages Whisper has and HolyArrs's table lacks. Its
// code for Javanese is jw.
var whisperOnly = [][3]string{
	{"am", "amh", "amh"}, {"as", "asm", "asm"}, {"az", "aze", "aze"}, {"ba", "bak", "bak"}, {"be", "bel", "bel"},
	{"bo", "tib", "bod"}, {"br", "bre", "bre"}, {"fo", "fao", "fao"}, {"gu", "guj", "guj"}, {"ha", "hau", "hau"},
	{"haw", "haw", "haw"}, {"ht", "hat", "hat"}, {"jw", "jav", "jv"}, {"la", "lat", "lat"}, {"lb", "ltz", "ltz"},
	{"ln", "lin", "lin"}, {"lo", "lao", "lao"}, {"mg", "mlg", "mlg"}, {"mi", "mao", "mri"}, {"mt", "mlt", "mlt"},
	{"oc", "oci", "oci"}, {"ps", "pus", "pus"}, {"sa", "san", "san"}, {"sd", "snd", "snd"}, {"sn", "sna", "sna"},
	{"so", "som", "som"}, {"su", "sun", "sun"}, {"tg", "tgk", "tgk"}, {"tk", "tuk", "tuk"}, {"tt", "tat", "tat"},
	{"yi", "yid", "yid"}, {"yo", "yor", "yor"},
}

var baseOfCode = func() map[string]string {
	m := map[string]string{}
	for _, l := range slices.Concat(languages, whisperOnly) {
		m[l[0]], m[l[1]], m[l[2]] = l[0], l[0], l[0]
	}
	m["iw"], m["in"] = "he", "id" // old codes
	// ISO 639-3 codes a track may carry for a language of the table (the
	// usual member of a macrolanguage), which HolyArrs's table has no need
	// of for subtitles.
	for code, base := range map[string]string{
		"cmn": "zh", "fil": "tl", "arb": "ar", "pes": "fa", "zsm": "ms", "ekk": "et", "lvs": "lv",
		"khk": "mn", "npi": "ne", "swh": "sw", "uzn": "uz", "kmr": "ku", "ckb": "ku", "als": "sq",
	} {
		m[code] = base
	}
	// A track is sent, and an answer read, under Whisper's own codes. Its
	// Norwegian is no, which is Bokmål too (nn it has apart). Irish, Kurdish and
	// Esperanto it doesn't have: a server refuses those codes or guesses
	// another language, so they are read as unknown.
	for code, base := range m {
		switch base {
		case "nb":
			m[code] = "no"
		case "ga", "ku", "eo":
			delete(m, code)
		}
	}
	return m
}()

// BaseLanguage reads a language code (en, eng, pt-BR, es-419, zh-Hant, nob)
// as the two-letter one Whisper has for it: en, en, pt, es, zh, no. It returns
// "" for codes that are unknown or in no language Whisper has, and for und,
// zxx, mul and mis, which name no language.
func BaseLanguage(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if b, ok := baseOfCode[code]; ok {
		return b
	}
	if i := strings.IndexAny(code, "-_"); i > 0 {
		return baseOfCode[code[:i]]
	}
	return ""
}

// notDialogue are words in a track name that mark something other than the
// film's dialogue: commentaries, audio description and an isolated score. A
// track whose lowercased name contains one is left out. Words are lowercase,
// in NFC, with an unaccented spelling beside an accented one; one already
// inside another word here is not repeated (description covers French
// audiodescription, comment covers commentaire and commenti). A new word needs
// a place where it names an audio track (a file, a disc, a streaming service),
// and must fit no track with dialogue: Hungarian narráció alone can be a spoken
// translation, Korean 해설 any narration, Croatian opis is in philanthropist.
// HolyWhisper's _NOT_DIALOGUE (modules/core/utils_helpers.py) has the words
// for speech too.
var notDialogue = []string{
	// English, and the words the list started with. coment and commet are
	// misspellings seen in real files; coment also covers comentario.
	"comment", "coment", "commet", "kommentar", "description", "descriptive", "described", "audiodeskription",
	"visually impaired", "isolated score", "isolated music", "isolated m&e", "audiobook",
	// Spanish and Catalan (descripció is in descripción too), Italian,
	// Portuguese, Romanian
	"descripció", "descripcio", "descrizione", "descrição", "descricao", "descriere",
	// Dutch, German
	"descriptie", "hörfilm",
	// An isolated score in German, French, Italian, Spanish, Portuguese
	"isoliert", "isolée", "isolee", "isolata", "aislada", "isolada",
	// Norwegian, Danish (synstolkning, synstolket, synstolking); Swedish; Finnish
	"synstolk", "syntolk", "kuvailutulk", "kommentti",
	// Polish, Czech, Slovak, Croatian, Serbian, Slovenian
	"koment", "deskrypc", "audiopopis", "zvukový popis", "zvukovy popis", "zvučni opis", "zvucni opis",
	// Hungarian, Greek, Turkish
	"kommentár", "audionarráci", "audionarraci", "περιγραφ", "betimleme",
	// Russian, Ukrainian
	"коммент", "комент", "дескрипц", "аудіоопис",
	// Hebrew, Arabic, Hindi
	"תיאור קולי", "الوصف الصوتي", "ऑडियो जानकारी",
	// Indonesian, Malay, Vietnamese, Thai
	"deskripsi", "perihalan", "mô tả âm thanh", "mo ta am thanh", "บรรยายภาพ",
	// Japanese
	"コメンタリー", "音声解説", "音声ガイド",
	// Korean
	"코멘터리", "음성해설", "음성 설명", "화면 해설", "화면해설",
	// Chinese
	"评论", "評論", "导评", "音频描述", "口述影像",
}

// Dialogue reports whether t is an audio track carrying the film's own
// dialogue: enabled, and no commentary or audio description.
func (t Track) Dialogue() bool { return t.Audio && t.Enabled && t.isDialogue() }

// UntaggedDialogue lists the dialogue tracks (Dialogue) whose language tag
// names no language (empty, und, zxx, mul or mis), the default one first,
// then in file order. A tag that is set but not recognised is not untagged.
// Commentary and audio description are never among them.
func UntaggedDialogue(tracks []Track) []Track {
	var out []Track
	for _, t := range tracks {
		if !untaggedTag(t.Language) {
			continue
		}
		if t.Dialogue() {
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Default && !out[j].Default })
	return out
}

// untaggedTag says whether a track's language tag names no language: empty,
// und, zxx, mul or mis. A tag that is set but not recognised (BaseLanguage
// gives "" for it too) is not untagged.
func untaggedTag(lang string) bool {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(lang, "-_"); i > 0 {
		lang = lang[:i] // und-Latn, a BCP 47 tag with a script but no language
	}
	switch lang {
	case "", "und", "zxx", "mul", "mis":
		return true
	}
	return false
}

// DialogueLanguages are the base languages of the tracks that carry
// dialogue, in file order, each once; a track without a known language is
// left out.
func DialogueLanguages(tracks []Track) []string {
	var out []string
	for _, t := range tracks {
		b := BaseLanguage(t.Language)
		if t.Dialogue() && b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// PickVoice picks a dialogue track to hear when somebody speaks, for a
// subtitle in a language the video has no audio in: one in the language made,
// the title's own, else the default one's, else the first. As PickAudio does
// it takes the smallest in that language. lang is what to tell Whisper, "" for
// a tag nobody knows. ok is false without a dialogue track.
func PickVoice(tracks []Track, made string) (t Track, lang string, ok bool) {
	langs := DialogueLanguages(tracks)
	if lang = BaseLanguage(made); !slices.Contains(langs, lang) {
		lang = ""
		for _, t := range tracks {
			if b := BaseLanguage(t.Language); t.Dialogue() && b != "" && (lang == "" || t.Default) {
				lang = b
				if t.Default {
					break
				}
			}
		}
	}
	if lang != "" {
		ch, err := PickAudio(tracks, lang)
		return ch.Track, lang, err == nil
	}
	for _, x := range tracks {
		if x.Dialogue() && (!ok || x.Default && !t.Default) {
			t, ok = x, true
		}
	}
	return t, "", ok
}

// TaggedDialogueLanguage says whether a dialogue track tagged with lang's
// base language is in tracks.
func TaggedDialogueLanguage(tracks []Track, lang string) bool {
	want := BaseLanguage(lang)
	for _, t := range tracks {
		if want != "" && t.Dialogue() && BaseLanguage(t.Language) == want {
			return true
		}
	}
	return false
}

// isDialogue reports whether a track carries the film's own dialogue.
func (t Track) isDialogue() bool {
	if t.Commentary || t.Described {
		return false
	}
	n := strings.ToLower(t.Name)
	for _, w := range notDialogue {
		if strings.Contains(n, w) {
			return false
		}
	}
	// AD is audio description, in capitals and as a word of its own: "French
	// (France) AD", not "Ad Verrano". So is DVS (Descriptive Video Service),
	// which discs name the track after: "English DVS".
	return !slices.ContainsFunc(strings.FieldsFunc(t.Name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), func(w string) bool {
		return w == "AD" || w == "DVS"
	})
}

// codecRank orders codecs by their usual bitrate, smallest first, for
// tracks whose bitrate the file does not state.
func codecRank(id string) int {
	switch {
	case strings.HasPrefix(id, "A_OPUS"), strings.HasPrefix(id, "A_VORBIS"):
		return 1
	case strings.HasPrefix(id, "A_AAC"), strings.HasPrefix(id, "A_MPEG"):
		return 2
	case id == "A_AC3":
		return 3
	case id == "A_EAC3":
		return 4
	case id == "A_DTS" || id == "A_DTS/EXPRESS":
		return 5
	case strings.HasPrefix(id, "A_FLAC"), strings.HasPrefix(id, "A_ALAC"):
		return 6
	case strings.HasPrefix(id, "A_TRUEHD"), strings.HasPrefix(id, "A_MLP"), strings.HasPrefix(id, "A_DTS"):
		return 7
	case strings.HasPrefix(id, "A_PCM"):
		return 8
	}
	return 9
}

// ErrNoTrack means no audio track carries dialogue in the subtitle's
// language, or could (an untagged track).
var ErrNoTrack = errors.New("no audio track in the subtitle's language")

// Choice is the audio track picked for a subtitle.
type Choice struct {
	Track Track
	// Untagged is true when no track was tagged with the subtitle's language
	// and an untagged one was taken: Whisper's detected language decides.
	Untagged bool
}

// withoutExtras leaves out the mono and stereo tracks (0 channels is none
// stated, which means mono) other than the only default track. Such a track
// is often a commentary that neither its flag nor its name gives away.
// Surround ones stay beside a surround default, such as a small copy of a
// lossless track; a mono or stereo default is small enough itself.
func withoutExtras(tracks []Track) []Track {
	def := -1
	for i, t := range tracks {
		if t.Default && def >= 0 {
			return tracks
		}
		if t.Default {
			def = i
		}
	}
	if def < 0 {
		return tracks
	}
	if tracks[def].Channels <= 2 {
		return tracks[def : def+1]
	}
	return slices.DeleteFunc(slices.Clone(tracks), func(t Track) bool { return t.Channels <= 2 })
}

// PickAudio picks the audio track to compare a subtitle in subLang with:
//   - enabled audio tracks carrying dialogue (no commentary or audio
//     description) whose language has subLang's base (pt-BR matches por),
//     without the mono and stereo ones beside the only default
//     (withoutExtras);
//     of those, the smallest: by stated bitrate when every one states it,
//     else by codec, then fewer channels; default first, then file order;
//   - else such an untagged track (empty, und, zxx, mul or mis; a tag that
//     is set but not recognised is not untagged), the default one first;
//   - else ErrNoTrack, naming the languages the file has.
func PickAudio(tracks []Track, subLang string) (Choice, error) {
	want := BaseLanguage(subLang)
	if want == "" {
		return Choice{}, fmt.Errorf("%w: Whisper doesn't have the subtitle's language, %q", ErrNoTrack, subLang)
	}
	var match, untagged []Track
	var have []string
	for _, t := range tracks {
		if !t.Audio || !t.Enabled {
			continue
		}
		label := t.Language
		if !t.isDialogue() {
			label += " (commentary or description)"
		}
		have = append(have, label)
		if !t.isDialogue() {
			continue
		}
		switch {
		case BaseLanguage(t.Language) == want:
			match = append(match, t)
		case untaggedTag(t.Language):
			untagged = append(untagged, t)
		}
	}
	if match = withoutExtras(match); len(match) > 0 {
		allBPS := true
		for _, t := range match {
			allBPS = allBPS && t.BPS > 0
		}
		sort.SliceStable(match, func(i, j int) bool {
			a, b := match[i], match[j]
			if allBPS && a.BPS != b.BPS {
				return a.BPS < b.BPS
			}
			if !allBPS {
				if ra, rb := codecRank(a.CodecID), codecRank(b.CodecID); ra != rb {
					return ra < rb
				}
				if a.Channels != b.Channels {
					return a.Channels < b.Channels
				}
			}
			return a.Default && !b.Default
		})
		return Choice{Track: match[0]}, nil
	}
	if len(untagged) > 0 {
		sort.SliceStable(untagged, func(i, j int) bool { return untagged[i].Default && !untagged[j].Default })
		return Choice{Track: untagged[0], Untagged: true}, nil
	}
	if len(have) == 0 {
		return Choice{}, fmt.Errorf("%w: the file has no audio track", ErrNoTrack)
	}
	return Choice{}, fmt.Errorf("%w: the subtitle is %s, the audio is %s", ErrNoTrack, subLang, strings.Join(have, ", "))
}

// centreMaxBPS is the most a track with a centre channel may run at to be
// preferred for writing: a piece of it, 120 s, is then at most 32 MiB, half of
// what one upload may hold.
const centreMaxBPS = 32 << 20 * 8 / 120

// smallCentre reports whether t has a centre channel and is small enough to
// be sent for it. A track of 5 channels or more counts, as one of 3 or 4 may
// have none, and only a lossy one. E-AC-3 and DTS can be larger than that, and
// DTS lossless inside, so theirs has to be stated.
func (t Track) smallCentre() bool {
	rank := codecRank(t.CodecID)
	return t.Channels >= 5 && t.BPS <= centreMaxBPS && (rank < 4 || rank <= 5 && t.BPS > 0)
}

// PickForWriting picks the audio track to write a subtitle in lang from: the
// one PickAudio picks, but where that is mono or stereo, the smallest with a
// centre channel (smallCentre) and the same language tag. Films have their
// dialogue in the centre. It is for a server that reads only that channel of
// such a track.
func PickForWriting(tracks []Track, lang string) (Choice, error) {
	ch, err := PickAudio(tracks, lang)
	if err != nil || ch.Untagged || ch.Track.Channels > 2 {
		return ch, err
	}
	var centre []Track
	for _, t := range tracks {
		if t.Dialogue() && strings.EqualFold(t.Language, ch.Track.Language) && t.smallCentre() {
			centre = append(centre, t)
		}
	}
	if len(centre) == 0 {
		return ch, nil
	}
	return PickAudio(centre, lang)
}
