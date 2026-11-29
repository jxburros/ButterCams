# Decisions made while building ButterCams

The build specification (`BUTTERCAMS_SPEC.md`) is the source of truth. Where
it left a choice open, was ambiguous, or could not be followed to the letter,
the choice made is recorded here with its reason. When in doubt, the option
that best protects continuous recording was taken (spec, preamble).

Numbers quoted below were measured on the development machine (a 4-vCPU
Linux VM) with the camera simulator; they are not a substitute for the 72-hour
and 30-day runs on the target server (spec 14.3).

## Media

### 1. Audio conversion uses a pure-Go AAC encoder inside the worker

The spec asks for a pure-Go G.711 decoder plus AAC encoder, with a bundled
`ffmpeg.exe` as the fallback "if no reliable pure-Go AAC encoder exists".

**Choice:** `github.com/tphakala/go-aac` (a Go port of FFmpeg's AAC-LC
encoder), running inside the recorder worker. No `ffmpeg.exe` is bundled.

**Why:** it keeps ButterCams a single executable, and an in-process encoder
costs far less memory than one ffmpeg process per camera (sixty processes
would have put the 1.5 GB memory target at risk). Its output was checked
against an independent decoder: the tests decode it with ffmpeg and verify
content and timing, and the presentation times were confirmed to line up
(encoder delay of exactly one 1024-sample frame, accounted for in
`internal/audio`). A fault in the encoder cannot stop video: audio processing
is wrapped in panic recovery and any audio error drops audio for that
connection only.

**Things to know:**

- **Sample rate.** The encoder only supports 44.1 and 48 kHz, so camera audio
  (8 kHz, sometimes 16 kHz) is upsampled to **48 kHz** before encoding at
  32 kbit/s mono. The spec says "16 kHz … (or a sample rate matching the
  source)"; 48 kHz is a deviation forced by the library. The coded bandwidth
  is still limited to the source's (4 kHz for G.711), so no bits are wasted.
- **Encoder mode.** The "fast" quantizer search is used: about 0.5% of one
  CPU core per camera instead of 1.1%, for roughly 2 dB less signal-to-noise
  on telephone-band audio. One constant in `internal/audio/transcoder.go`
  (`aac.CoderFast`) switches it back.
- **License.** go-aac is **LGPL-2.1-or-later** because it derives from
  FFmpeg; the rest of ButterCams is MIT. That is fine while ButterCams'
  source is available to whoever receives the binary (they can rebuild with a
  changed go-aac). If ButterCams is ever shipped closed-source this must be
  revisited. See `THIRD_PARTY_NOTICES.md`.
- **Maturity.** The library is young (v0.7). If it proves unreliable on
  Garrett's cameras, the swap is contained: `internal/audio.Transcoder` is
  the only user, and the spec's ffmpeg side process can replace it there.

### 2. G.726 decoding follows the ITU standard, not FFmpeg, at 40 kbit/s

The G.726 decoder (`internal/audio/g726.go`) implements the ITU-T algorithm.
It is tested against FFmpeg's decoder for 16, 24, 32 and 40 kbit/s in both
bit packings. FFmpeg deviates from the standard in one constant at 40 kbit/s
(it leaks the zero predictor by 2^-8 where the standard says 2^-9); the test
sets that constant to FFmpeg's value to compare everything else, and the
shipped decoder uses the standard's value, which is what cameras implement.

### 3. Recording metadata is stored as standard tags, plus a close marker

The spec asks for the start time and camera in an MP4 `udta` box
(`buttercams:start`, `buttercams:camera`).

- They are written as iTunes-style free-form tags under
  `moov/udta/meta/ilst`, the form ffprobe, VLC and ExifTool display. A third
  tag, `buttercams:gap` (`0`/`1`), records whether the file started after an
  interruption.
- When a file is closed, a 128-byte `free` box (`buttercams:close=<reason>;
  dur=<ticks>`) and a standard `mfra` random-access index are appended. Both
  are ordinary boxes that players skip or use (VLC uses `mfra` for seeking).

**Why:** with these, the index can be rebuilt from the files alone with three
small reads per file instead of walking 3,600 fragments each, which is the
difference between minutes and hours over a network share. A file without
the marker is by definition one that was not closed cleanly.

### 4. A recording's end time is its start plus its video duration

The index stores `end = start + video duration`, to the millisecond, both
when a worker closes a file and when the index is rebuilt. That is what makes
"deleting the database and rebuilding gives an identical segment list" true.
`start` is the wall-clock time the file's first keyframe was received.

**Not restored by a rebuild:** the SHA-256 (a file cannot contain its own
hash). It is recomputed the next time the file is copied, and the copy is
still verified by reading it back. `protected` is always false in v1.

### 5. What counts as a keyframe

H.264: an IDR picture, or a picture following a recovery-point SEI (some
"smart codec" cameras never send IDRs after the first). H.265: IDR and CRA
pictures. Files and fragments start only on these.

### 6. The fragment writer

