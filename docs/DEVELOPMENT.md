# Development

## Layout

Besides the README, licence, security policy, `llms.txt` and `docs/`, the
root keeps only what HolyArrs's catalog reads or builds there:
`holyarrs-plugin.json`, `go.mod`, the icon and a small `main.go`, which the
catalog builds with `go build .`. The plugin itself is in
`internal/plugin`, and the Matroska and WebM reader in `internal/media`.

## Tests

Run them with `go test ./...`. CI also runs `go vet` and `go test -race`,
the latter in twelve parts side by side, CodeQL and govulncheck on every pull
request.

Some tests need real files or a real Whisper server and skip without their
environment, such as `WHISPER_SUBTITLES_LIB` (a test library, read only)
with `WHISPER_SUBTITLES_PROTECT` (a folder the tests must never write into)
and `WHISPER_SUBTITLES_ASR_URL`. The break sweep runs with
`WHISPER_SUBTITLES_SWEEP=1 go test -v -run TestBreakSweep ./internal/plugin`.

`internal/media/testdata/flags-*.mkv` hold 0.2 seconds of three audio tracks:
the film's own, an audio description and one for the hard of hearing, marked
only by their flags. ffmpeg made the first, and mkvmerge can make another
from it; the test reads every file with that name:

```
ffmpeg -f lavfi -i sine=440:d=0.2:r=48000 -map 0 -map 0 -map 0 \
  -fflags +bitexact -flags:a +bitexact \
  -c:a:0 ac3 -b:a:0 64k -c:a:1 aac -b:a:1 32k -c:a:2 flac \
  -metadata:s:a language=eng -disposition:a:0 default \
  -disposition:a:1 visual_impaired -disposition:a:2 hearing_impaired \
  internal/media/testdata/flags-ffmpeg.mkv
mkvmerge -o internal/media/testdata/flags-mkvmerge.mkv \
  --default-track-flag 0:1 --default-track-flag 1:0 --default-track-flag 2:0 \
  --visual-impaired-flag 1:1 --hearing-impaired-flag 2:1 \
  internal/media/testdata/flags-ffmpeg.mkv
```

`e2e/run.sh` runs the plugin in a real HolyArrs container with a stand-in
for the Whisper server. It checks that the plugin starts, that a saved
subtitle's check finds the shift the stand-in puts in, that **Check only**
sends nothing, and that the plugin still knows HolyArrs's refusal of a sync.
It writes no subtitle, turns none down and opens no page. It needs Docker and
ffmpeg, reaches no outside service, and runs weekly on GitHub.

The manifest test checks `holyarrs-plugin.json` field by field, and that
every setting is described in [SETTINGS.md](SETTINGS.md).
`TestWhatsNewMovesOn` fails when a new version keeps an older release's
`whats_new`.

How to propose a change: [CONTRIBUTING.md](../CONTRIBUTING.md).
