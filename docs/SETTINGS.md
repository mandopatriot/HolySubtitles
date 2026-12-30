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
| Library folders on the Whisper server | `library_paths` | Text | (empty) | `name=/path`, separated by commas |

## Whisper server address

`asr_url`. Your Whisper server, such as `http://whisper.example.lan:9000`,
with no user name, `?` or `#`. Add the same name and port under
**Also allow your own server** on the plugin's card, or HolyArrs won't let
the plugin reach it. Until the address is set, nothing is checked or
written. Which servers work: [README](../README.md#compatibility).

### A name for the server

The Whisper server address and the entry under **Also allow your own server**
both need a name, since HolyArrs lets no plugin reach an IP address such as
192.168.1.5, nor `localhost`. Any one of these gives the server a name:

- **The container's name**, such as `http://whisper:9000`, when HolyArrs and
  the Whisper server run in the same Docker network. Docker's default `bridge`
  network has no names, so use one you made. Use the port the server has
  inside its container.
- **Your own DNS.** In your router, Pi-hole or AdGuard Home, add a name such as
  `whisper.example.lan` for the server's IP address.
- **HolyArrs's container.** In its Compose file, add
  `extra_hosts: ["whisper.example.lan:192.168.1.5"]` with the server's own IP
  address, and start the container again with `docker compose up -d`.

## Whisper API key

`api_key`. Only for a server that asks for a key, such as Whisper Pro ASR
or HolyWhisper with `API_KEY` set. The plugin sends it as `X-API-Key` with
every call: the ready check, uploads, language checks and `/status`. Other
servers ignore it. With the wrong key, or none when the server wants one,
the log says so and uploads wait until the server takes the key. Over an
`http://` address the key crosses your network unencrypted. HolyArrs keeps
it sealed and never shows it again. An empty box keeps the key you set
before. To remove the key, select **Clear** next to it and save.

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

Each check usually sends your Whisper server twelve pieces of 90 seconds, and
some send more. That goes for subtitles whose language isn't in the video's
audio too, such as Dutch ones for English films: their timing is checked by
[when somebody speaks](HOW-IT-WORKS.md#subtitles-without-audio-in-their-language).
There is no separate switch for those.

## Score thresholds

`threshold_episodes`, `threshold_movies_v14` and `threshold_movies`.
HolyArrs scores a subtitle out of 100. One that scores at or above its
threshold is trusted, and the plugin doesn't check it by itself. 101 checks
every subtitle, whatever its score. **Check these titles** skips the
threshold.

Movies have two thresholds, because HolyArrs 1.4.0 scores them higher: a
subtitle from the same group and source at another size went from 83 to 96.
**Movies: trust at or above** (97) is for scores from 1.4.0 on. **Movies
scored before 1.4: trust at or above** (86) is for older ones, which HolyArrs
keeps as they were. The plugin tells the two apart by the details HolyArrs
saves with a score; a score without them counts as older. Episodes moved by 2
points at most, so one threshold serves both.

With the defaults, both leave the same movies alone: the same
release with or without a known frame rate (92 or 93 before, 97 or 100
now). The one difference, for episodes too, is a subtitle the site found by
the video file's own hash. It scores 100 from 1.4.0 on and is skipped, since
it was made for that very file.

If the older movie threshold is 101 and the newer one is at its default 97,
the plugin uses 101 for both, and the log says so at start. That way,
checking every movie carries over from before 1.5.0, when there was one movie
threshold. The plugin can't tell 97 left alone from 97 chosen. To keep 101
for older scores only, set the newer one to any value but 97, such as 96 or 98.

## Sync jobs at once

`jobs`. How many syncs run at once, 1 to 4. Audio still goes to the server
one piece at a time, so more jobs mostly overlap the reading and matching.
See [Resources](RESOURCES.md) for what that costs.

## Time limit per job

`job_timeout_minutes`. How long one sync or one written subtitle may take,
1 to 1440 minutes. Time spent waiting for a Whisper server that is away
doesn't count. A sync stopped at the limit is tried again later (see
[When a sync is tried again](HOW-IT-WORKS.md#when-a-sync-is-tried-again)).
HolyArrs waits an hour for a written subtitle. One that takes longer is still
finished, and HolyArrs gets it when it asks again.

## Check these titles

`check_titles`. Title ids, separated by commas (spaces and semicolons work
too). A title's id is the number in its page's address, such as 412 in
`/library/412`. Saving checks each listed title once, skipping the score
threshold; every other rule still applies. Saving the same list again doesn't
run it again. To do that, clear it, save, and type it in once more. A long
list is queued in parts, so new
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
names the plugin and the reason. When a check had to
wait for room in a full queue, perhaps for days, such a subtitle is only
reported.

Only a subtitle that a person made and HolyArrs fetched from a site by itself
is turned down. One that you chose is never turned down, nor is HolyArrs's own
translation or a site's machine translation. Nor is one that is only too
sparse: a forced subtitle that HolyArrs didn't mark as forced looks the same. Nor
is one that another video of the title uses too, as it may fit that one, or one
that might just run at [another speed](HOW-IT-WORKS.md#an-odd-speed).
Where the words can't tell, nothing is turned down either: a subtitle whose
language isn't in the audio, one that may follow the original instead of the
dub, and one in the characters of Japanese, Chinese, Thai, Lao, Khmer or
Burmese.
With **Check only** on, the log says
`would turn it down` instead. Details: [Subtitles that don't fit the
speech](HOW-IT-WORKS.md#subtitles-that-dont-fit-the-speech).

## Refresh subtitles that fit badly

`refresh_from_list`, off by default. It needs HolyArrs 1.4.0 or newer. On,
the status page's **Could do with a refresh** list gets a button on
subtitles that the plugin is sure score under 40. **Refresh the lowest**
does the 3 lowest at once. What the button does depends on the subtitle:

- **Turn down and search again**, for a subtitle HolyArrs fetched from a
  site on its own and a person made. It is HolyArrs's own **Turn down**:
  the file goes to the holding folder, HolyArrs never picks that subtitle
  for the video again, and it looks for another.
- **Write again**, for a subtitle this plugin wrote. HolyArrs turns it
  down and searches again, and this plugin offers a new one, written from
  the audio afresh with the server's current settings.

Each button asks first. Before acting, the plugin checks with HolyArrs that
the subtitle is still the one it checked, and that neither its file nor the
video changed since. History names the plugin, the
score and the reason. At most 3 a press and 10 in any 24 hours. Subtitles
chosen by hand, machine translations and forced subtitles are never
changed. With **Check only** on, the buttons say what they would do and
change nothing. Anyone who can open the status page can use the buttons,
so keep the page to yourself if others shouldn't. Details: [Refreshing
from the list](HOW-IT-WORKS.md#refreshing-from-the-list).

## Check subtitles this plugin synced again

`recheck_synced`. Turn it on after updating the plugin, to check with the
current rules what it synced before. Each subtitle this plugin synced (the
newest 5,000 it remembers) is then checked once more, and **Check these
titles** includes them. Subtitles a person synced, or synced before 1.2.0, are
never checked again. Machine translations are checked but not synced again.
Details: [What it checks](HOW-IT-WORKS.md#what-it-checks).

## Library folders on the Whisper server

`library_paths`. Empty: the plugin cuts the sound out of the video and
uploads it, which is right for most setups. Fill it in only when the
Whisper server can read the same library itself, has a fast link to it,
and HolyArrs reaches the server over a slow one. The server then reads
each piece from the video. Only pieces with a damaged spot are still
uploaded. The server reads the picture along with the sound, so with a slow
link to the library this is slower, not faster. On one machine or one fast
network it gains next to nothing.

Write each folder's name in this plugin, `=`, and the path of that same
folder on the Whisper server, with commas between them:

`movies=/media/movies, shows=/media/tv`

- The names are the ones you approved on the plugin's card: `movies`,
  `shows`, `more_movies` and `more_shows`. Use the name, not HolyArrs's own
  path of the folder.
- The path is what the server itself calls the folder: for a server in a
  container, the path inside that container. It starts with `/`. A slash
  at the end and spaces in it are fine.
- It must be the same folder, so that what comes after it is the same on
  both sides. With `movies` approved as `/data/media/movies`, the film
  `/data/media/movies/Tin Harbor (2016)/Tin Harbor (2016).mkv` is asked for as
  `/media/movies/Tin Harbor (2016)/Tin Harbor (2016).mkv`.
- A folder you leave out is uploaded from as before, also when it lies inside
  one you wrote down.

The server must be one that can read a piece of a file by its path and says
so, such as HolyWhisper 2.2 or later. It must be allowed to read the folder;
read only is enough. If anything doesn't fit, the plugin uploads as without
the setting and says why in the log. See [When the server reads the library
itself](HOW-IT-WORKS.md#when-the-server-reads-the-library-itself).

## Outside the settings sheet

- **Also allow your own server**: the Whisper server's name and port, set
  on the plugin's card.
- **Library folders**: choose the folders that hold your movies and shows
  (`movies`, `shows`, and optionally `more_movies` and `more_shows`) on the
  plugin's card. The plugin only reads them.
- **Can add pages and tools** (`pages.add`): needed for the status page. You
  approve it when you install the plugin. Only an update from a plugin version
  before 1.4.0 asks for it.
- **Limits**: memory, CPU, process and open-file caps; see
  [Resources](RESOURCES.md).
