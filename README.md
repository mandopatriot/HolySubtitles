# HolySubtitles

A [HolyArrs](https://github.com/HolyArrs/HolyArrs) plugin that writes
subtitles from a video's audio and lines up saved subtitles with the speech,
using your own Whisper server. That is a program that turns speech into text;
[HolyWhisper](https://github.com/mandopatriot/HolyWhisper) is the recommended
one. The plugin reads MKV, MK3D and WebM files, and skips others, such as MP4.
It needs HolyArrs 1.3.23 or later.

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
  the cuts don't share; this needs word timings). Languages without spaces
  between words, such as Japanese and Chinese, have [hardly been
  tested](docs/HOW-IT-WORKS.md#what-it-checks).
- **Works without audio in the subtitle's language.** An English subtitle for
  a film with only Japanese audio is timed by when somebody speaks. It is moved
  when it is a second or more off, or at another frame rate. The video must be
  18 minutes or longer. Such a subtitle gives your Whisper server about
  as much to do as any other. See [Subtitles without audio in their
  language](docs/HOW-IT-WORKS.md#subtitles-without-audio-in-their-language).
- **Careful.** When it isn't sure, it leaves the subtitle alone and logs why.
- **Spots subtitles that don't fit.** Some subtitles stop early, hold far too
  few lines, or belong to another language, film or episode. The plugin
  reports those and doesn't sync them. It can also have HolyArrs look for
  another one (off by default). See [Subtitles that don't fit the
  speech](docs/HOW-IT-WORKS.md#subtitles-that-dont-fit-the-speech).
- **Through HolyArrs only.** It never writes into your Library: a sync is
  HolyArrs's own Sync fix, so History shows it and it can be undone (from
  HolyArrs 1.3.27 on).
- **Your server.** Audio goes only to your Whisper server, one piece at a
  time.
- **Survives restarts.** Finished pieces and waiting syncs are kept, and a
  server that goes away is waited for.
- **Status page** on the plugin's card, and in the sidebar if you pin it
  (HolyArrs 1.4.1 and newer). It shows the server, the queue, and recent
  syncs and subtitles. On HolyArrs 1.4.0 and newer, each sync and each
  written subtitle has a [report](docs/HOW-IT-WORKS.md#reports) with the
  spots worth checking.
- **Fit score.** Each report gives the subtitle a score out of 100: how well
  a saved one fits the speech, or how easily a written one reads ([Fit
  score](docs/HOW-IT-WORKS.md#fit-score)). The status page lists the lowest.
  With **Refresh subtitles that fit badly** on (off by default), buttons
  there replace the worst of them.
- **Check from the title.** On HolyArrs 1.4.0 and newer, a movie's or
  show's menu has **Check this title's subtitles**, which also shows the
  title's newest reports.

## Quick setup

1. Install the plugin under **Add-ons** in HolyArrs, and open it. Under
   **Your choices**, select **Add folder** and choose the folders that hold
   your movies and shows. The plugin only reads them. On Unraid user shares
   or mergerfs, first mount each of those folders itself in HolyArrs's
   container, such as
   `/mnt/user/media/movies` to `/movies`. Otherwise the mover can stop the
   plugin (see HolyArrs's
   [Folders and updates](https://github.com/HolyArrs/HolyArrs/blob/main/docs/run/plugins.md#folders-and-updates)).
2. In the plugin's settings, set **Whisper server address** (HolyWhisper recommended),
   such as `http://whisper.example.lan:9000`. Add the same name and port under
   **Your choices**, in **Also allow your own server**. Both need a name,
   not an IP address such as 192.168.1.5
   ([how to give the server one](docs/SETTINGS.md#a-name-for-the-server)).
3. For subtitles from the audio, add a subtitle site of kind **Plugin** in
   HolyArrs's **Settings > Subtitles**, with the address
   `plugin://whisper-subtitles`. To try it, select **Look for subtitles** on
   a title's page. If you have this site already, leave its name as it is: HolyArrs remembers the subtitles you turned down by that
   name, and they can come back when it changes.
4. For a first sync run, turn on **Check only**: it logs what it would
   change and changes nothing. Subtitles HolyArrs saves from now on are
   checked by themselves. For ones you already have, select **Check this
   title's subtitles** in a title's **More** menu (HolyArrs 1.4.0 and newer).
5. Select **Open** on the plugin's card to see the status page. It shows
   whether the Whisper server answers.

## Compatibility

| Server | Engine | Timing | Sync fixes lines late by |
| --- | --- | --- | --- |
| [HolyWhisper](https://github.com/mandopatriot/HolyWhisper) (recommended) | FASTER-WHISPER, INTEL-WHISPER, PARAKEET | Words | 0.3 s |
| [Whisper Pro ASR](https://github.com/ventura8/Whisper-Pro-ASR) | FASTER-WHISPER, INTEL-WHISPER, PARAKEET | Words; INTEL-WHISPER gives phrases unless `INTEL_WORD_TIMESTAMPS=true` | 0.3 s; 1 s on phrases |
| [whisper-asr-webservice](https://github.com/ahmetoner/whisper-asr-webservice) | `faster_whisper`, `whisperx`, `openai_whisper` (not tested) | Words | 0.3 s |
| [subgen](https://github.com/McCloudS/subgen) | `whispercpp`; `faster-whisper` (not tested) | Phrases (within 0.22 s of words on 7 subtitles) | 0.5 s |

HolyWhisper is made by the same author as this plugin.

**Words** means that the server says when each word is spoken, **Phrases**
that it times whole phrases only. Word timings sync more precisely and write
better-timed subtitles. With words, and with subgen, lines that come up to
0.65 s before the speech are left alone: people's subtitles often show a line
a little before it is spoken. More in
[How it works](docs/HOW-IT-WORKS.md#timing-words-or-phrases).

subgen doesn't say how sure it is of a language, so audio tracks without a
language tag aren't offered with it (see
[How it works](docs/HOW-IT-WORKS.md#subtitles-written-from-the-audio)).
Subtitles it writes often start early: its lines run back to back, so a
line after a pause starts in the silence before it.

## Settings you'll likely change

| Setting | Default | What it does |
| --- | --- | --- |
| Whisper server address | (empty) | Your Whisper server. Nothing runs until it's set. |
| Write subtitles from the audio | On | Turns the subtitle site on or off. |
| Line up saved subtitles | On | Turns sync on or off. |
| Check only | Off | Sync logs what it would change and changes nothing. |
| Check these titles | (empty) | Titles to check once, by their [ids](docs/SETTINGS.md#check-these-titles). |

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