The initialization segment (`ftyp` + `moov`) is produced by the mediacommon
fMP4 package as the spec prescribes. The `moof` headers of the fragments are
written by ButterCams itself (`mp4meta.AppendFragmentHeader`, same layout as
mediacommon's), so that video data goes from the network buffers into the
file with one copy and no per-fragment allocation. With the library's
fragment writer the same data was copied three times, which cost about 40% of
the recorder's CPU. Measured for 60 simulated cameras at 4 Mbit/s each:

| | CPU, all processes | Memory, all processes |
| --- | --- | --- |
| Video only | 34% of one core (4.2% of an 8-core CPU) | 330 MB |
| Plus G.711 → AAC on all 60 | 71% of one core (8.9% of an 8-core CPU) | 420 MB |

### 7. UDP transport

With `transport: udp`, lost packets damage the pictures up to the next
keyframe. They are recorded as received; nothing is concealed or repaired.
TCP is the default for that reason.

## Recording behaviour

### 8. A feed refresh that succeeds late starts a `_b` file without a gap

When the second session is not ready by HH:00:15, the old session starts the
new hour's file (spec 6.5 step 4) and the refresh is retried at HH:05:00 and
every five minutes. When a retry succeeds mid-hour, recording moves to the
new session in a new `_b` file with `gap=false` and close reason
`hour_rollover`. The spec does not say what the file should be; a new file is
the safe choice because the two sessions have unrelated timestamps.

### 9. Single-session cameras

A camera is treated as single-session when the second session is refused
(connection refused, RTSP 453 or 503) **or** when the camera closes the first
session within twenty seconds of the second one starting to play. In the
second case recording continues on the new session with the gap marked.

### 10. Clock changes are detected per camera

Each camera compares wall-clock and monotonic time at every keyframe and four
times a second. A jump of more than five seconds closes the file at the next
keyframe with reason `clock_jump`, even when the jump crosses an hour
boundary (which would otherwise look like an ordinary rollover).

### 11. Recording names are never reused

A camera picks the first free name for the hour (`…`, `_b`, `_c` …) by
looking at the staging folder and at the names it used itself. Because files
leave staging once copied, the guardian also sends each worker the names in
the index from the last three hours whenever it (re)starts the worker. As a
last line of defence, a finished file whose name is already indexed is
renamed to the next free name before it is indexed. The integration tests
found the case this protects against: worker crash after the earlier file of
the same hour had already been copied and removed from staging.

### 12. State changes are reported at once

Workers send `camera_stats` every five seconds as specified, and additionally
at every state change, so the dashboard and the health check see a camera
leave the recording state within a second (rule 6).

### 13. The packet fan-out carries RTP packets

The fan-out of spec 15 carries the raw RTP packets with their timing; the
file writer (the only reader in v1) depacketizes them itself. This is what
the restream (spec 16.3) needs, so nothing has to change in the recorder later. The
file writer's queue holds 4,096 packets; if it ever overflows (a disk that
stopped), the dropped packets are counted, a warning is raised, and the
writer resynchronizes at the next keyframe.

## Storage

### 14. Copies are verified by reading them back

After copying, the mover reads the file back from the destination and
compares size and SHA-256 with what the recorder computed while writing. This
doubles the read load on the destination, but the staging copy is deleted
after verification, so the check has to be a real one.

### 15. Who decides and who deletes

The mover never opens the database (spec 4.1), so retention is split: the
mover measures free space (every five minutes and after each verified copy)
and reports it; the guardian, which owns the index, selects what to delete
(`internal/mover/retention.go`, pure functions with unit tests) and sends the
list; the mover deletes exactly those files and reports back. Only names
matching the ButterCams pattern are ever acted on.

**Disk-full rule.** "Act as if the cap were hit" (below 2% free) is
implemented as: treat the current usage as the cap, so the oldest 5% of what
ButterCams stores there is deleted.

### 16. Staging copies are removed as soon as every destination has the file

Not at the end of the hour. Holding them longer would keep up to an hour of
every camera in staging (about 100 GB for sixty 4 Mbit/s cameras) for no
benefit, since names are protected by decision 11.

### 17. Disabled and removed destinations

No copies are queued for a disabled destination, and disabling one cancels
its waiting copies, so staging is not held up by a destination nobody is
using. Saving any storage setting makes the mover retry failing destinations
at once instead of waiting out the retry schedule: someone probably just
fixed something. Removing a destination from the configuration forgets its copies in
the index; **the files on it are left alone**.

### 18. Changing the staging folder

Files recorded before the change stay where they are until they are copied or
removed. The previous folders are remembered in the database (`meta` table)
so those files can still be found, copied, downloaded and cleaned up.

### 19. Deleting a camera with its recordings

With "keep recordings" unticked, every indexed recording of the camera is
deleted from staging and from every destination; files of that camera that
finish copying in the following ten minutes are removed too. Nothing that is
not in the index is touched.

### 20. Index rebuild reconciles instead of replacing

