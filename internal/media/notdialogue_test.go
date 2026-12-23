package media

import (
	"strings"
	"testing"
	"unicode"
)

// Track names seen on commentary and audio-description tracks, by language,
// are not dialogue; ordinary track names are.
func TestNotDialogueNames(t *testing.T) {
	not := []string{
		"Commentary with the director", "Audio Description", "Descriptive Video Service", "Visually Impaired",
		"Commentaire du réalisateur", "Audiodescription", "Audio-description",
		"Audiodescripción", "Audiodescripcion", "Comentarios del director", "Audiodescrizione", "Commento del regista",
		"Commenti", "Audiodescrição", "Audiodescricao", "Comentário do realizador", "Audiodescriptie", "Commentaar",
		"Audiodeskription", "Hörfilmfassung", "Kommentar des Regisseurs", "Synstolkning", "Synstolket", "Synstolking",
		"Kuvailutulkkaus", "Ohjaajan kommentti", "Komentarz reżysera", "Audiodeskrypcja", "Komentář režiséra",
		"Audiopopis", "Komentár", "Komentar redatelja", "Комментарий режиссёра", "Тифлокомментарий", "Коментар режисера",
		"オーディオコメンタリー", "音声解説",
	}
	for _, n := range not {
		if (Track{Audio: true, Enabled: true, Name: n}).Dialogue() {
			t.Errorf("%q counts as dialogue", n)
		}
	}
	yes := []string{
		"", "English", "English 5.1", "Français", "Español Latino", "Español (España)", "Italiano", "Português",
		"Português (Brasil)", "Nederlands", "Deutsch DD 5.1", "Svenska", "Norsk", "Dansk", "Suomi", "Polski", "Čeština",
		"Slovenčina", "Hrvatski", "Русский", "Українська", "日本語", "Original", "Stereo", "Dolby Atmos", "DTS-HD MA 7.1",
		"Director's Cut", "Descendants of the Sun", "Commodore", "Kom en zie",
	}
	for _, n := range yes {
		if !(Track{Audio: true, Enabled: true, Name: n}).Dialogue() {
			t.Errorf("%q does not count as dialogue", n)
		}
	}
}

// The list is matched against lowercased names, so every word must be
// lowercase, and none may repeat or sit inside another word (which would
// make it unneeded).
func TestNotDialogueList(t *testing.T) {
	for i, w := range notDialogue {
		if w == "" || strings.ToLower(w) != w || strings.TrimSpace(w) != w {
			t.Errorf("%q is not a trimmed lowercase word", w)
		}
		for _, r := range w {
			if unicode.Is(unicode.Mn, r) {
				t.Errorf("%q has a combining mark; use the precomposed (NFC) letter", w)
			}
		}
		for j, o := range notDialogue {
			if i != j && strings.Contains(w, o) {
				t.Errorf("%q contains %q, so it is not needed", w, o)
			}
		}
	}
}
