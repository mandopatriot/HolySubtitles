package plugin

import (
	"slices"
	"strings"
	"unicode/utf8"

	"whisper-subtitles/internal/media"
)

// A subtitle and Whisper can write the same words with other letters, and
// then no word of theirs is equal. Both are read one way: accents by
// plainText, Serbian by the check itself.

// accented holds, for each combining accent, pairs of a letter and that
// letter with the accent, as one character. Whisper writes one character;
// some subtitles have the accent as its own after the letter, as Vietnamese
// ones typed with their tones apart do.
var accented = map[rune][]rune{
	0x0300: []rune("aàeèiìoòuùwẁyỳâầêềôồăằơờưừ"),                                   // grave
	0x0301: []rune("aácćeéiílĺnńoórŕsśuúwẃyýzźâấêếôốăắơớưứαάεέηήιίοόυύωώϊΐϋΰгѓкќ"), // acute
	0x0302: []rune("aâeêiîoôuûwŵyŷạậẹệọộ"),                                         // circumflex
	0x0303: []rune("aãeẽiĩnñoõuũyỹâẫêễôỗăẵơỡưữ"),                                   // tilde
	0x0306: []rune("aăgğạặийуў"),                                                   // breve
	0x0307: []rune("cċeėgġzż"),                                                     // dot above
	0x0308: []rune("aäeëiïoöuüwẅyÿιϊυϋеёії"),                                       // diaeresis
	0x0309: []rune("aảeẻiỉoỏuủyỷâẩêểôổăẳơởưử"),                                     // hook above
	0x030a: []rune("aåuů"),                                                         // ring
	0x030b: []rune("oőuű"),                                                         // double acute
	0x030c: []rune("cčdďeělľnňrřsštťzž"),                                           // caron
	0x031b: []rune("oơuưòờóớõỡùừúứũữọợỏởụựủử"),                                     // horn
	0x0323: []rune("aạeẹiịoọuụyỵâậêệôộăặơợưự"),                                     // dot below
	0x0326: []rune("sștț"),                                                         // comma below
	0x0327: []rune("cçgģkķlļnņrŗsştţ"),                                             // cedilla
	0x0328: []rune("aąeęiįuų"),                                                     // ogonek
}

// joinAccents makes a letter and the accents after it one character, in
// lower-case text. What it doesn't know stays as it is.
func joinAccents(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return accented[r] != nil }) {
		return s
	}
	var out []rune
next:
	for _, r := range s {
		if pairs := accented[r]; pairs != nil && len(out) > 0 {
			for i := 0; i < len(pairs); i += 2 {
				if pairs[i] == out[len(out)-1] {
					out[len(out)-1] = pairs[i+1]
					continue next
				}
			}
		}
		out = append(out, r)
	}
	return string(out)
}

// serbianLatin writes Serbian's Cyrillic letters as its Latin ones. Serbian is
// written in both, HolyArrs calls both sr, and Whisper answers in either.
var serbianLatin = func() *strings.Replacer {
	var pairs []string
	for _, p := range strings.Fields("аa бb вv гg дd ђđ еe жž зz иi јj кk лl љlj мm нn њnj оo пp рr сs тt ћć уu фf хh цc чč џdž шš") {
		r, n := utf8.DecodeRuneInString(p)
		pairs = append(pairs, string(r), p[n:], strings.ToUpper(string(r)), strings.ToUpper(p[n:]))
	}
	return strings.NewReplacer(pairs...)
}()

// latinCues is the lines of a subtitle in lang, Serbian ones in Latin letters.
func latinCues(cues []Cue, lang string) []Cue {
	if media.BaseLanguage(lang) != "sr" {
		return cues
	}
	for i := range cues {
		cues[i].Text = serbianLatin.Replace(cues[i].Text)
	}
	return cues
}

// spacedCues is the lines of a subtitle in lang without a translation into a
// language written without spaces (Chinese over the English line), when lang
// is written with them: nobody says it, and its many pairs of characters
// (tokenList) would hide the words that are said. A line that is nothing else
// stays, and so do all of them when the others hold few words of their own: a
// Chinese subtitle with names in it, marked as English, matches nothing.
func spacedCues(cues []Cue, lang string) []Cue {
	if unspacedLangs[media.BaseLanguage(lang)] {
		return cues
	}
	rest, lines, words := map[int]string{}, 0, 0
	for i, c := range cues {
		if !isUnspaced(c.Text) {
			continue
		}
		text := strings.Map(func(r rune) rune {
			if unspacedLetter(r) {
				return ' '
			}
			return r
		}, c.Text)
		if l := tokenList(text); len(l) > 0 {
			rest[i], lines, words = text, lines+1, words+len(l)
		}
	}
	if words < 2*lines {
		return cues
	}
	for i, text := range rest {
		cues[i].Text = strings.Join(strings.Fields(text), " ")
	}
	return cues
}

// latinHeard is what a window heard, Serbian in Latin letters.
func latinHeard(tr Transcript) Transcript {
	if media.BaseLanguage(tr.Language) != "sr" {
		return tr
	}
	tr.Segments = slices.Clone(tr.Segments)
	for i := range tr.Segments {
		s := &tr.Segments[i]
		s.Text, s.Words = serbianLatin.Replace(s.Text), slices.Clone(s.Words)
		for j := range s.Words {
			s.Words[j].Word = serbianLatin.Replace(s.Words[j].Word)
		}
	}
	return tr
}
