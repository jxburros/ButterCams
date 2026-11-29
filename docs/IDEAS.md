# Ideas outside the specification

Rule 8 of the spec: do not add features that are not in it; write ideas here.
Nothing in this file is implemented. Items already planned for v2–v4 in the
spec are not repeated.

## Recording

- **Checksum sidecars.** A rebuild cannot restore a file's SHA-256 (it is
  recomputed at the next copy). A small `<name>.sha256` next to each file
  would make a rebuilt index complete, at the cost of a second file per hour.
- **Bandwidth limit for copies.** The mover is bounded to four concurrent
  copies; a per-destination MB/s limit would help on slow WAN links.
- **Copy window.** Only copy to a destination during given hours (off-peak).
- **RTSPS.** Encrypted RTSP is already supported by the RTSP library; the
  camera form has no field for it.
- **More ONVIF** (spec 11.4 covers search and reading stream addresses):
  remember a camera's ONVIF port and endpoint address so a camera whose IP
  address changed is found again; set the camera's clock or sub stream
  codec over ONVIF; Media2 (`GetStreamUri` of ONVIF Profile T) for cameras
  that list H.265 only there; PTZ; ONVIF events as a motion source for v3.
- **Search other subnets** for cameras (unicast WS-Discovery or an address
  range scan).
- **16 kHz AAC.** The pure-Go AAC encoder only supports 44.1/48 kHz, so
  telephone audio is upsampled to 48 kHz. An encoder that supports 16 kHz
  would match the spec's wording and save a little CPU.
- **Per-camera staging folder**, to spread sixty cameras over several disks.

## Operations

- **MSI package** for deployment through Group Policy (the v1 installer is
  an Inno Setup executable; see `docs/DECISIONS.md`, decision 29).
- **Firewall rule follows the port.** Changing the web port on the System
  page does not update the Windows Firewall rule; it has to be done by hand.
- **Sessions that survive a service restart.** Sessions are in memory.
- **Password reset command** instead of deleting `users.json`.
- **Windows Performance Counters** for bitrate, queue length and free space.
- **Staging on two disks** with automatic fail-over when one fills or fails.
- **Configuration change history** in the UI (the last ten versions of
  `config.json` are already kept on disk).
- **Code signing** of `buttercams.exe` and the installer.

- **Scheduled update checks** (left out on purpose, decision 66), a
  notice on the Dashboard when an update exists, and installing at a chosen
  quiet hour.
- **Code-signed releases checked by the updater**, so a release published
  by someone else could not install.

## Web UI

- Sort and filter the camera table; show cameras per worker.
- A day overview per camera (24 bars with gaps) – part of the v2 timeline
  (spec 16.5).
- Dark theme.

## Live view and playback

- **WebRTC transport** for live view (lower latency, and it works on older
  iPhones). Left out of v2 on purpose; see `docs/DECISIONS.md`, decision 36.
- **HLS fallback** for browsers without Media Source Extensions.
- **Reverse playback.** v2 has frame step back and scrubbing only.
- **Snapshot wall for 25+ cameras**: one keyframe per camera every few
  seconds instead of moving video.
