# Troubleshooting

The plugin's log is on its card under **Add-ons** (the **Plugins** page before HolyArrs 1.4.0), in **Logs**. Each
sync or written subtitle logs one result line, named by subtitle or file.
Below, `...` stands for the parts that vary, and a single capital such as N
for a number or a time. A window or a chunk is one piece of the sound, about
90 seconds long. A segment is one phrase Whisper heard.

## Start and connection

To approve something, open the plugin's card and select **Approve new access**
under **Your choices**.

| Log line | What it means | What to do |
| --- | --- | --- |
| `set the Whisper server address before subtitles can be checked or written` | **Whisper server address** is empty. | Set it (see [Settings](SETTINGS.md#whisper-server-address)). |
| `setting asr_url=... is not an http or https address ...`, and **Not usable** on the status page | What is set as **Whisper server address** isn't one the plugin can use, often because `http://` is missing. | Write it like `http://whisper.example.lan:9000`, with no user name, `?` or `#`. |
| `setting ... is not ...; using ...` | A setting is out of range or unreadable, so its default is used. | Fix the value on the settings sheet. |
| `setting threshold_movies is 101 (check every subtitle) and threshold_movies_v14 is at its default 97, so 101 is used for HolyArrs 1.4 scores too ...` | Checking every movie subtitle carries over to HolyArrs 1.4's scores (see [Score thresholds](SETTINGS.md#score-thresholds)). | Nothing, if that's what you want. Otherwise set **Movies: trust at or above** to any value but 97. |
| `state.json is damaged ...; kept as state.json.bad, and the plugin starts with an empty queue` | The file that holds the waiting jobs couldn't be read. The waiting checks are lost, and so is which subtitles the plugin synced. Which ones it wrote again is read back from its reports. The subtitles themselves are untouched. | Check the disk. Queue a title again with **Check this title's subtitles** if you miss a check. |
| `... is not reachable: ...` / `... jobs wait and try when they run (add the server's name and port under Also allow your own server)` | The server can't be reached, often because HolyArrs's proxy doesn't allow it. | Add the server's name and port under **Also allow your own server**. |
| `... jobs wait: HolyArrs lets no plugin reach an IP address or localhost, so give the server a name, ...` | The address is an IP address, such as 192.168.1.5, or `localhost`. HolyArrs refuses both, whatever you allow. | Give the server a name (see [A name for the server](SETTINGS.md#a-name-for-the-server)). |
| `... redirects to ...; set the address it really has as the Whisper server address` | A reverse proxy sends the address on to another one, often http to https. Uploads can't follow that, so they wait. | Set the address the line names, with the path yours had, and allow it under **Also allow your own server**. |
| `... redirects to another page at the same address, such as a login; set an address that reaches the Whisper server itself` | Something in front of the server, such as a login page, answers instead of it. Uploads wait. | Set the server's own address, or let the plugin past the login. |
| `Whisper server ... is ready` | The server answered at start. | Nothing. |
| `Whisper server went away (...); uploads wait, trying GET /asr every 30s` / `Whisper server is back after ...; uploads carry on` | The server stopped answering, then came back. Nothing failed in between. | See [When the Whisper server is away](HOW-IT-WORKS.md#when-the-whisper-server-is-away). |
| `Whisper server went away (whisper: 401 Unauthorized, the server wants an API key ...)` | The server has an API key set (`API_KEY` on Whisper Pro ASR), and the plugin didn't send the right one. Uploads wait. | Set **Whisper API key** in the plugin's settings to the server's key ([Settings](SETTINGS.md#whisper-api-key)). |
| `Whisper server busy with a long job (...), sending it again to stay in its queue; this upload has waited ...` | Another program's work, such as a whole film, is ahead of this upload or beside it. The plugin sends the upload again right away to keep its place in the server's queue, for 75 minutes at most (see [When the Whisper server is away](HOW-IT-WORKS.md#when-the-whisper-server-is-away)). | Nothing; it carries on when the other job is done. If it often runs into the 75 minutes, more than 10 minutes of other work is always ahead of it. Let only one other program send films at a time, or give them a quieter time. |
| `the Whisper server had nothing else to do and didn't finish this upload within 9m40s, twice, ...` | The server needs longer than HolyArrs lets a plugin's connection stay open (10 minutes). It is stuck, or too slow. | Restart it once. If it comes back, use a smaller model, or a server with a graphics card. |
| `Whisper gave no answer in time; no uploads for ...` | The server took an upload and didn't answer: it is busy. Uploads pause for 5 minutes, doubling up to an hour. | Check the server's load; the plugin carries on by itself. |
| `Whisper answered 5xx (...); sending it again in 15s` / `sent again, Whisper answered 5xx too` | The server failed on an upload (a crashed worker answers 500). It is sent once more; a second failure counts as a lost window. | Check the server's log for that upload. |
| `whisper: the server failed on the upload: it went away each of the 3 times this one went out ...` | The server stopped or crashed after this upload three times in a row, so it isn't sent again. A sync counts it as a lost window; a subtitle being written fails, and keeps its finished pieces for the next ask. | Check why the server stops at that upload (its log, or memory). |
| `the answer lacks segments or language; check that the server is Whisper Pro ASR, whisper-asr-webservice or subgen ...` | The server isn't one the plugin reads, or ignored `output=json`. | Use a [compatible server](../README.md#compatibility). |
| `Whisper answered 200 (whisper: ... answered 200 with status error: ...)` / `sent again, Whisper answered 200 too` | subgen failed on an upload and said so in a 200 answer. It is sent once more, as for a 5xx; a second failure counts as a lost window. | Check subgen's log for that upload. |
| `... said it timed out: ASR processing timed out after ... seconds` | subgen gave up on an upload after its own time limit (`ASR_TIMEOUT`). Uploads pause as for a busy server. | Check subgen's load, or raise its time limit. |
| `Whisper server ... names a language with no confidence (subgen does), so untagged audio tracks can't be checked with it ...` | The server can't say how sure it is of a language, so untagged tracks can't be checked, and aren't offered for writing until the plugin restarts. Searches then log `no ... offer from untagged track ...: the Whisper server names languages with no confidence (subgen) ...`. | Tag the tracks' languages, or use a server that sends a confidence. |
| `Whisper server ... refused clean_audio=false but took the request without it ...` | The server rejected `clean_audio=false`; sync uploads go on without it until the plugin restarts, so they follow the server's own vocal isolation setting. | Nothing, unless sync checks got much slower: then turn vocal isolation off on the server. |
| `Whisper server ... refused vad_filter but took the request without it ...` | The server doesn't skip silence; uploads go on without that option until the plugin restarts. | Nothing, unless you expected it to. |
| `setting library_paths: ... left out ...` | A part of **Library folders on the Whisper server** can't be used: it has no folder name, its path doesn't start with `/`, or no approved folder has that name. Sound from that folder is uploaded. | Write it as `movies=/media/movies, shows=/media/tv` ([Settings](SETTINGS.md#library-folders-on-the-whisper-server)). |
| `Whisper server ... doesn't say it can read a window of a file itself (...); library_paths isn't used and audio is uploaded` | The server is another kind or an older version, or its `/status` didn't answer; the reason is in brackets. | Update the server, or empty the setting. After updating it, save the plugin's settings so it asks again. |
| `...: Whisper couldn't read this from its own library folder (... answered 404 ...); this file's audio is uploaded` | The server finds no such file, or isn't allowed to read it. It worked, only by upload. | Compare the path in the setting with the folder on the server, and check that the server may read it. If it is the same for every video, the path is wrong. Then save the plugin's settings. |
| `...: Whisper couldn't read this from its own library folder (whisper: something else was read: ...); this file's audio is uploaded` | The server's file has another size, so it is another copy, or it read another stretch or track. Its answer isn't used. | With another size: point the setting at the same folder HolyArrs uses. Otherwise update the server. |
| `...: Whisper couldn't read this from its own library folder (whisper: the folder doesn't answer there); this file's audio is uploaded`, perhaps with the status page saying that the folder doesn't answer | The server read this video for 30 seconds without getting on. With the line on the status page, a second video in a row did the same: the server's own link to that folder hangs, such as a network share that is down. | One video alone: nothing, it was uploaded. The folder: check the share on the server; the plugin asks for it again by itself after 10 minutes. |
| `...: Whisper couldn't read this from its own library folder (...no answer in time...); this file's audio is uploaded`, or with `(...no answer within the upload time limit...)` or `(whisper: the folder is too slow there)` in the brackets, perhaps with the status page saying that the server takes too long | The server was still reading this video when the time was up, or a proxy in front of it stopped waiting. With the line on the status page, a second video in a row did the same. `the folder is too slow there` is any other video from that folder in the 10 minutes after that: it was uploaded at once. | One video alone: nothing, it is uploaded at the next try. The folder: check the server's link to the share and the proxy's time limit; the plugin asks for one video again every 10 minutes. |
| `...: Whisper couldn't read this from its own library folder (... answered 503: no_temp_space); this file's audio is uploaded` | The server's temp folder, or the disk it is on, is full. | Make room there. Uploads need some too. |
| `...: Whisper couldn't read this from its own library folder (whisper: the server can't read a window itself any more); this file's audio is uploaded` | An older version of the server runs now. | Update the server, or empty **Library folders on the Whisper server**. |
| `HolyArrs refused the subtitle site hook (...); select Approve new access on the plugin's card` | HolyArrs doesn't let the plugin be a subtitle site yet. | Approve it on its card under **Add-ons** (the **Plugins** page before HolyArrs 1.4.0). |
| `HolyArrs refused the page list (...); declaring it without a sidebar place, which HolyArrs before 1.4.1 doesn't take` | HolyArrs before 1.4.1 can't put plugin pages in the sidebar, so the pages are offered without their place. | Nothing; the status page works as before. On 1.4.1 and newer this line shouldn't appear: if it does, the reason in brackets says what HolyArrs refused. |
| `HolyArrs takes no title menu pages before 1.4.0 (...); Check this title's subtitles is left out` | HolyArrs before 1.4.0 has no title menu pages. | Update HolyArrs to 1.4.0 or newer for **Check this title's subtitles**. |
| `HolyArrs refused the status page (...); select Approve new access on the plugin's card to see it` | **Can add pages and tools** isn't approved. | Approve it on its card under **Add-ons** (the **Plugins** page before HolyArrs 1.4.0). |
| `no Library folder is approved yet; approve the folders that hold your movies and shows` | No folders approved. | Approve them, read only. |
| HolyArrs stops the plugin with `a folder this plugin uses moved or changed` | A folder you approved looks like a new one to HolyArrs. On Unraid user shares and mergerfs, the mover or a restart can do this. | Check it is still the right folder and choose it again. To prevent it on HolyArrs 1.4.1 and newer, mount each Library folder itself in the container and choose that path. HolyArrs notes the mount by itself the next time the plugin starts. This works only while no plugin may write to another folder. See HolyArrs's [Folders and updates](https://github.com/HolyArrs/HolyArrs/blob/main/docs/run/plugins.md#folders-and-updates). |
| `... and ... are not both in ...; approve the Library folder that holds them` / `the video is in none of the plugin's folders` | The video or subtitle is in a folder the plugin can't read. | Approve that Library folder (`more_movies` or `more_shows` for a second one). |
| `a Library folder is away: ... can't be read or is empty ...` | The folder that should hold the video is gone or empty, as when a NAS is off. A sync is tried again after 30 minutes and then after 2 hours; writing waits up to an hour. | Bring the folder back. If the line ends up on the status page with `not tried again`, check the title again. If the folder it names is meant to be empty, the video is in one that isn't approved. |
| `the video and its subtitle are in different Library folders, as while HolyArrs moves a title: ...` | HolyArrs moves a title's videos first and its subtitles last. The check is tried again after 30 minutes and then after 2 hours. | Nothing. If the line ends up on the status page with `not tried again`, check the title again once the move is done. |
| `two copies at the same path: ...` | Two Library folders have different files at the same path, such as an HD and a 4K copy. HolyArrs doesn't say which one the subtitle belongs to, so nothing is checked. It also happens when only one of the two folders is approved, and when one real folder is in HolyArrs twice under two paths (a link, or the same folder mounted twice in the container). | Give the copies different names, such as with the quality in the file name. For one real folder added twice, remove one of the two Library folders in HolyArrs. |
| `dropped after a crash in the plugin; the log has the cause, please report it` | A fault in the plugin stopped this check, search, language check or written subtitle. The plugin and the rest of the queue carry on, and a check isn't tried again. | Open an issue with the lines from `crash:` on. |

## Sync results

A sync ends in one line: `synced ..., now subtitle N: ...`,
`check only, would send ...`, or `left alone: ...` with the reason. When the
numbers decided, the line also holds what the plugin heard: the timing (words
or phrases), how many windows were in the language, how many of them are
usable (three or more matched lines), how many of those agree, and the matched
lines (`anchors`). `spread` is how far the agreeing windows lie apart, and `fit`
the share of matched lines that the shift puts right.

| Reason | What it means |
| --- | --- |
| `its score N is at or above the ... threshold N` / `its timing was already changed once` / `this plugin already synced it ...` / `it was already beside the video, so HolyArrs didn't save it` / `it was written from the audio` / `the ... container is not supported yet (MKV and WebM are)` | The plugin doesn't check subtitles like this one, so no sound was sent. See [What it checks](HOW-IT-WORKS.md#what-it-checks). |
| `no audio track in the subtitle's language: ...` | Such a subtitle is checked by [when somebody speaks](HOW-IT-WORKS.md#subtitles-without-audio-in-their-language). This one isn't, and no sound was sent. It is forced, a machine translation, or for a video under 18 minutes, or the video has no dialogue track at all. |
| `already in sync (with word timings, shifts under 300 ms are left alone)` (or `under 1000 ms` with phrase timings; `under 500 ms` when every window that counts, heard in the subtitle's language, came back from subgen) | The subtitle is right within the minimum shift. Nothing to do. |
| `already in sync (with word timings, lines up to 650 ms before the speech are left alone, …)` | The subtitle's lines come a little before the speech, as people's subtitles often do. Nothing to do. |
| `already in sync (...), but one piece heard its lines off: at 45:10 2.1 s late` / `already in sync (...), but 2 pieces heard their lines off: at 10:00 1.5 s early, at 1:10:00 1.9 s late` | The subtitle counts as in sync, but these pieces disagreed. Each time is where a piece of 90 seconds begins. The piece may be misheard, so nothing is changed. Play the video from that time to be sure. |
| `only part of it is in sync: ...` | Most of the subtitle is right, but a part of it isn't, as in a subtitle for a longer cut. Its first or last piece hears five or more lines two seconds or more off, or some pieces hear lines over 10 minutes away. No fix is safe, so nothing is sent. Look for a subtitle made for this cut. |
| `only N of M usable windows agree on the offset (need ...)` | The pieces disagree. Often a noisy or music-heavy video, or a subtitle with many unmatched lines. Where nearly all agree and there are only too few of them, more pieces were heard first, which weren't enough or heard another shift (see [Little speech](HOW-IT-WORKS.md#little-speech)). |
| `only N windows have K or more matched lines (need ...)` | Too few lines matched: quiet audio, a lot of music, or the wrong subtitle. It can also be a subtitle in traditional Chinese characters while Whisper answers in simplified ones. |
| `window N, at an end of the subtitle, heard its lines ... ms off, and the fix would leave them ... ms off; ...` | The rest of the subtitle needs a shift, but its first or last piece hears another one, as when a late scene was cut and the lines after it are right already. The fix would move that end a second or more further off, and with phrase timings or a frame-rate change no break can keep it in place, so nothing is sent. |
| `the video is too short to check: ...` | A video under 4:12 holds fewer pieces than must agree on a fix. |
| `too little of this short video was heard to say that the new timing holds to the end: ...` | A video under 18 minutes, where more than a quarter of the lines come after the last one heard at the new timing. They may be right as they are, so nothing is sent. |
| `only N of M windows are in the subtitle's language ...` | Too little speech was heard to be sure of its language. Or the audio has no language tag, Whisper heard another language than the subtitle's, and the subtitle is forced, a machine translation, or for a video under 18 minutes. It is left alone. |
| `...; the video has no ... audio, so the words can't be compared` (or `the audio track that was heard is in ... and none is tagged ...`, or `Whisper doesn't know the subtitle's language (...)`) | The subtitle's language isn't in the audio that was heard, or Whisper has no such language, so only its timing was checked, by [when somebody speaks](HOW-IT-WORKS.md#subtitles-without-audio-in-their-language). The part before it says what was found; the next rows explain each. |
| `its lines are mostly in step with the voice, but a part of them can still be off` | The subtitle's lines are up when somebody speaks, within half a second. Its words weren't compared. Nothing to do, unless you see a part that is off. |
| `its lines are about N s late against the voice, too little to fix this way` (or `early`) | It is half a second to one second off. The voice alone isn't exact enough to fix that. If it bothers you, use HolyArrs's Sync fix. |
| `its lines are N s late against the voice in Japanese, ..., so nothing was changed` (or `early`, or `are at another frame rate than the voice in ...`) | It is probably off by that much, but the plugin couldn't make sure. The part in the middle says why: words that match put the lines elsewhere, the audio in another language or other places in the video don't agree, the video has nothing to make sure with, it is too short to be clear, some pieces couldn't be heard, or lines would go before the start. Look at one spot in the video. If the subtitle is off by that much, use HolyArrs's Sync fix. |
| `its timing couldn't be checked by the voice alone (...)` | The brackets say why, and how many pieces were lost on the way to the server, if any. `too little speech was heard`: fewer than seven pieces hold enough. `no place stands out` or `no place within a minute stands out`: the lines fit nowhere, as with another film's subtitle, or one more than a minute off. `two frame rates fit it equally well`: mostly in short episodes. `parts of it are off by different amounts, or it belongs to another version`: as with a subtitle for another cut. `a part of it is right as it is`: a fix would have moved that part. Nothing was changed. Check it by eye, and use HolyArrs's Sync fix or look for another subtitle. |
| `the video is too short to check its timing by the voice` | It is under 18 minutes. |
| `its lines were N s late against the voice in ...` (or `early`, or `ran at another frame rate than the voice in ...`), in a `synced` line | It was moved to fit [when somebody speaks](HOW-IT-WORKS.md#subtitles-that-follow-the-original), as its words couldn't be compared. Look at one spot, best near the end: a small part that was right before can have moved along. HolyArrs can undo the fix (1.3.27 and newer). |
| `N of M windows couldn't be heard (...), so part of the film wasn't heard; no fix is sent for lines nobody heard` | The rest agree on a fix, but at the start, at the end or two in a row, pieces got no answer for the reason given: a damaged part of the video, or an upload the server refuses. The subtitle may be right there, so nothing is sent, and it isn't tried again by itself. Check that the video plays there, or look in the server's log for that upload, then use **Check now**. |
| `only N% of matched lines fit the fix (need ...)` | One shift doesn't explain enough of the lines. |
| `a frame-rate change needs N agreeing windows, has M` / `the frame-rate change improves the fit by only ...` | A frame-rate change looked possible but wasn't clear enough. |
| `the shift drifts steadily, ... a minute, as from a frame rate not tried, rather than changing at breaks` | A drift the plugin doesn't fix. |
| `maybe an odd speed, but ...; listening to N further windows`, and then `no odd speed: ...` | The subtitle looked as if it ran evenly too slowly or too fast, but the pieces heard weren't enough to be sure, also with up to six more. It was then checked as usual. [An odd speed](HOW-IT-WORKS.md#an-odd-speed) says what is needed. |
| `synced ...: ran N % too slowly` (or `too fast`) | The whole subtitle ran at a speed no usual frame rate explains and was put right with one change. HolyArrs can undo it like any other sync. |
| `offset N ms is over HolyArrs's ... ms limit` | HolyArrs's Sync fix takes at most 10 minutes. |
| `the fix would move N lines before the start` / `the breaks would move N lines before the start` | Often a subtitle with a recap the video lacks. |
| `parts of the video are heard at different shifts, as in a subtitle made for another cut; breaks are fixed only with word timings` | The subtitle looks made for another cut, and at least half the pieces came back with phrase timings only, which place breaks too roughly, so nothing is sent. A piece heard to place or confirm a break that has none (`... came back without word timings ...`), as when a server answers again without words after a crash, places no break either: the check is tried again later, as for a lost window. A server with word timings (see [Compatibility](../README.md#compatibility)) can fix it, or replace the subtitle with one for this cut. |
| `window N, before the first part, heard lines at ...` (or `after the last part`) / `the first N lines ...` / `the last N lines ...` / `end window at ... heard the last lines at ...` | With a break, the first or last lines would get a shift that a piece there didn't hear, or too many of them one that no piece heard. They may be right already, so nothing is sent; see [Another cut](HOW-IT-WORKS.md#another-cut). |
| `the first N lines, up to ..., were heard at ... ms, so they are right as they are, and no break could be placed after them; the fix would move them by ... ms, so it isn't sent` | The opening is right and the lines after it are not, but the place where that changes wasn't found. The fix would move the opening away from the speech, so nothing is sent; see [Another cut](HOW-IT-WORKS.md#another-cut). |
| `the first N lines, up to ..., were heard at ... ms, not at the first part's ... ms, and no break of their own could be placed; the fix would leave ... so it isn't sent` | The opening is heard at another shift than the lines after it, and the place where that changes wasn't found. Moving it with the rest would put too many lines wrong for what it fixes, so nothing is sent; see [Another cut](HOW-IT-WORKS.md#another-cut). |
| `break N: ...` (such as `break N: no line near it was heard at both shifts` or `break N: nobody was heard saying ... of the lines between ... and ... where they should be said, ...`) | A break between two parts couldn't be placed safely, so nothing is sent; see [Another cut](HOW-IT-WORKS.md#another-cut). This differs from the `... worth checking by eye` line below, which comes with a break that was sent. |
| `the line at ... was heard at ... but would move by ...` / `the line at ... was heard in the audio but would be left out at a break` | A heard line would end up wrong, so nothing is sent. |
| `it needs a shift of ..., but a machine translation isn't synced: ...` | A sync would stop HolyArrs from replacing the translation with a subtitle a person made. Nothing to do, unless you want to keep it: then re-time it with HolyArrs's Sync fix. |
| `only reported, as ... has the same subtitle file and is ... long, this video ...; the fix would be ...` (or `..., and whether both videos are as long can't be told; ...`) | Two videos of the title share this subtitle file, and a sync would change it for both. They don't have the same length, or the plugin couldn't read the other one's. Give each video a subtitle of its own, named like it, or use HolyArrs's Sync fix if it suits both. |
| `a person undid its Sync fix in HolyArrs (use HolyArrs's Sync fix to sync it by hand)` | HolyArrs's undo put it back; the plugin won't sync it on its own. |
| `doesn't fit the speech: it ends early: no lines after ..., and N of the M windows with speech were heard after that` | The subtitle stops before the speech does. See [Subtitles that don't fit the speech](HOW-IT-WORKS.md#subtitles-that-dont-fit-the-speech). |
| `doesn't fit the speech: it is too sparse: its lines hold N% as many words as were heard in M windows with speech` | Far too few lines for the speech: often a forced subtitle HolyArrs didn't mark as forced. Turn it down in HolyArrs if it isn't what you want. |
| `doesn't fit the speech: it doesn't match the speech: N% of the segments heard in M windows match one of its lines (wrong language, film or episode)` | The text isn't what is said. Turn it down in HolyArrs, or turn on **Turn down subtitles that don't fit the speech**. |
| `N% of the segments heard match one of its lines, so it doesn't follow the English audio that was heard; the title was made in Japanese and the video has that audio too, so the subtitle may follow that` | The subtitle probably translates the original, and the dub says it in other words. It's likely the right one if you watch the original, so it is neither turned down nor scored. The line also says what its timing looks like by the voice alone: before this part when nothing was changed, after it when the subtitle was moved. The rows from `its lines are mostly in step` on explain it. With `only N windows have ... matched lines` in between, few of the lines matched. |
| `...; turned down, so HolyArrs looks for another` | **Turn down subtitles that don't fit the speech** is on and HolyArrs turned it down; History shows it. |
| `left as it is: the Whisper server can't be reached, so no new one can be written` (after **Write again**) | Nothing was changed. Start the server, then press **Write again** once more. |
| `left as it is: its file changed since its check` (after a refresh button) | You or another program changed the file, so the plugin leaves it. Check the subtitle again to give it a new score. |
| `left as it is: its video changed since its check` (after a refresh button) | Another file took the video's place, such as a better copy, and the subtitle may fit that one. Check the subtitle again. |
| `left as it is: another video has the same subtitle file, and it may fit that one` (after a refresh button) | Turning it down would take it from both videos. Give each video a subtitle of its own, named like it, or turn it down in HolyArrs if it fits neither. |
| `left as it is: it only needed a sync, which wasn't made as another video had the same subtitle file. Once each has its own, check it again` (after a refresh button) | The text is right and only its timing is off. Give each video a subtitle of its own, named like it, then check this one again, and it is synced. |
| `left as it is: it may run at another speed than the video` (after a refresh button) | Most of the lines heard fit one even speed, so the text is probably right, but the plugin wasn't sure enough of the speed to change it. See [An odd speed](HOW-IT-WORKS.md#an-odd-speed). Turn it down in HolyArrs if you'd rather have another. |
| `left as it is: it was checked by what was heard of its video earlier. ...` (after a refresh button) | HolyArrs never takes a subtitle again that was turned down, so what was heard for another check isn't enough for that. Check the title again from its **More** menu: that hears the video anew. Then use the button. See [Heard once a day](HOW-IT-WORKS.md#heard-once-a-day). |
| `left as it is: its video's size and time couldn't be read when it was checked, ...` (after a refresh button) | The disk didn't answer just then, so the plugin can't tell whether the video is still the same. Check the title again from its **More** menu, then use the button. |
| `left as it is: it was checked again just now` (after a refresh button) | A check of the same subtitle ended after you opened the page. Reload the page and look at its new score. |
| `left as it is: it was checked by an earlier version, ...` (after a refresh button) | That version didn't note what the subtitle's file and the video were then. Check the title again from its **More** menu, then use the button. |
| `... (only reported: only a subtitle HolyArrs fetched from a site on its own, made by a person, is turned down)` / `(only reported: a subtitle that is only too sparse is never turned down)` / `(only reported: this check had to wait for room in the queue)` / `(only reported: another video has the same subtitle file, and it may fit that one)` / `(only reported: it may run at another speed than the video)` / `(check only: would turn it down)` | It wasn't turned down, for the reason given. |
| `... (turning it down failed: ...)` | HolyArrs refused, or failed just then. When it failed, the check is tried again by itself, after 30 minutes and then after 2 hours. If it refused, or the line ends up with `not tried again`, turn it down in HolyArrs by hand. |

Other sync lines:

- `word timing: ...; word times moved +0.17 s` (or `-0.15 s`, `+0.00 s`):
  how the server timed its words and how far they were moved. See [Timing:
  words or phrases](HOW-IT-WORKS.md#timing-words-or-phrases).
- `break N from ...: ... ms to ... ms (...; K lines between them
  unconfirmed)`: one break sent. With 5 or more unconfirmed lines a second
  line names the stretch, `... worth checking by eye`.
- `the lines from ... to ... may be ... s early; ...` (or `late`): the sync
  was sent, but the opening was heard at another shift than the lines after
  it, and no break could be placed between them. Most lines are better now;
  check those by eye. The status page and the report say the same.
- `checked by what was heard of this video less than a day ago`: another
  subtitle of the same video was checked before, so no sound was sent again.
  See [Heard once a day](HOW-IT-WORKS.md#heard-once-a-day).
- `N of M windows were lost (...)`: the connection, the server or the disk
  lost windows, or some came back without word timings while most had them
  (`N of M windows came back without word timings; they count as lost`). Too
  few were left, or part of the film wasn't heard. The
  sync is tried again later, up to two times, and never sent without them.
- `sync ...: HolyArrs answered 400: ... no space left on device` (or another
  disk or database error): HolyArrs couldn't save the fix. The sync is tried
  again later, up to two times. Free some space on HolyArrs's disk.
- `stopped at the time limit of ...`: see **Time limit per job** in
  [Settings](SETTINGS.md#time-limit-per-job).
- `waiting for the Whisper slot, held by ...`: another job is uploading;
  only one piece goes to the server at a time.

## Written subtitles

Subtitles written by 2.1.3 or an earlier version can miss a line or two at a
few places, where one 90-second piece ended and the next began. The update
leaves those as they are: choose this plugin's offer for the video again in
HolyArrs to have it written afresh.

| Log line | What it means |
| --- | --- |
| `queued to write from the audio (N waiting)` | HolyArrs picked the offer; it waits its turn. |
| `wrote N lines in K chunks; D segments dropped as not speech, F as filler at a piece edge` | Done. |
| `resuming at chunk N of about M ...` / `all N chunks reused from before` | A restart picked up the finished pieces. |
| `the video is damaged from A to B, so nothing is written there` | A part of the video file can't be read. The subtitle goes on after it. When more than a tenth of the video is like that, no subtitle is written. Check that the video plays there. If it doesn't, get the file again. |
| `N words heard in both chunks around T are in neither one's lines` | Whisper heard the speech at a cut between two pieces so differently the second time that some of it wasn't written. Look at the lines around that time. |
| `answered from a subtitle written before` | A finished subtitle was kept and served again. |
| `no subtitle written: heard almost no speech` | No lines were heard, or a video over 20 minutes gave fewer than 10. |
| `no subtitle written: heard almost no speech in ... on ..., and the video is the same` | The video was heard in full on that day. It is heard again 15 days after it, when HolyArrs asks, or before that once the plugin has another Whisper server address. A new model on the same server isn't noticed. |
| `no offer: the ... container is not supported yet (MKV and WebM are)` | Only MKV, MK3D and WebM are read. |
| `no ... offer yet from untagged track N: ...; it is being checked` | An untagged track is offered once a language check hears it. |
| `no ... offer: the ... track runs at N kb/s, too large to send` | The track is too large per second for a 64 MiB piece. |
| `language check of ..., track N: no language was sure enough ...; checked again after 168h0m0s` | The language check heard no clear language. It is tried again after 7 days, when a search asks for that track. |
| `language check of ..., track N: Whisper gave no answer in time; no more windows sent, and checked again after ...` | The server is stuck on it, or at work for another program and can't say so. It is tried again after 6 hours, and after a second time every 7 days. |
| `language check of ..., track N: ... the server is busy with a long job` | Another program's film came first. The next search asks again. |

## Still stuck

Open an issue at
[github.com/mandopatriot/HolySubtitles](https://github.com/mandopatriot/HolySubtitles/issues)
with the plugin's log lines for that title. Check them first for anything
you'd rather not share: some lines name the Whisper server's address.
