package plugin

import (
	"context"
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
// subtitle that can only be judged by what was heard. The error is HolyArrs
// failing for now; when it has no answer at all, as for a title that is gone,
// nothing is judged either.
func (k *checker) otherVersion(ctx context.Context, c Candidate, tracks []media.Track) (string, error) {
	t, err := k.ha.Title(ctx, c.TitleID)
	switch {
	case err != nil && (holyArrsFailing(err) || ctx.Err() != nil):
		return "", fmt.Errorf("asking HolyArrs which language the title was made in: %w", err)
	case err != nil:
		return "HolyArrs can't say which language the title was made in, so the subtitle may follow another version", nil
	}
	heard := media.BaseLanguage(c.Language)
	made := strings.ToLower(strings.TrimSpace(t.OriginalLanguage))
	if made == "xx" || made == "und" { // TMDB's "no language"
		made = ""
	}
	if made == "cn" { // TMDB's code for Cantonese
		made = "yue"
	}
	if b := media.BaseLanguage(made); b == heard {
		return "", nil
	} else if b != "" && made != "yue" {
		made = b
	}
	others := slices.DeleteFunc(media.DialogueLanguages(tracks), func(l string) bool { return l == heard })
	switch {
	case made != "" && slices.Contains(others, media.BaseLanguage(made)):
		return fmt.Sprintf("the title was made in %s and the video has that audio too, so the subtitle may follow that", languageName(made)), nil
	case made != "":
		return fmt.Sprintf("the title was made in %s, so the subtitle may follow that version", languageName(made)), nil
	case len(others) > 0:
		names := make([]string, len(others))
		for i, l := range others {
			names[i] = languageName(l)
		}
		return fmt.Sprintf("the video also has audio in %s, so the subtitle may follow that", strings.Join(names, ", ")), nil
	}
	return "", nil
}
