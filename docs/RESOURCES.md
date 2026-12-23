# Resources

The manifest asks HolyArrs for these caps, all within its defaults, so
installing or updating never asks you to approve them. You can change them
for the plugin on its card under **Add-ons** (the **Plugins** page before
HolyArrs 1.4.0); yours always win.

| Limit | Set to | HolyArrs's default | Measured peak |
| --- | --- | --- | --- |
| Memory | 384 MiB | 512 MiB | 20.4 MiB |
| CPUs | 1 | 1 | 0.39 of a core |
| Processes | 64 | 256 | 11 threads |
| Open files | 256 | 1024 | 10 |

Measured on HolyArrs 1.3.32 with plugin 1.3.1, sampling the plugin's
process twice a second: a sync with two breaks and a transcription of a
45-minute episode (a 470 MB file with AAC 5.1 audio), against Whisper Pro
ASR's INTEL-WHISPER engine. Sync is the busy part for the processor: it
reads and matches; for a transcription the work is on the Whisper server.

What the memory holds: one answer from Whisper at a time while it is read
(at most 16 MiB), one piece of the video (at most 16 MiB), and a finished
subtitle (at most 8 MB, with its base64 copy while it is sent). A sync also
keeps the words of each window it heard until it is done: the 12 usual
windows, up to 12 more where pieces disagree, and the probes that place a
break. A 90-second window of real speech is a few hundred words, about
20 KB, so even 4 syncs at once (**Sync jobs at once**) keep a few MB. Only a
broken server answering with thousands of words per window could go past
the cap; HolyArrs then stops the plugin and starts it again. HolyArrs's
list of a title's subtitles is read whole, usually well under 1 MB; a show
of over a thousand episodes with dozens of subtitle tracks in each takes
about 20 MB, and one over 64 MiB is refused. The plugin
keeps its own memory target at 256 MiB, below the cap, so it collects
garbage well before reaching it.

The processor figure is for one job at a time. With **Sync jobs at once** above
1, syncs share the one core while they read and match, so each takes a
little longer; uploads to Whisper go one at a time either way. The
Processes limit counts threads, which Go adds while files are read.

The caps need cgroups v2 that HolyArrs may write to; in Docker's default
setup they are not applied, and the log says so at start.
