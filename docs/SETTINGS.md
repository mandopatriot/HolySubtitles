# Settings

Every setting on the plugin's settings sheet. Saving restarts the plugin.
An empty setting uses its default. An unreadable or out-of-range value
falls back to its default, and the log says so at start. In **Check these
titles**, anything that isn't a title id is left out with a log line.

| Setting | Key | Type | Default | Range |
| --- | --- | --- | --- | --- |
| Whisper server address | `asr_url` | Text | (empty) | An `http` or `https` address |
| Whisper API key | `api_key` | Secret | (none) | |
| Write subtitles from the audio | `transcribe` | Toggle | On | |
| Line up saved subtitles | `sync` | Toggle | On | |
| Shows: trust at or above | `threshold_episodes` | Number | 96 | 0 to 101 |
| Movies: trust at or above | `threshold_movies_v14` | Number | 97 | 0 to 101 |
| Movies scored before 1.4: trust at or above | `threshold_movies` | Number | 86 | 0 to 101 |
| Sync jobs at once | `jobs` | Number | 1 | 1 to 4 |
| Time limit per job (minutes) | `job_timeout_minutes` | Number | 180 | 1 to 1440 |
| Check these titles | `check_titles` | Text | (empty) | Title ids |
| Check only | `check_only` | Toggle | Off | |
| Turn down subtitles that don't fit the speech | `turn_down_misfits` | Toggle | Off | |
| Refresh subtitles that fit badly | `refresh_from_list` | Toggle | Off | |
| Check subtitles this plugin synced again | `recheck_synced` | Toggle | Off | |

## Whisper server address