`rebuild-index` (command and System page button) brings the index in line
with the files on disk. On an empty database that recreates everything. On a
live one it is safe while recording continues: files being written and rows
changed after the scan began are left alone, copies still waiting stay
queued, and what the index says about a destination that could not be
reached is kept. Staging files that still belong on a destination are queued
again, which restores the copy queue after the database was lost. The index
is also rebuilt automatically when the database file is missing or fails
`PRAGMA quick_check` at start-up.

Rows of recordings that no longer exist anywhere are removed from the index a
day later, so the database does not grow without bound.

The database has the tables and indexes of spec 10.5 plus one more index,
`idx_copies_destination_state`, which keeps the per-destination usage, queue
and retention queries fast once there are hundreds of thousands of rows.

### 34. Copies that fail together count as one failed attempt

Up to four copies run at once. When a destination goes away they all fail
within moments of each other. That is one failed attempt for the retry
schedule of spec 7.3 (30 s, 1, 2, 5, 10 min), not four: otherwise a short
outage would jump straight to the five-minute wait. Each of those copies
still reports its failure, with the same attempt number.

## Guardian

### 21. Children are put in the Job Object right after they start

The guardian creates a kill-on-close Job Object and assigns each child to it
immediately after starting it; the guardian itself stays outside. (Putting
the guardian inside would terminate it when the handle is closed at shutdown,
which the service manager would treat as a crash.) The few microseconds
between start and assignment are covered by a second mechanism: a child
exits by itself when its stdin closes, which happens when the guardian dies.

### 22. Worker assignment

Cameras are assigned in configuration order, six per worker, at start-up.
While running, assignments never move: a new camera takes the first free
slot, a deleted one leaves a free slot, and a worker left without cameras is
stopped. So a change only ever touches one worker.

### 23. Health check details

- The first check runs ten seconds after start, then every sixty seconds.
- A failing destination raises a Warning once its queue is two hours old
  (check 5 of spec 10.1). Before that it shows as `retrying` on the
  dashboard and in the Events list without changing the overall status.
- The on-disk watchdog (10.2) acts in two steps: the first time a recording
  file has not grown, the camera is reconnected; if it still has not grown at
  the next check, its worker is restarted.
- A camera whose worker stopped reporting counts as not recording.

### 24. Configuration recovered from a backup

When `config.json` is unreadable, the newest readable backup is used, the
unreadable file is kept as `config.json.unreadable-<time>`, and the status is
Critical until an administrator saves the settings once (any change), which
confirms them.

## Web UI and API

### 25. Where accounts live

User accounts are stored in `<dataRoot>\users.json` (argon2id hashes), not in
the database and not in `config.json`: the database can be deleted and
rebuilt from the recordings, and a configuration export must not carry
logins. Sessions are kept in memory; a service restart signs everyone out.

Password hashing uses argon2id with OWASP's minimum parameters (19 MiB, 2
passes) and runs one hash at a time, so a burst of login attempts cannot take
resources from recording. Passwords need at least eight characters.

### 26. Additions to `config.json`

`logging.retentionDays` (default 14) was added, because the System page must
be able to change log retention and the v1 schema had no place for it.

### 27. API additions

Needed by the pages of spec 11.2 and not in the table of 11.3:
`GET /auth/session`, `GET|POST|PUT|DELETE /users`, `POST /system/certificate`,
`GET /system/config/export`, `POST /system/config/import`,
`POST /cameras/import`, `GET /recordings/cameras`. The full contract is in
`docs/API.md`.

Camera statistics include `lastPacketAgeSec` and `reportAgeSec`, measured on
the server, so the dashboard shows correct ages even when the viewing PC's
clock is wrong.

### 28. Changing the port or address

The listener moves about one second after the request was answered. If the
new address cannot be used (port taken), the previous one is restored and a
Critical event is recorded. A new certificate takes effect immediately
without restarting the listener.

### 28a. Look of the settings page

Black, white and butter yellow; orange, red and blue only mark states, and
every state also has a text label. Headings use Bricolage Grotesque, text
Instrument Sans and paths and numbers Martian Mono (all SIL OFL). The fonts
come from the `@fontsource` npm packages and are bundled into `web/dist`, so
the page loads nothing from the internet (spec section 3).

### 28b. Live page before live video

The owner asked for the Live page now. It shows the live view grid (layouts
1, 4, 9 and 16, saved camera views, click a tile for one camera), but without
video: the live engine and the local restream do not exist yet, so each
tile shows the camera's recording state from `GET /cameras`, refreshed every
5 s, and says plainly that live video is not in this version. Saved views are
kept in the browser's `localStorage` (one list per browser), so v1 needs no
change to `config.json` or the API. When v2 adds video (spec 16), the views
move to the server and the tiles play the sub stream.

## Installer and tooling

### 29. Inno Setup instead of WiX

