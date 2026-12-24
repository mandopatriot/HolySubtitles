# HolySubtitles

A [HolyArrs](https://github.com/HolyArrs/HolyArrs) plugin that writes
subtitles from a video's audio and lines up saved subtitles with the speech,
using your own Whisper server.
[HolyWhisper](https://github.com/mandopatriot/HolyWhisper) is the recommended
server. The plugin needs HolyArrs 1.3.23 or later.

It was called Whisper Subtitles before. HolyArrs keeps the plugin's old id, so
the address of its subtitle site is still `plugin://whisper-subtitles`, and
HolyArrs's History and log still say whisper-subtitles. It is a community plugin
by mandopatriot, not an official HolyArrs plugin.

## Screenshots

<p>
<a href="docs/images/dashboard.png"><img src="docs/images/dashboard.png" width="32%" alt="Status page overview: the Whisper server is up and idle, the queue is empty, no subtitle needs a refresh, and the recent syncs were left alone as already in sync or fixed by a shift or a frame-rate change"></a>
<a href="docs/images/sync-report.png"><img src="docs/images/sync-report.png" width="32%" alt="A sync report: fit score 99 of 100, a timeline of the heard windows, 93% of 89 measured lines within 0.3 s, and spots to check with their times and lines"></a>
<a href="docs/images/transcriptions-and-data.png"><img src="docs/images/transcriptions-and-data.png" width="32%" alt="Recent transcriptions, with a 412-line subtitle written in 6 minutes, and the data folder's size by kind"></a>
</p>

The status page, a sync report, and recent transcriptions with the data folder. Click one to see it full size.

## Highlights

- **Subtitles from the audio.** Offers one subtitle per wanted language
  spoken in the video. HolyArrs marks it *Written from the audio* and prefers any
  subtitle made by a person.
- **Sync.** Fixes a saved subtitle that is early, late, made for another
  frame rate, or made for another cut (with a different shift after a scene
  the cuts don't share; this needs word timings). Not yet for Japanese,
  Chinese, Thai, Lao, Khmer and Burmese, which put no spaces between words.
- **Careful.** When it isn't sure, it leaves the subtitle alone and logs why.
- **Spots subtitles that don't fit.** A saved subtitle that stops early,
  holds far too few lines, or matches under 10% of the speech (wrong
  language, film or episode) is reported, not synced. One HolyArrs fetched
  from a site that stops early or doesn't match can also be turned down, so
  HolyArrs looks for another (off by default); one only too sparse, or
  chosen by a person, is only reported. Forced subtitles and ones with too
  little speech aren't judged, and translations aren't judged for matching
  the speech.
- **Through HolyArrs only.** It never writes into your Library: a sync is
  HolyArrs's own Sync fix, so History shows it and it can be undone (from
  HolyArrs 1.3.27 on).
- **Your server.** Audio goes only to your Whisper server, one piece at a
  time.
- **Survives restarts.** Finished pieces and waiting syncs are kept, and a
  server that goes away is waited for.
- **Status page** on the plugin's card, and in the sidebar if you pin it
  (HolyArrs 1.4.1 and newer): the server, the queue, and recent
  syncs and subtitles; on HolyArrs 1.4.0 and newer, each sync has a
  report (a timeline of where the subtitle still is off, and the spots
  worth checking by eye), and each written subtitle one of its lowercase
  streams, lines run together and words held over silences.
- **Fit score.** Each sync report scores, out of 100, how well the
  subtitle fits the speech, and each written one how easily it reads, with
  how sure it is ([Fit score](docs/HOW-IT-WORKS.md#fit-score)). The
  status page lists the lowest under **Could do with a refresh**. With
  **Refresh subtitles that fit badly** on (off by default) and HolyArrs
  1.4.0 or newer, ones the plugin is sure score under 40 can be turned
  down so HolyArrs looks for another (a site's, made by a person) or
  written again (this plugin's own).
- **Check from the title.** On HolyArrs 1.4.0 and newer, a movie's or
  show's menu has **Check this title's subtitles**, which also shows the
  title's newest reports.

## Quick setup

1. Approve the Library folders that hold your movies and shows (read only).
   On Unraid user shares or mergerfs, mount each of those folders itself in
   HolyArrs's container (such as `/mnt/user/media/movies` to `/movies`) and
   choose that path, so the mover doesn't stop the plugin (HolyArrs 1.4.1
   and newer, while no plugin may write to another folder; see HolyArrs's
   [Folders and updates](https://github.com/HolyArrs/HolyArrs/blob/main/docs/run/plugins.md#folders-and-updates)).
2. Set **Whisper server address** (HolyWhisper recommended), such as
   `http://whisper.example.lan:9000`,
   and add the same name and port under **Also allow your own server**.
3. For subtitles from the audio, add a subtitle site of kind **Plugin** with
   the address `plugin://whisper-subtitles`. If you have one already, leave its
   name as it is: HolyArrs remembers the subtitles you turned down by that
   name, and they can come back when it changes.
4. For a first sync run, turn on **Check only**: it logs what it would
   change and changes nothing.
5. For the status page, approve **Can add pages and tools** when HolyArrs
   asks.

## Compatibility

| Server | Engine | Timing | Sync fixes offsets from |
| --- | --- | --- | --- |
| [HolyWhisper](https://github.com/mandopatriot/HolyWhisper) (recommended) | FASTER-WHISPER, INTEL-WHISPER, PARAKEET | Words | 0.3 s |
| [Whisper Pro ASR](https://github.com/ventura8/Whisper-Pro-ASR) | FASTER-WHISPER, INTEL-WHISPER, PARAKEET | Words; INTEL-WHISPER gives phrases unless `INTEL_WORD_TIMESTAMPS=true` | 0.3 s; 1 s on phrases |
| [whisper-asr-webservice](https://github.com/ahmetoner/whisper-asr-webservice) | `faster_whisper`, `whisperx`, `openai_whisper` (not tested) | Words | 0.3 s |
| [subgen](https://github.com/McCloudS/subgen) | `whispercpp`; `faster-whisper` (not tested) | Phrases (within 0.22 s of words on 7 subtitles) | 0.5 s |

HolyWhisper is made by the same author as this plugin.

With word timings, and with subgen, a subtitle that needs one shift (no
frame-rate change) and whose lines come up to 0.65 s before the speech is left alone: people's
subtitles often show a line a little before it is spoken. Lines late by
0.3 s or more (0.5 s with subgen) are fixed.

subgen sends no word times and no language confidence: after its first
language answer, untagged audio tracks aren't offered until the plugin
restarts (see [How it works](docs/HOW-IT-WORKS.md#subtitles-written-from-the-audio)).
Subtitles it writes often start early: its lines run back to back, so a
line after a pause starts in the silence before it. On one episode, 30% of
the lines it wrote started more than half a second early. Its timing for
sync is close enough to fix lines from 0.5 s late, when every piece the check
counts (speech in the subtitle's language) came from subgen.
Word timings sync more precisely and write better-timed subtitles. The
plugin corrects each engine's known lean in its word times; see
[How it works](docs/HOW-IT-WORKS.md#timing-words-or-phrases). MKV, MK3D and
WebM files are read; other containers are skipped.

## Settings you'll likely change

| Setting | Default | What it does |
| --- | --- | --- |
| Whisper server address | (empty) | Your Whisper server. Nothing runs until it's set. |
| Write subtitles from the audio | On | Turns the subtitle site on or off. |
| Line up saved subtitles | On | Turns sync on or off. |
| Check only | Off | Sync logs what it would change and changes nothing. |
| Check these titles | (empty) | Title ids to check once, by hand. |

All settings, with ranges and details: [docs/SETTINGS.md](docs/SETTINGS.md).

## More

- [How it works](docs/HOW-IT-WORKS.md): writing subtitles, sync, another
  cut, word and phrase timings, what is checked, an away server, checking a
  title from its menu, the status page.
- [Settings](docs/SETTINGS.md): every setting.
- [Troubleshooting](docs/TROUBLESHOOTING.md): log lines and what they mean.
- [Resources](docs/RESOURCES.md): memory, CPU and file limits, measured.
- [Development](docs/DEVELOPMENT.md): code layout and tests.
- [Security](SECURITY.md): reporting a vulnerability.

## Licence

AGPL-3.0
