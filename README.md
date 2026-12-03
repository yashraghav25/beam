# beam

Phone → Windows laptop, zero-click. Share text from Android; it is already on the laptop clipboard when you press Ctrl+V. Files land in a folder.

Status: **M0 (network de-risk).** Tools: `tools/m0probe` (phone-in-browser reachability and HTTP throughput probe) and `scripts/m0-firewall.ps1`. Steps: [docs/SETUP-v0.md §1](docs/SETUP-v0.md). Results go in [docs/M0-RESULTS.md](docs/M0-RESULTS.md).

| Doc | What it answers |
|---|---|
| [docs/DESIGN.md](docs/DESIGN.md) | Architecture, package layout, decisions, milestones, test plan |
| [docs/PROTOCOL-v0.md](docs/PROTOCOL-v0.md) | The exact HTTP API the phone talks to |
| [docs/SETUP-v0.md](docs/SETUP-v0.md) | Network de-risking, firewall, phone-side config (HTTP Shortcuts) |
| [experiments/qrxfer/EXPERIMENT.md](experiments/qrxfer/EXPERIMENT.md) | RaptorQ-over-animated-QR benchmark (separate Go module) |

## Roadmap

| Version | Scope |
|---|---|
| **v0** | Go receiver on Windows. Plain HTTP + bearer token. Text → clipboard (with sensitive mode), single-shot file upload. Phone = HTTP Shortcuts app. |
| v1 | TLS with self-signed cert, QR pairing (ip, port, cert fingerprint, key), tray icon, toasts, mDNS / multicast discovery |
| v2 | Native Android share target + Quick Settings tile, resumable chunked files, LocalSend-protocol adapter |
| v3 | Hotspot detection, E2E-encrypted relay fallback (PAKE), optional optical (qrxfer) mode if the experiment justifies it |