The spec prefers a WiX v4 MSI and allows Inno Setup. The installer needs a
Test button for the destination, disk-space and system-drive warnings,
account selection with "Log on as a service", and a keep-or-remove question
at uninstall. In an MSI each of these needs a native custom-action DLL; in
Inno Setup they are a few lines of script that call `buttercams.exe`. All
system changes are done by `buttercams.exe setup …` sub-commands (written in
Go, exercised on a real Windows machine in CI); the wizard only collects
answers. Passwords are passed to those commands through environment
variables, not on the command line.

### 30. `setup` sub-commands

`buttercams.exe setup init | install-service | uninstall-service |
test-destination` are not in the spec's list of sub-commands. They exist so
the installer has no logic of its own.

### 31. Development on Linux and macOS

Everything except the Windows integration (service manager, Job Objects,
Event Log, DPAPI, WNet, registry, firewall) also builds and runs on Linux and
macOS, with small stand-ins in `internal/winsvc/*_other.go`. This is for
development and CI only. **On those systems passwords in `config.json` are
not encrypted** (there is no DPAPI) and the guardian says so in its log.

### 32. Camera simulator

`test/simulator` is a small Go RTSP server built on gortsplib (the spec
allows MediaMTX or a Go server). It serves embedded sample streams and has
switches for every case in spec 14.1, plus hooks the tests use to stall a
stream, drop its sessions or refuse new ones.

### 33. Testing the hourly rollover

The hour length is a constant (`naming.SegmentDuration`), as required. The
worker's wall clock is injectable in tests only, so the rollover tests start
"thirteen seconds before the hour" instead of waiting for one.

## Roadmap and v2 design

These were decided when live view and timeline playback were made the next
phase. Nothing in this section is built yet; `docs/V2_PLAN.md` has the build
order.

### 35. Live view and timeline playback are v2

The spec planned them last (v4), on top of the extension host, the restream
and the export process of the alerts-and-motion version. The owner wants to
watch cameras before anything else, and the Live page already exists without
video (decision 28b). The versions are now: v2 live view and timeline
playback (spec 16), v3 alerts, clip export and motion detection (17), v4 AI
object detection (18). Section numbers 16–18 changed with them.

