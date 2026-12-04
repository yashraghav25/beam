# beam

Phone → Windows laptop, zero-click. Share text from Android; it is already on the laptop clipboard when you press Ctrl+V. Files land in a folder.

Status: **v1.5**: **packaging**: reproducible release zips, `beam install` / `beam uninstall`, and an opt-in "Start with Windows" (SETUP §7, [docs/RELEASING.md](docs/RELEASING.md)). Since v1.4 a **tray icon with notifications** (SETUP §6). Since v1.1 beam speaks **HTTPS with a pinned self-signed certificate** (switching your shortcuts: [docs/SETUP-v0.md §4](docs/SETUP-v0.md)). v0's exit criteria are measured with `beam stats` ([docs/M5-RESULTS.md](docs/M5-RESULTS.md)). Built so far: `POST /v0/text` puts shared text on the Windows clipboard (one OS-thread-locked worker with its own hidden window, raw Win32, retry while another app holds the clipboard, 503 after 2 s). With `X-Beam-Sensitive: 1` the text stays out of Win+V history and cloud clipboard and is cleared after 30 s if it's still there. `POST /v0/file` streams files into `Downloads\beam` (raw or multipart, SHA-256 verified, never overwrites, nothing half-written ever visible). Zero third-party dependencies. M0 baseline: [docs/M0-RESULTS.md](docs/M0-RESULTS.md).

## Run it (Windows, from the repo root)

```
go test -race ./...          # needs cgo for -race; plain `go test ./...` also works
go build -o beam.exe ./cmd/beam
.\beam.exe                   # first run creates %AppData%\beam\config.json with a new token
.\beam.exe token             # prints the token (the only place it is ever shown)
.\beam.exe token rotate      # new token; update the phone shortcuts and restart beam
.\beam.exe fingerprint       # TLS certificate fingerprint to pin in each shortcut (public, not secret)
.\beam.exe -insecure-http    # plain HTTP, only while migrating shortcuts
.\beam.exe -no-tray          # no tray icon / notifications
go build -ldflags "-H=windowsgui" -o beam-tray.exe ./cmd/beam   # no console window (SETUP §6)
.\beam.exe install           # per-user install: Start menu, Settings > Apps, firewall rule (one UAC prompt)
.\beam.exe uninstall         # undo it (add -purge to also delete settings/token/certificate)
.\beam.exe autostart on|off  # opt-in "Start with Windows" (also a tray menu item); off by default
.\beam.exe version
go run ./tools/release -version vX.Y.Z   # reproducible release zip + SHA256SUMS (docs/RELEASING.md)
.\beam.exe -log-file m5.jsonl   # also write JSON logs for:
.\beam.exe stats m5.jsonl       # counts, latency percentiles, throughput, PASS / NOT MET
```

The firewall rule from `scripts/m0-firewall.ps1` (TCP 53318, LocalSubnet) still applies.

Real-clipboard tests (they overwrite whatever you have copied, so they're opt-in):

```
$env:BEAM_CLIPBOARD_TEST=1; go test ./internal/clipboard/ -v; Remove-Item Env:BEAM_CLIPBOARD_TEST
```

| Doc | What it answers |
|---|---|
| [docs/DESIGN.md](docs/DESIGN.md) | Architecture, package layout, decisions, milestones, test plan |
| [docs/PROTOCOL-v0.md](docs/PROTOCOL-v0.md) | The exact HTTP API the phone talks to |
| [docs/SETUP-v0.md](docs/SETUP-v0.md) | Network de-risking, firewall, phone-side config (HTTP Shortcuts) |
| [experiments/qrxfer/EXPERIMENT.md](experiments/qrxfer/EXPERIMENT.md) | RaptorQ-over-animated-QR benchmark: **shelved** (no webcam; see the note at the top) |

## Roadmap

| Version | Scope |
|---|---|
| **v0** | Go receiver on Windows. Plain HTTP + bearer token. Text → clipboard (with sensitive mode), single-shot file upload. Phone = HTTP Shortcuts app. |
| v1 | **v1.1 done:** HTTPS + pinned self-signed certificate. **v1.3 done:** fixed IP via DHCP reservation, no discovery code (DESIGN D9). **v1.4 done:** tray icon + notifications (D10). Later: v1.2 QR pairing |
| v2 | Native Android share target + Quick Settings tile, resumable chunked files, LocalSend-protocol adapter |
| v3 | Hotspot detection, E2E-encrypted relay fallback (PAKE) |