`asr_url`. Your Whisper server, such as `http://whisper.example.lan:9000`,
with no user, query or fragment. Add the same name and port under
**Also allow your own server** on the plugin's card, or HolyArrs's proxy
won't let the plugin reach it. Until it is set, nothing is checked or
written. Which servers work: [README](../README.md#compatibility).

## Whisper API key

`api_key`. Only for a server that asks for a key, such as Whisper Pro ASR
or HolyWhisper with `API_KEY` set. The plugin sends it as `X-API-Key` with
every call: the ready check, uploads, language checks and `/status`. Other
servers ignore it. With the wrong key, or none when the server wants one,
the log says so and uploads wait until the server takes the key. Over an
`http://` address the key crosses your network unencrypted. HolyArrs keeps
it sealed and never shows it again. Saving with the box empty keeps the key
you set before; to remove it, clear the setting on the sheet.

## Write subtitles from the audio

`transcribe`. Makes the plugin a subtitle site. It also needs a subtitle
site of kind **Plugin** with the address `plugin://whisper-subtitles`. Off,
the site offers nothing. See [Subtitles written from the
audio](HOW-IT-WORKS.md#subtitles-written-from-the-audio).

## Line up saved subtitles

`sync`. Checks each subtitle HolyArrs saves or upgrades and syncs it when
sure; a machine translation is only checked and reported, never synced. Off,
nothing is synced; writing subtitles carries on. See
[Sync](HOW-IT-WORKS.md#sync).

## Score thresholds

`threshold_episodes`, `threshold_movies_v14` and `threshold_movies`.
HolyArrs scores a subtitle out of 100. A subtitle for an episode or a movie
scoring at or above its threshold is trusted and never checked on the
plugin's own. 101 checks every subtitle, whatever its score. **Check these
titles** skips the threshold.

HolyArrs 1.4.0 changed how it scores. It now counts a subtitle the site
found by the video file's hash as matching every release detail, gives half
the frame-rate points when the site doesn't say the frame rate, drops the
codecs and the uploader's trust, and weighs a movie's source and edition
over its size. Apart from hash matches, which rose to 100 and are now
skipped as made for that very file, episodes moved by 2 points at most, so
one threshold serves both. Movies moved more: a subtitle from the same
group and source at another size went from 83 to 96, so 86 would now skip
it. The plugin tells the two apart from the score's parts and uses
**Movies: trust at or above** (97) for 1.4.0's scores and **Movies
scored before 1.4: trust at or above** (86) for older ones, which HolyArrs keeps as
they were. A score counts as 1.4.0's only when its parts carry a state
and none of them is a `codec`, `audio` or `trusted` part, which 1.4.0
dropped. A score with no parts, or parts without a state, counts as older
and uses the 86 one.

With the defaults, both scorings leave the same movies alone: the same
release with or without a known frame rate (92 or 93 before, 97 or 100
now). The one difference is a hash match, which scores 100 from 1.4.0 and
is skipped, since it was made for that very file.

If **Movies scored before 1.4: trust at or above** is 101 (check every subtitle) and
**Movies: trust at or above** is at its default 97, the plugin uses
101 for both, so checking every movie subtitle carries over from before
1.5.0, when there was one movie threshold. The log says so at start.
HolyArrs sends a setting you never saved as its default, so the plugin
can't tell 97 left alone from 97 chosen: to keep 101 for older scores and
trust 1.4 scores, set the 1.4 one to any value but 97, such as 96 or 98.

## Sync jobs at once

`jobs`. How many syncs run at once, 1 to 4. Audio still goes to the server
one piece at a time, so more jobs mostly overlap the reading and matching.
See [Resources](RESOURCES.md) for what that costs.

## Time limit per job

`job_timeout_minutes`. How long one sync or one written subtitle may take,
1 to 1440 minutes. Time spent waiting for a Whisper server that is away
doesn't count. A sync stopped at the limit is tried again later (see
[What it checks](HOW-IT-WORKS.md#what-it-checks)).

## Check these titles

`check_titles`. Title ids, separated by commas (spaces and semicolons work
too). Saving runs each listed title once, skipping the score threshold;
every other rule still applies. A list is run once per saved text, so
saving the same list again doesn't run it again; to do that, clear it,
save, and type it in once more. A long list is queued in parts, so new
subtitles still get their turn. On HolyArrs 1.4.0 and newer, a title's
menu also has **Check this title's subtitles**, which does the same for
one title (see [How it works](HOW-IT-WORKS.md#check-a-title-from-its-menu)).

## Check only

`check_only`. Sync logs what it would send (`check only, would send ...`)
and changes nothing. Writing subtitles is not affected. Useful for a first
run.

## Turn down subtitles that don't fit the speech

`turn_down_misfits`. Off: a subtitle that doesn't fit the speech is only
reported, in the log and on the status page. On: one that matches under
10% of the speech or ends early is also turned down with HolyArrs's own **Turn
down**. The file goes to HolyArrs's holding folder, HolyArrs never picks
that subtitle for the file again, and it looks for another. History
names the plugin and the reason. Only subtitles HolyArrs fetched from a
site on its own and a person made are turned down, never one a person
chose, HolyArrs's own translation or a site's machine translation. A subtitle
that is only too sparse is never turned down: a forced subtitle HolyArrs
didn't mark as forced reads the same. With **Check only** on, the log says
`would turn it down` instead. Details: [Subtitles that don't fit the
speech](HOW-IT-WORKS.md#subtitles-that-dont-fit-the-speech).

## Refresh subtitles that fit badly

`refresh_from_list`, off by default. On, with HolyArrs 1.4.0 or newer (the
older status page stays read-only): the status page's **Could do with a
refresh** list gets a button on each subtitle below that the plugin is
sure scores under 40, and **Refresh the lowest** for the 3 lowest at once:

- **Turn down and search again**, for a subtitle HolyArrs fetched from a
  site on its own and a person made. It is HolyArrs's own **Turn down**:
  the file goes to the holding folder, HolyArrs never picks that subtitle
  for the video again, and it looks for another.
- **Write again**, for a subtitle this plugin wrote. HolyArrs turns it
  down and searches again, and this plugin offers a new one, written from
  the audio afresh with the server's current settings.

Each button asks first. Before acting, the plugin checks with HolyArrs that
the subtitle is still the one it checked, and that you didn't change its
file since. History names the plugin, the
score and the reason. At most 3 a press and 10 in any 24 hours. Subtitles
chosen by hand, machine translations and forced subtitles are never
changed. With **Check only** on, the buttons say what they would do and
change nothing. Anyone who can open the status page can use the buttons,
so keep the page to yourself if others shouldn't. Details: [Refreshing
from the list](HOW-IT-WORKS.md#refreshing-from-the-list).

## Check subtitles this plugin synced again

`recheck_synced`. Subtitles this plugin synced (the newest 5,000 it
remembers) are checked once more, with the current rules: switching it on queues each one, and **Check these
titles** includes them. Turn it on after updating the plugin to check what
it synced before. Subtitles a person synced, or synced before 1.2.0, are
never checked again. Machine translations are checked but not synced again.
Details: [What it checks](HOW-IT-WORKS.md#what-it-checks).

## Outside the settings sheet

- **Also allow your own server**: the Whisper server's name and port, set
  on the plugin's card.
- **Library folders**: approve the folders that hold your movies and shows
  (`movies`, `shows`, and optionally `more_movies` and `more_shows`), read
  only.
- **Can add pages and tools** (`pages.add`): approve it for the status
  page.
- **Limits**: memory, CPU, process and open-file caps; see
  [Resources](RESOURCES.md).