What moved with it: browsing and in-browser preview of recordings (old "clip
access") are part of the v2 timeline. What stayed behind: trimmed exports and
protection (v3), event search (v3, with the first events worth searching),
AI filters (v4). v2 needs nothing from v3 or v4.

### 36. Fragmented MP4 over MSE instead of go2rtc and WebRTC

The spec named go2rtc with WebRTC and an MSE/HLS fallback.

**Choice:** the media process sends fragmented MP4 over a WebSocket (live)
and byte ranges over HTTP (playback); the browser plays both through Media
Source Extensions. No go2rtc, no WebRTC.

**Why:**

- The recorder already depacketizes RTP and writes fMP4 with code ButterCams
  owns. Live view is that muxer with one fragment per frame.
- One port, one certificate, one login. WebRTC needs UDP ports, a firewall
  rule and address negotiation, and does not pass through a plain HTTPS
  tunnel; go2rtc brings its own web server and API, which would have to be
  hidden behind ours and know nothing of our users or camera permissions.
- H.265 plays through MSE wherever the browser can decode it. Over WebRTC it
  mostly does not.
- Timeline playback needs MSE anyway, so the page has one kind of player.
- Latency of 0.3–0.8 s on a LAN meets the target of under 1 s.

**Cost:** iPhones before iOS 17.1 have no MSE and cannot watch. WebRTC stays
possible later (`docs/IDEAS.md`).

### 37. A separate media process

Live and playback serving could have lived in the guardian, which already
serves downloads. It is its own supervised process (`buttercams.exe media`)
instead: the guardian supervises everything else and must stay small and
idle, and a viewer-facing component is where load spikes and parsing bugs
are most likely. The guardian keeps the login, the permission check and the
index queries, and forwards the bytes.

### 38. The media process connects to sub streams itself

The spec had each worker connect to its cameras' sub streams and re-serve
them. Instead the media process opens sub streams directly, on demand. The
recorder process then has nothing to do with sub streams: a sub stream that
stalls, floods or crashes its reader cannot touch a recording, and the live
grid needs no change to the worker. Main streams still come only through the
worker's loopback restream, because a second main-stream connection could
take the session the hourly rollover needs. From v3, extensions read both
from the media process (spec 17.2).

### 39. The browser assembles playback; the server keeps no state

The spec said the server "serves a continuous fMP4 stream across segments".
Instead the browser fetches each file's index and byte ranges and joins them
in its own buffer. Seeking, speed changes and several viewers then cost the
server only range reads, and there is no per-viewer session to leak or to
lose when the media process restarts. The result on screen is the same:
playback across hour files without a seam.

### 40. Thumbnails are decoded in the browser

"Generated from keyframes on demand and cached" would need a video decoder
on the server, which rule 2 and the no-CGO rule exclude. The server cuts one
keyframe out of the file as a tiny complete MP4; the browser decodes it and
caches the picture.

### 41. Saved views: each user's own, plus shared ones from Admins

The owner's answer. A user's own views are stored with the account in
`users.json`; shared views are stored in `config.json` (`live.views`), so a
configuration export carries the shared ones and no personal ones. "Share"
copies an Admin's view into the shared list; the copies are independent
afterwards.

### 42. The hourly rollover does not freeze live view

The owner asked to avoid the freeze if possible. The worker's restream serves
each RTSP session as its own stream and reports when a camera's second
session starts; the media process connects to both and switches viewers at
the new session's first keyframe. The switch logic is in the media process,
so the worker gains one message and a session filter, nothing that looks at
video. When the notice is missing, live view resumes at the next keyframe as
it would after any reconnect.

### 43. Browsers, phones and `hvc1`

The owner watches in Chrome and Safari, on Windows, iPhone and Android. Those
are the acceptance targets; Edge and Firefox are expected to work. iPhones
need iOS 17.1 (the first with `ManagedMediaSource`); older ones get a message
(decision 36). Because Safari plays H.265 only with the `hvc1` sample entry,
H.265 recordings are written that way from v2 on. Phone-size screens show at
most four live tiles per page.

## Releases

### 44. Releases use the shared release infrastructure

The owner asked for a Windows executable and a release pipeline built the
way JX-Holdings-LLC/release-infrastructure does it. A release is started by
hand and carries the installer, `buttercams.exe` on its own (it was only
inside the installer before) and a checksum file. The toolkit's defaults are
kept: tags `v<version>`, the `standard` security profile, and a version
advance with a changelog section for every change to `main`. The first
version is 1.0.0, the number the installer already used. `version.go` keeps
a `-dev` suffix so a build that did not come from CI or a release says so.
The service smoke test moved from the CI workflow to `installer\smoke.ps1`
so the release build runs the same one. Nothing is code-signed (no
certificate), and there is no self-update: spec section 3 rules out cloud
services, and an upgrade is running the new installer. See
`docs/RELEASING.md`. (Changed in 2.2 at the owner's request: decision 66.)

## v2 as built

Choices made while building live view and timeline playback (spec section
16), where the spec and `docs/V2_PLAN.md` left room.

### 45. `internal/stream` holds what the recorder and the media process share

The plan moves the packet processor out of the worker. The fan-out
(`Fanout`, `Reader`, `Packet`) and the builder of the MP4 header
(`stream.InitSegment`) moved with it, because the restream and the live muxer
need the same types and the same header. The move renamed fields to exported
names and changed nothing else; the recorder tests were adjusted for the names
only.

### 46. `hvc1` is set by renaming the sample entry

The MP4 library writes H.265 with the `hev1` sample entry. `InitSegment`
renames it to `hvc1` in the bytes it returns: same length, and correct because
all parameter sets are in the header (the recorder starts a new file when they
change). The H.265 recording test checks the entry and still decodes the file
with ffmpeg.

### 47. What a Viewer with a camera limit sees

- Lists (cameras, recording cameras, saved views, the `cameras` event) are
  filtered to the user's cameras.
- A request that names another camera gets `403 forbidden`. A request that
  names a segment of another camera gets `404`, exactly like a segment that
  does not exist, so segment ids cannot be probed.
- **Events and health reasons:** only those that carry one of the user's
  cameras. System-wide events and reasons (a worker restarted, a destination
  failing) are hidden from limited Viewers, because their text often names
  cameras ("Cameras affected: …"). The overall status is still shown.
- The limit is read from `users.json` on every request, so changing it takes
  effect at once, also for sessions and event streams that are already open.
- Every route is registered with a `CameraRule`. `TestLimitedViewerIsFencedIn`
  walks the route list as a limited Viewer; a new route that names a camera
  fails the test until it is added to its table.

### 48. Saved views never block a camera change

Deleting a camera removes it from the shared views (in `Normalize`), instead
of rejecting the configuration. A user's own views are stored as saved and
filtered when read: cameras that no longer exist, or that the user may no
longer see, are left out. Saving one's own views is the only change a Viewer
may make besides signing out.

### 49. Tokens between the guardian, the media process and the workers

- The media process starts listening only after its first `assign_media`,
  which carries the token for that run; the guardian makes a new token every
  time it starts the process. A request without it, or not from 127.0.0.1,
  gets 403.
- The workers' restream uses one token per guardian run, sent in `restream`
  and passed to the media process in `assign_media`. Clients present it as
  the RTSP password of the user `buttercams`.
- The guardian removes `Cookie`, `Origin`, the CSRF header and any
  `X-ButterCams-*` header from a proxied request before adding its own, so a
  browser can neither hand its session to the media process nor name a file.

### 50. How file paths reach the media process

For `/segments/{id}/play/…` the guardian resolves the segment to its candidate
paths, nearest first, and sends them in the header `X-ButterCams-Paths` (a
JSON list, base64). For the file being recorded it sends the `.part.mp4` path
first and the closed name second, in case the file is closed at that moment.
Network shares that need credentials are connected by the guardian (at most
once a minute per destination, waiting at most 3 s); the connection belongs to
the logon session, so the media process can open the file without ever
holding a password for a destination.

### 51. The sub stream is tested after the main stream

"Test connection" closes its main-stream sessions before it connects to the
sub stream, so a camera with a low session limit is not reported as refusing
its sub stream for the wrong reason. The price is a longer test (a few
seconds more).

### 52. The media process and health

A media process that has been down for two minutes is a Warning
(`media_down`), never Critical. Its restarts are recorded as `info` events
(`media_restarted`); a restart loop as a warning. It is restarted at once
when it uses more than 1 GB, without waiting for the hour as workers do,
because viewers simply reconnect.

### 53. This is version 2.0.0

Live view and timeline playback are "Version 2" in the spec, and the
configuration file changes its schema, so the release version moves from
1.0.0 to 2.0.0.

### 54. The restream inside the worker

- The camera goroutine only publishes its list of live sessions (one atomic
  store) and, when a session is new, sends `restream_session`. It never calls
  into the restream. The restream's pump notices that a session ended by
  looking at that list every 250 ms, so a client of an ended session is
  disconnected up to 250 ms late.
- One pump goroutine per camera, running only while a client plays. It copies
  the RTP header before writing, because the RTSP server stamps its own SSRC
  on packets and fan-out packets are read-only.
- A client that stops reading is disconnected at the first write error, not
  waited for. `restreamDropped` therefore rises only when the pump itself
  falls behind.
- A second client for a session is refused with 503 at DESCRIBE already.
  After a pump panic the camera answers 404 until its next session; the event
  is `restream_failed` (warning).
- `restream_session` is sent only while the restream is on, so
  `live.mainStream: false` leaves no trace in a worker. A repeated identical
  `restream` message answers with the same port; a new token starts a new
  server.
- "The file is identical with a viewer attached" is tested by comparing the
  frame table (times, durations, sizes, flags) of a camera with a stuck
  restream client against an unwatched camera recording the same stream.

### 55. The live muxer and the stream hub

- **Audio rides in fragments of its own.** Video fragments are the same for
  every viewer; audio goes in audio-only fragments after each video frame,
  only to viewers who asked for it. There are two initialization segments
  (video, video with audio).
- The G.711/G.726 converter of a main source is created with the first
  listener and dropped with the last. A viewer who wants sound is held for
  the moment it takes to build the audio header rather than started silent,
  because a browser cannot add a track to a playing source buffer.
- A frame's duration is predicted from the previous interval, so no frame
  waits for the next one. The live timeline never has a hole: after a
  reconnect, a jump or a change of session it simply continues one frame
  later, and a reconnect with the same parameters sends no new `init`.
- Headers change only at a keyframe. A viewer whose queue overflowed gets the
  header again at the next keyframe.
- The 2 s limit of a viewer's queue is the age of its oldest message, not
  seconds of video: a new viewer legitimately receives a whole keyframe
  interval at once. The pictures kept for new viewers are capped at 24 MB.
- Retries: main stream every second; a sub stream with the recorder's
  backoff; a wrong password, path or codec on a sub stream every 30 s.
- A make-before-break switch is given up after 20 s without a keyframe.
- A sub stream can be watched even when recording is switched off for the
  camera. `audio=1` on a sub stream is ignored.

### 56. The playback file server

- A chunk runs from one keyframe-fragment to the next; fragments that do not
  start with a keyframe belong to the chunk before them.
- Index times are milliseconds with three decimals, so the player can get the
  exact 90 kHz tick back and join files without a hole.
- The index also carries `videoMime`, and `/play/keyframes` takes `init=1`:
  keyframe-only fragments hold no audio, and appended to a buffer that
  expects audio they stall playback, so keyframe mode plays in a video-only
  source of its own.
- A `.part.mp4` path is treated as growing whatever the request says. A
  handle opened on it keeps working after the rename at close.
- One shared handle per file, closed 30 s after its last use. The read budget
  (40 MB/s) allows a burst of a quarter second, so a seek is answered at once.
- H.265 files recorded by v1 keep `hev1` in their MIME string: Chrome plays
  them, Safari is told it cannot and offers the download.
- **The hourly seam.** About half the time the old file ends with the same
  keyframe chunk the new file starts with, because both sessions delivered
  it. The rule (in the stitch test and in the player): when the old file's
  end overlaps the new file's start by more than half a frame, the old file's
  trailing chunks from (new start − one frame) on are left out, and the new
  file is placed exactly at the end of what was kept.

### 57. The Live page

- Every `init` message starts a fresh `MediaSource`; a parameter change
  blinks once.
- A WebSocket that is refused tells the page nothing, so the player asks the
  same address with a plain request to read the reason for the tile.
- The player holds 1.1× until it is under 0.5 s behind, and trims its buffer
  to 10 s once 14 s are buffered. A backlog of 8 MB in the page reconnects.
- A tile prefers the sub stream, then main; the single view prefers main,
  then sub. A stream the browser cannot play is not tried again for that
  tile.
- Every view pages when it holds more cameras than its layout. The selected
  view and the layout of "All cameras" stay per browser.
- Importing version 1's views merges them into the user's own; declining
  also counts as handled. "Share with everyone" copies a view to the shared
  list and keeps the own one.
- The sound button appears only for cameras whose recorder reports audio.

### 58. The timeline player

- Files are placed as a chain anchored at each seek; a seek outside the
  buffer rebuilds the chain. A file after a gap is placed 5 s later on the
  player's own timeline and the gap is jumped.
- Times are shown in the browser's time zone, and a day runs from local
  midnight to local midnight there (23 or 25 hours on clock-change days).
  When the server's offset differs, the page says so.
- Above 4× the player switches to keyframe mode when the browser drops more
  than a quarter of the frames, and stays there until the speed is lowered.
- Scrubbing starts on the first pointer move (a plain click just seeks) and
  seeks at most every 150 ms.
- In synchronized playback the first camera drives the clock. Corrections
  stop when a player is within a quarter of the 150 ms tolerance.
- The mouse wheel zooms the timeline; Shift+wheel pans it.
- Thumbnails come from the first camera, one picture per 2 s of recording.

### 59. Messages to the guardian never wait

Spec rule 1 forbids anything blocking the recording path, and a worker's
messages (`segment_opened`, `segment_closed`, events) are sent from the
camera goroutines. A guardian that is slow to read (a long database
transaction, an index rebuild) would fill the pipe and block them. So:

- The worker sends through an outbox: messages that must all arrive keep
  their order in a queue; statistics and heartbeats are coalesced (only the
  newest is kept), so the queue cannot grow without bound. One goroutine
  writes the pipe; the worker flushes it for up to 3 s before it exits.
- The guardian reads each child's output on one goroutine, which only notes
  that the child is alive, and handles the messages on another, in order.
  While the reader waits for the handler, the heartbeat check does not blame
  the child: the delay is the guardian's own.

### 60. Deleting a camera with its recordings, then adding it again

A camera deleted with "keep recordings" off is purged; files it closes late
are purged too. A camera added again under the same id must keep what it
records, so a purge covers files that started before the deletion, and any
file while the camera is still deleted (its worker may start one more before
the removal reaches it).

### 61. Destinations may not share folders

Two destinations in the same folder, one inside another, or one in or
around the staging folder would count one file as two copies, and retention
on one would delete the only copy the index still lists elsewhere. A change
that brings in such a folder is refused. A configuration that already has
one (made by an earlier version) still loads and records: refusing it at
start-up would stop recording, so it is shown as a Warning on the Dashboard
instead. Paths are compared after removing trailing
separators, with `/` and `\` alike, and without case on Windows and for
shares.

### 62. Oversized RTP packets in the restream

The RTSP server library sends packets of at most 1472 bytes, while cameras
streaming over TCP may send larger ones (the recorder takes them as they
are). At the first oversized video packet of a mount, the restream starts
repacking that mount's video: access units are reassembled and packed again
with the server's packet size, keeping the timestamps. Oversized audio
packets, which are rare, are skipped. The camera's packets are never
changed; this runs in the restream's pump goroutine, not the camera's.

### 63. Live viewers and access that changes

A WebSocket is checked once, at the handshake. An open live stream checks
every 3 s that its session still exists and may still see the camera, and
closes otherwise, like the event stream does with its session. Copy errors
of destinations name files, and so cameras: a Viewer limited to some
cameras gets a generic text instead.

### 64. Joining a stream with a large group of pictures

A viewer that joins gets the pictures since the last keyframe at once. Those
are slices the source keeps anyway, so they may exceed the viewer's queue
limit (4 MB) once, up to the size kept; the normal limit applies from its
first write. Without this, a 4K stream with long keyframe intervals showed
a new viewer nothing until its next keyframe.

### 65. ONVIF is read-only and saves nothing

Added at the owner's request (spec 11.4). ONVIF only fills in the camera
form: the recorder keeps using the saved RTSP address, so a camera whose
ONVIF is broken or switched off records exactly as before, and nothing new
is stored in `config.json`. The calls are Media (Profile S) only, which
every ONVIF camera answers; Media2 is left out (docs/IDEAS.md).

- WS-Security password digest is sent on every call, with the camera's
  time from `GetSystemDateAndTime`, because many cameras refuse tokens
  that are minutes off. HTTP digest is answered when a camera asks for it.
  Basic authentication is never used.
- Camera HTTPS certificates are self-made, so they are not verified; the
  password is never sent in clear either way.
- A stream address of `0.0.0.0` or loopback, which some cameras report, is
  replaced with the address the camera was reached on. Credentials inside
  a reported RTSP address are dropped.
- A suggested sub stream must share the main stream's host and port,
  because the configuration only has a sub stream *path*.
- Discovery sends two Probes (types `NetworkVideoTransmitter` and
  `tds:Device`, each twice) from each IPv4 interface with
  `golang.org/x/net/ipv4` choosing the interface, and keeps answers whose
  `RelatesTo` names one of them. It only listens; no port is opened for
  long. Windows Firewall allows the unicast answers to a multicast request
  by default.
- "Cameras at this address" matches by host only; an NVR with several
  channels shows all its cameras.

### 66. The update center: on request only, through a helper

Added at the owner's request (spec 11.5). It lifts the "no self-update" of
decision 44 and makes GitHub the one outside service ButterCams talks to.
The owner chose one-click install, contacting GitHub only when asked, and
stable releases with previews as an option.

- **No automatic checks.** Many recorders sit on networks without
  internet, and a timer that calls out is the kind of surprise spec 3
  forbids. The last check is kept in memory only.
- **The installer, not a file swap.** The installer already knows how to
  upgrade (stop the service, replace the program, migrate, restart, keep
  the service account). Replacing `buttercams.exe` from inside the running
  service would duplicate that and cannot replace a running file.
- **A helper outside the service.** The installer stops the service that
  started it, so the service cannot wait for it. A copy of
  `buttercams.exe` runs `setup apply-update`, started with
  `CREATE_BREAKAWAY_FROM_JOB | DETACHED_PROCESS` (without breakaway when a
  job forbids it), so the service's kill-on-close job does not take it
  down. It runs from `<dataRoot>\updates` so the installer can replace the
  installed program. Windows restarts a service only after a crash, not
  after the clean stop the installer makes, so the helper starts the
  service again afterwards whatever happened.
- **Trust.** Files are not code-signed (decision 44), so the checks are:
  HTTPS to GitHub hosts only (`github.com`, `api.github.com`,
  `*.githubusercontent.com`), the release's `SHA256SUMS.txt`, and GitHub's
  asset digest when the API gives one. This protects against a broken or
  altered download, not against someone who can publish releases in the
  repository; signing would.
- **Versions.** Semantic versions; a pre-release is older than its release,
  and a `-dev` build is older than the release of the same number. A
  preview is offered only when `updates.includePreview` is set, and a
  release's `prerelease` flag must agree with its version.
- **The result after the restart.** `pending.json` records what was
  started; the helper writes the installer's exit code to `result.json`.
  At start, an update that may still be running (no result yet, under an
  hour old, old version) is left alone, because Windows may restart the
  service while the installer works.
- Only the newest version found by the last check can be installed, and
  only when it is newer: no downgrades and no reinstalling from the page.

## Not verified here

The build environment was Linux without a Windows machine. These parts are
compiled and vetted for Windows and exercised by the Windows CI job, but were
not run by hand on a server: the installer wizard, Windows Media Player
playback, UNC shares with credentials, DPAPI, the Event Log, and the
long-running acceptance criteria of spec 14.3 (72 h with 60 cameras, 30-day
soak, Garrett's real cameras, DST on a real system clock).

The Release workflow has not been run: the version checks, the Windows
cross-build and the collection and verification of the release files were
run locally with the toolkit, but the hosted run (Inno Setup, smoke test,
draft, publication) happens for the first time when it is dispatched. Use
the dry run first.

### Update center (2.2)

Tested on Linux against a fake GitHub (check, verification, helper start,
result after a restart) and with the real release list (check and UI).
Not run on Windows: the silent installer started by the service as Local
System, the helper surviving the service's stop, the helper starting the
service again, and an update with a custom service account. Try it on a
test server first, from 2.2.0 to a later version.

### ONVIF (2.1)

Tested against the simulator's ONVIF device (`camsim --onvif-port`), which
implements WS-Security and HTTP digest independently of the client, and a
real multicast search on Linux. Not tried: real cameras of any brand,
Windows Firewall with the service account, servers with several network
cards.

### Version 2

Built and tested on Linux with the camera simulator, ffmpeg and headless
Chromium (H.264 only; that Chromium has no H.265 decoder). Still to be
verified, none of it run here:

- **Windows:** below-normal priority of the media process; the hourly
  rename, staging cleanup and retention while a file is being played
  (`OpenShared` is tested by the Windows CI job, the three scenarios through
  the media process are not); playback from a network share with
  credentials; the new chaos actions (`kill-media`, `pin-media`, `viewers`).
- **Browsers and devices:** Safari on Mac and iPhone (`ManagedMediaSource`,
  the iOS-before-17.1 message), Chrome on Android, touch gestures on real
  screens, full screen, H.265 playback and the fallback when a browser
  cannot play it, sound in a real browser.
- **Endurance and load (spec 16.10, 16.11):** 16 tiles for 8 hours, 4 tiles
  on a phone for an hour, 20 viewers, 24 consecutive hour files in the
  browser, media process CPU and memory with 60 sub streams, recorder CPU
  with viewers, both clock-change days on a real clock, Tailscale.
- **Real cameras:** sub stream paths per brand in `docs/OPERATIONS.md` are
  the documented ones of those brands and were not tried; UDP sub streams;
  cameras that send AAC as LATM.
- **The live session switch at the top of the hour with the real restream
  and the real hub together.** Each side is tested against a stand-in
  (`restream_test.go` with a plain client, `live_main_test.go` with the
  simulator).

