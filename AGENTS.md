# Instructions for coding agents

**Read `BUTTERCAMS_SPEC.md` first.** It is the source of truth for what
ButterCams is and how each part must work. Section 1 (the non-negotiable
rules) overrides convenience: any change that can block, slow or crash the
recording path is a bug.

Then read:

- `docs/DECISIONS.md` – choices already made where the spec left room. Add an
  entry whenever you make another one.
- `docs/IDEAS.md` – where ideas that are not in the spec go (rule 8: do not
  build them).
- `docs/API.md` – the REST contract. Existing endpoints never change.
- `docs/OPERATIONS.md` – the administrator's guide; keep it true.
- `docs/RELEASING.md` – versions and releases. **Every change merged to
  `main` must advance the version** in `release.json` and add its section to
  `CHANGELOG.md` (the `bump` command there does both); the "Release
  versions" check fails otherwise.
- `docs/V2_PLAN.md` – how v2, live view and timeline playback (spec section
  16), was built: order of work, code changes, tests. Its section 6 says
  what is done and what still has to be proven on the target server.

## Layout

| Path | What |
| --- | --- |
| `cmd/buttercams` | Sub-command dispatch and the `setup` helpers the installer calls |
| `internal/guardian` | The service: supervision, camera assignment, index owner, retention decisions, health |
| `internal/worker` | Recorder: camera state machine, RTSP sessions, fMP4 writer, hourly rollover |
| `internal/stream` | Shared by the recorder and the media process: packet fan-out, RTP → samples, the MP4 header |
| `internal/restream` | The loopback RTSP server inside each worker that offers main streams to the media process |
| `internal/media` | The media process: stream hub, live muxer and WebSocket, playback file server |
| `internal/mover` | Copy with verification, retention selection, deletes |
| `internal/onvif` | ONVIF for the camera form: WS-Discovery search and read-only device/stream queries (spec 11.4) |
| `internal/update` | Update center: GitHub release check, verified download, the `setup apply-update` helper (spec 11.5) |
| `internal/api` | HTTPS server, accounts and camera limits, handlers, event stream, reverse proxy to the media process |
| `internal/config`, `internal/index`, `internal/ipc` | config.json, SQLite index, JSON-lines messages |
| `internal/audio`, `internal/mp4meta`, `internal/naming`, `internal/logx` | G.711/G.726 → AAC, MP4 metadata and repair, file naming, logging |
| `internal/winsvc` | Everything Windows-specific, with stand-ins for other systems |
| `web` | React + Vite pages (settings, Live, timeline) and the MSE players in `web/src/player`, embedded in the binary |
| `test/simulator`, `test/chaos` | Camera simulator and chaos script |
| `installer` | Inno Setup script, build script and the service smoke test |
| `release.json`, `.release`, `CHANGELOG.md` | Version, release configuration and release notes |

## Working here

```
cd web && npm ci && npm run build && cd ..   # once, and after UI changes
gofmt -l cmd internal test                   # must print nothing
go vet ./... && GOOS=windows go vet ./...    # both must pass
go test ./...                                # unit + integration tests (a few minutes)
cd web && npm test                           # unit tests of the players
```

- The target is Windows, but the code builds and the tests run on Linux and
  macOS too. Keep it that way: Windows-only code lives in
  `internal/winsvc/*_windows.go` (and `internal/config/secret_windows.go`)
  with a matching `_other.go`.
- No CGO, no telemetry, no cloud services, nothing that must be installed
  separately (spec section 3).
- The recorder tests decode every file they produce with ffmpeg when it is
  installed; install it locally so you see playback problems before CI does.
- Workers and the mover never open the database; they talk to the guardian
  over stdin/stdout (`internal/ipc`). Nothing in `internal/api` may wait on a
  worker.
- Retention and cleanup may only touch files that are in the index and whose
  names match `internal/naming`.
- v2 (spec section 16) is built. Its rules for protecting the recorder are
  in 16.9 and still bind every change: all viewer work stays in the media
  process, the restream is the only v2 code in a worker, files are opened
  with `winsvc.OpenShared`, and the guardian only forwards.
- Every API route declares a `CameraRule` (`internal/api/server.go`); a
  route that names a camera must also be added to the table in
  `TestLimitedViewerIsFencedIn`.
- v3 and v4 (spec sections 17–18) are built on the hooks of section 15 and
  on v2. Do not start them without being asked.
