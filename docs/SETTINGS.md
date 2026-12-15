# Settings

Every setting on the plugin's settings sheet. Saving restarts the plugin.
An empty setting uses its default. An unreadable or out-of-range value
falls back to its default, and the log says so at start. In **Check these
titles**, anything that isn't a title id is left out with a log line.

| Setting | Key | Type | Default | Range |
| --- | --- | --- | --- | --- |
| Whisper server address | `asr_url` | Text | (empty) | An `http` or `https` address |
| Write subtitles from the audio | `transcribe` | Toggle | On | |
| Line up saved subtitles | `sync` | Toggle | On | |
| Shows: skip subtitles scoring at or above | `threshold_episodes` | Number | 96 | 0 to 101 |
| Movies: skip subtitles scoring at or above | `threshold_movies` | Number | 86 | 0 to 101 |
| Sync jobs at once | `jobs` | Number | 1 | 1 to 4 |
| Time limit per job (minutes) | `job_timeout_minutes` | Number | 180 | 1 to 1440 |
| Check these titles | `check_titles` | Text | (empty) | Title ids |
| Check only | `check_only` | Toggle | Off | |
| Check subtitles this plugin synced again | `recheck_synced` | Toggle | Off | |

## Whisper server address

`asr_url`. Your Whisper server, such as `http://whisper.example.lan:9000`,
with no user, query or fragment. Add the same name and port under
**Also allow your own server** on the plugin's card, or HolyArrs's proxy
won't let the plugin reach it. Until it is set, nothing is checked or
written. Which servers work: [README](../README.md#compatibility).

## Write subtitles from the audio

`transcribe`. Makes the plugin a subtitle site. It also needs a subtitle
site of kind **Plugin** with the address `plugin://whisper-subtitles`. Off,
the site offers nothing. See [Subtitles written from the
audio](HOW-IT-WORKS.md#subtitles-written-from-the-audio).

## Line up saved subtitles

`sync`. Checks each subtitle HolyArrs saves or upgrades and syncs it when
sure. Off, nothing is synced; writing subtitles carries on. See
[Sync](HOW-IT-WORKS.md#sync).

## Score thresholds

`threshold_episodes` and `threshold_movies`. HolyArrs scores a subtitle out
of 100. A subtitle for an episode or a movie scoring at or above its
threshold is trusted and never checked. 101 checks every subtitle,
whatever its score. **Check these titles** skips the threshold.

## Sync jobs at once

`jobs`. How many syncs run at once, 1 to 4. Audio still goes to the server
one piece at a time, so more jobs mostly overlap the reading and matching.
See [Resources](RESOURCES.md) for what that costs.

## Time limit per job

`job_timeout_minutes`. How long one sync or one written subtitle may take,
1 to 1440 minutes. A sync stopped at the limit is tried again later (see
[What it checks](HOW-IT-WORKS.md#what-it-checks)).

## Check these titles

`check_titles`. Title ids, separated by commas (spaces and semicolons work
too). Saving runs each listed title once, skipping the score threshold;
every other rule still applies. A list is run once per saved text, so
saving the same list again doesn't run it again. On HolyArrs 1.4.0 and
newer, a title's menu also has **Check this title's subtitles**, which
does the same for one title (see
[How it works](HOW-IT-WORKS.md#check-a-title-from-its-menu)).

## Check only

`check_only`. Sync logs what it would send (`check only, would send ...`)
and changes nothing. Writing subtitles is not affected. Useful for a first
run.

## Check subtitles this plugin synced again

`recheck_synced`. Subtitles this plugin synced (the newest 5,000 it
remembers) are checked once more, with the current rules: switching it on queues each one, and **Check these
titles** includes them. Turn it on after updating the plugin to check what
it synced before. Subtitles a person synced, or synced before 1.2.0, are
never checked again. Details: [What it checks](HOW-IT-WORKS.md#what-it-checks).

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
