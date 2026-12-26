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
		// As streaming services name the track.
		"engelska – syntolkning", "franceză – descriere audio", "čeština – Zvukový popis", "Zvukovy popis",
		"Engleski – Zvučni opis", "Zvucni opis", "magyar – Audionarráció", "Audionarracio",
		"Αγγλικά - Ηχητική περιγραφή", "Türkçe - Sesli Betimleme", "Аудиодескрипция", "англійська — Аудіоопис",
		"אנגלית - תיאור קולי", "الإنجليزية - الوصف الصوتي", "हिंदी - ऑडियो जानकारी",
		"Bahasa Inggris - Deskripsi Audio", "Bahasa Inggeris - Perihalan Audio", "Tiếng Anh – Mô tả âm thanh",
		"Mo ta am thanh", "ไทย - เสียงบรรยายภาพ", "日本語 - 音声ガイド", "영어 - 화면 해설", "한국어-음성 설명",
		"英语 - 音频描述", "英語 - 口述影像",
		"French (France) AD", "AD 2.0", "English [AD]", "English DVS",
		// As discs and releases name it.
		"Audiodescripció", "Audiokommentár", "Audiókommentár", "バリアフリー日本語音声ガイド", "화면해설", "음성해설",
		"음성 코멘터리", "导演评论音轨", "導演評論音軌", "导评音轨", "Audiobook",
		// A score without the film's speech.
		"Isolated Score", "Isolated Music and Effects Track", "Isolated M&E Track", "Isolierte Musikspur",
		"Piste musicale isolée", "Piste musicale isolee", "Colonna sonora isolata", "Banda sonora aislada",
		"Trilha Sonora Isolada",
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
		"Director's Cut", "Ad Verrano", "Adam (AAC)", "MADE", "AD2 5.1", "Descendants of the Sun", "Commodore", "Kom en zie",
		"Compatibility Track", "Main Audio", "Original Dual Mono", "Original Mono Soundtrack", "Multiple languages",
		"1° Dublagem", "Inglês [original]", "Korea [Asli]", "Bahasa Inggeris", "engelska [originalspråk]",
		"angličtina [Originál]", "Engleski [Izvorni jezik]", "angol [Eredeti]", "Αγγλικά [Αρχική]",
		"İngilizce [Orijinal]", "англійська [Оригінальна]", "אנגלית [שפת מקור]", "الإنجليزية [أصلي]", "हिंदी",
		"Tiếng Anh [Gốc]", "อังกฤษ [ต้นฉบับ]", "英語 [オリジナル]", "영어 [원어]", "英语 [原始]", "国语", "粵語",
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
