# beam v0 — Design

## 1. Goal and non-goals

**Goal:** from "tap Share on the phone" to "text is in the Windows clipboard" in **< 1 s**, with no click on the laptop. Secondary: drop a file into a folder at near-LAN speed.

**Non-goals for v0:** discovery, encryption in transit, resume, an Android app, a tray UI. Each of these is deferred deliberately, not forgotten. See §7.

**Definition of done (v0):**
1. Share a link from Chrome on Android → Ctrl+V on the laptop works in 20 out of 20 trials, with p50 under 1 s.
2. A 500 MB video arrives with a verified SHA-256 at ≥ 70% of the `iperf3` TCP baseline on the same Wi-Fi.
3. Text sent as *sensitive* never appears in Win+V clipboard history, and is cleared after the TTL **only if** the user hasn't copied something newer in the meantime.

## 2. Architecture

```
 Android (HTTP Shortcuts)                     Windows laptop: beam.exe
 ────────────────────────                     ─────────────────────────────────────────────
 Share sheet ─► POST /v0/text ──────────►  server  ──► auth ─► limits ─► handler
              POST /v0/file ──────────►                                     │
                                                                             ▼
                                                                         dispatcher
                                                         ┌───────────────────┼───────────────┐
                                                         ▼                   ▼               ▼
                                                  clipboard worker      file store       notifier
                                                  (1 goroutine,         (temp → hash →   (async,
                                                  OS-thread-locked)     fsync → rename)  never blocks)
```

**Dependency rule:** arrows point inward. `server` depends only on the *interfaces* in `sink`. Only `clipboard` and `notify` contain Windows-specific code, guarded by `//go:build windows`. `cmd/beam` is the only place that wires concrete types together.

**Why this matters:**
- You can develop and test the whole thing on Linux/WSL/CI with fakes.
- In v2, a LocalSend-protocol adapter becomes a second front end on the same `sink` interfaces, with no rewrite.

## 3. Package layout (created at M1, not before)

```
beam/
├── go.mod                     module github.com/<you>/beam   (stdlib + golang.org/x/sys only)
├── cmd/beam/                  main: flags, config, wiring, graceful shutdown on Ctrl+C
├── internal/
│   ├── item/                  domain types: Text{Body, Sensitive}, FileMeta{Name, Size, SHA256}
│   ├── config/                %APPDATA%\beam\config.json; token generation; defaults
│   ├── server/                net/http routing, auth middleware, rate limiter, handlers
│   ├── sink/                  interfaces: Clipboard, Store, Notifier; Dispatcher
│   ├── clipboard/             clipboard_windows.go (Win32 via x/sys/windows), clipboard_fake.go
│   ├── store/                 streaming file writer, filename sanitizer, collision naming
│   ├── notify/                notify_windows.go, notify_log.go
│   └── netinfo/               enumerate LAN IPv4 candidates, flag virtual adapters
├── scripts/                   firewall rule helper (PowerShell), later
├── docs/
└── experiments/qrxfer/        SEPARATE go.mod — keeps experimental deps out of beam
```

**Interfaces** (described in prose because there's no code yet):

| Interface | Contract |
|---|---|
| `Clipboard` | Sets UTF-8 text with a `sensitive` flag. Returns once the OS owns the data. Must be safe to call from many goroutines; the implementation serializes calls internally. |
| `Store` | Accepts a stream, a client-supplied name, an expected size and an optional expected hash. Returns the final path, size and SHA-256. Either the whole file appears under its final name or nothing does (no partial files). |
| `Notifier` | Fire-and-forget. A failure is logged and never propagated, because a broken toast must not fail a transfer. |

## 4. The hard parts (where the bugs will be)

### 4.1 Win32 clipboard
- **Thread affinity.** `OpenClipboard` and `CloseClipboard` are per-thread. Run one worker goroutine with `runtime.LockOSThread()` and feed it requests over a channel with a reply channel. The worker serializes calls, which also gives you backpressure for free.
- **Contention.** Clipboard managers, RDP and Office often hold the clipboard briefly. Retry `OpenClipboard` with backoff (e.g. 10 × 20 ms). The handler waits on a context with a 2 s timeout and returns `503` if it can't get the clipboard.
- **Memory ownership.** Allocate the text as UTF-16LE with a NUL terminator using `GlobalAlloc(GMEM_MOVEABLE)`, lock it, copy, unlock, then call `SetClipboardData(CF_UNICODETEXT)`. **After a successful `SetClipboardData` the OS owns the memory, so don't free it.** If the call fails, you must free it. Getting this wrong is the classic leak or double-free.
- **Line endings.** Normalize lone `\n` to `\r\n`, otherwise Notepad and older apps paste one long line.
- **Why not use `atotto/clipboard`:** it can't set the extra formats needed for sensitive mode. You need raw `RegisterClipboardFormat`.

### 4.2 Sensitive mode (`X-Beam-Sensitive: 1`)
- In the same Open/Close session as the text, also set these registered formats, so no program ever sees the text without them. If any of them can't be set, the clipboard is emptied and the request fails; a secret is never left unprotected.
  - `ExcludeClipboardContentFromMonitorProcessing` (presence is enough)
  - `CanIncludeInClipboardHistory` = DWORD 0
  - `CanUploadToCloudClipboard` = DWORD 0
  - `Clipboard Viewer Ignore` (older convention many third-party clipboard managers check)
- **Auto-clear after 30 s, only if the clipboard still holds the secret** (implemented in M3). After writing, beam records `GetClipboardSequenceNumber()`, read *after* `CloseClipboard`. When the timer fires, beam opens the clipboard and, while holding it, checks two things before `EmptyClipboard`:
  - the sequence number is unchanged (nobody, including beam itself, has copied anything since), and
  - `GetClipboardOwner()` is still beam's own window (no other program has written). This also covers the tiny gap between closing the clipboard and reading the sequence number. It only works because beam has its own window (D1c).
  Wiping something the user copied *after* the secret would be a nasty, silent bug; both checks exist to prevent it.
- The timer runs on the clipboard worker's own goroutine, so a clear can never interleave with a write. Any later successful write cancels a pending clear.
- **Shutdown:** if beam stops while a secret is pending, it clears it immediately (same two checks) rather than leaving it on the clipboard forever. Ordinary text survives shutdown.
- If the clipboard is busy at clear time, beam retries every second, up to 5 times.
- The toast must not show sensitive content. Logs never contain content of any kind.
- **Honesty clause:** in v0 the data travels over plain HTTP. Sensitive mode in v0 protects the *laptop side* (history, cloud sync, lingering clipboard), **not the network**. Don't beam real passwords until v1 TLS. See §6.

### 4.3 Files on Windows
- **Streaming.** Write to `<downloads>\.beam-partial\<random>.part` through an `io.MultiWriter` into a SHA-256 hasher, so the file is hashed in the same pass. Then `fsync`, close, and publish under the final name. Measured in M4: a 500 MB upload peaks at ~8 MB of beam memory.
- **Publishing never overwrites (M4).** `os.Link(part, final)` creates the final name atomically and *fails if it exists*, so "is the name free?" and "take it" are one step two concurrent uploads can't race on; then the `.part` name is removed. FAT32/exFAT have no hard links, so there beam falls back to check-then-`Rename` under a mutex (safe against other beam uploads). Tested with 20 concurrent uploads of the same name under `-race`.
- **Client disconnect or stall** (the body read errors out, or no bytes for 30 s via a per-read deadline) → delete the `.part` file and log it. Leftover `.part` files from a crash are swept at startup, which is only safe because beam binds its port first (one beam at a time).
- **Two upload styles (M4):** raw body + optional `X-Beam-Filename`, or `multipart/form-data` read with `multipart.Reader.NextPart` (streams; `ParseMultipartForm` would spool the file to a temp file first).
- **Download folder:** `download_dir` in config.json, default `%USERPROFILE%\Downloads\beam`.
- **Filename sanitization.** This is a security boundary, so treat it as one:
  - Take the basename after treating both `/` and `\` as separators (blocks `..\..\` traversal).
  - Remove control characters and `< > : " / \ | ? *`. **The colon matters most:** `a.txt:evil` writes an NTFS alternate data stream.
  - Trim trailing dots and spaces, because Windows silently drops them.
  - Reject device names (`CON PRN AUX NUL COM1–9 LPT1–9`) **even with an extension**: `CON.txt` is still the console device.
  - Superscript device numbers (`COM¹`, `LPT²`) are devices too.
  - Cap the name at 200 bytes, keeping the extension and never splitting a UTF-8 character. If nothing is left, use `beam-YYYYMMDD-HHMMSS`.
  - **Extension from the bytes, not the label (M4 fix).** The first phone test saved camera JPEGs and a PDF as `.txt`, because the client labelled them `text/plain`. The first 512 bytes are captured in the same `MultiWriter` pass and run through `http.DetectContentType` (WHATWG MIME sniffing); the declared type is only a fallback, and unknown binary gets no extension rather than a wrong one. The user's own extension is never changed.
  - Final check: the resolved path must still be inside the downloads directory. Fuzzed (`FuzzSanitize`): ~950k random names, every invariant held.
  - On a name collision, use `name (1).ext`, `name (2).ext`, …
- **Size.** Require `Content-Length`, enforce a configurable maximum (default 4 GiB), and check free disk space before you start writing.

### 4.4 HTTP server hardening
- Use `http.Server` with `ReadHeaderTimeout` 5 s (Slowloris), `MaxHeaderBytes` 8 KiB and `IdleTimeout` 60 s.
- No global `ReadTimeout`, because it would kill large uploads. Use per-request deadlines through `http.ResponseController` instead: short for `/text`, a generous rolling deadline for `/file`.
- `http.MaxBytesReader` on every body.
- Compare the token with `crypto/subtle.ConstantTimeCompare`.
- Per-IP limiter on **failed** auth (e.g. 5 per minute, then `429`). Your hostel LAN has hundreds of strangers on it.

### 4.5 Networking reality (Windows)
- Port **53318**, one above LocalSend's 53317, so both can run side by side.
- Wi-Fi networks default to the **Public** firewall profile, which blocks unsolicited inbound connections. Add a **port-based** rule rather than a program-path rule. Every `go build` changes the binary path or hash, so path-based rules quietly stop matching.
- Print every candidate LAN IPv4 at startup with its adapter name, and flag virtual adapters (`vEthernet`, WSL, Hyper-V, VirtualBox, VPN). If you guess the IP automatically you'll get it wrong half the time.
- **Client isolation** can make all of this pointless on campus Wi-Fi. Test it before writing any code (SETUP-v0 §1).

## 5. Observability
- `log/slog` in JSON. Every request logs: event, remote address, bytes, duration in ms, result. **Never content, never the token.**
- `GET /v0/ping` returns name, version and uptime, so you can health-check from the phone's browser.
- Latency instrumentation: the phone sends `X-Beam-Sent-At` (epoch ms). The server logs `recv_at`, `clipboard_done_at` and the skew-uncorrected delta. Treat the delta as rough (NTP skew is tens of ms). The server-internal duration is exact.

## 6. Threat model (v0, updated for v1.1)

| Threat | v0 status |
|---|---|
| A stranger on the LAN posts to your clipboard | **Mitigated** by the bearer token and the failed-auth limiter |
| A LAN sniffer reads your snippets or steals the token (open Wi-Fi, ARP spoofing) | **Mitigated in v1.1:** HTTPS with the certificate pinned per shortcut. A man-in-the-middle with any other certificate fails the handshake before a byte of the request is sent (tested) |
| Someone tricks you into pinning THEIR fingerprint during setup | Not mitigated by code: the first fingerprint transfer is the trust anchor (like SSH's first host-key prompt). SETUP §4 says to compare it against the laptop screen |
| Theft of `%AppData%\beam` (token + TLS key) | Same as any per-user secret on Windows: protected by your account. `beam token rotate` limits a leaked token; a leaked key means deleting `tls\` and re-pinning |
| A path-traversal or ADS filename writes outside the downloads folder | Mitigated (§4.3) |
| Disk-fill denial of service | Mitigated by the size cap and free-space check |
| Sensitive text lingering in clipboard history or cloud clipboard | Mitigated (§4.2) |
| Token leaked from the config file | `%APPDATA%` is per-user. `beam token rotate` command at M5 |

## 7. Decisions (ADR-lite)

| # | Decision | Why | Revisit when |
|---|---|---|---|
| D1 | Go, stdlib `net/http`, `golang.org/x/sys/windows`. No web framework, no cgo | One static binary, trivial cross-compile, and you learn the primitives | Never for v0 |
| D2 | Own minimal API for v0, **not** LocalSend | The phone client is HTTP Shortcuts, which can only make simple requests. LocalSend's prepare/upload handshake is overkill here | v2 adds a LocalSend adapter on the same sinks |
| D3 | Plain HTTP + token in v0 | The UX loop and Windows internals are the risky parts, so prove them first. TLS is orthogonal | **Resolved in v1.1:** HTTP Shortcuts supports per-shortcut "Host Verification → Check Certificate Fingerprint only" with a SHA-256 certificate fingerprint, so real pinning needs no native app |
| D7 | (v1.1) Self-signed ECDSA P-256 certificate, pinned by SHA-256 of the whole certificate, valid 20 years, stored in `%AppData%\beam\tls` | A CA can't certify a changing LAN IP; pinning trusts exactly one certificate instead of ~150 CAs. The pin covers the whole certificate (HTTP Shortcuts' format), so it must never change: created once, never regenerated silently. Key written first, certificate second ("commit point"): key-only = crashed creation, safe to redo; certificate without a valid key = damage, refuse to start | If a native client arrives (v2), consider pinning the public key (SPKI) instead, which survives certificate renewal |
| D8 | (v1.1) HTTP/1.1 only over TLS (no HTTP/2) | One phone, one request at a time: HTTP/2's multiplexing buys nothing, and staying on HTTP/1.1 keeps upload behaviour (Content-Length, deadlines) identical to what M1–M5 tested | If many concurrent clients ever matter |
| D4 | Raw Win32 clipboard, no wrapper library | Sensitive-mode formats need `RegisterClipboardFormat` | — |
| D5 | Notifications are async and best-effort | Toast libraries that shell out to PowerShell add about 300 ms or more. That cost must never sit in the request path | v1 tray work |
| D1a | (M2) Win32 via the standard library's `syscall` package, not `golang.org/x/sys/windows`. Zero third-party dependencies | `user32`/`kernel32` are KnownDLLs, so the DLL-hijacking protection that x/sys adds isn't needed for them, and the dependency bought nothing else here | If beam needs a DLL that isn't a KnownDLL |
| D1b | (M2) Interfaces are declared where they're used (`server.Clipboard`), not in a central `sink` package | Go idiom: the consumer defines the interface. One less package; the fake lives in `clipboard` | — |
| D1c | (M2) beam opens the clipboard with its own hidden message-only window, not `hwnd 0` | Measured on Windows 11, with beam and a second process each opening the clipboard with no window or their own window: **no window → no window: beam GOT IN while the other held it**; every combination with at least one real window: beam correctly waited (BUSY at the 300 ms deadline) and recovered. Within one process, `hwnd 0` opens aren't exclusive either. Copied text survives beam exiting. Enforced by `TestBusy` | If Windows changes clipboard locking; rerun the opt-in clipboard tests on new Windows versions |
| D9 | (v1.3) No discovery code: a fixed IP via a DHCP reservation in the router | Measured on the home setup: the phone can't reach `chronic.local` (Chrome: site can't be reached) and the router doesn't register device names (`chronic` → `DNS_PROBE_FINISHED_NXDOMAIN`). `Resolve-DnsName chronic.local` on the laptop itself answered, but with **two different IPv4 addresses** (Wi-Fi plus a virtual adapter), so even a phone that resolved `.local` could receive an unreachable address. A router setting solves the real problem (a changing IP) reliably, with no code | v2 native app: Android's NSD (DNS-SD) API, advertising only the Wi-Fi interface |
| D10 | (v1.4) Tray icon via raw Win32 (`Shell_NotifyIcon`), notifications as tray "balloons", which Windows 10/11 shows as toasts. Hidden window + `GetMessage` loop on one locked OS thread (like the clipboard worker); other goroutines reach it with `PostMessage`, never by calling into it. Re-adds the icon on Explorer's `TaskbarCreated` broadcast. Icon drawn in code (anti-aliased), struct layouts checked at compile time | Real WinRT toasts need COM, an AppUserModelID and a Start-menu shortcut; balloons give the same visible result with zero dependencies. **Notifications never contain shared text**: Windows keeps notification history, which would be one more copy of your text outside beam's control (the M3 principle). Notify never blocks a request handler | If actions in notifications (buttons, reply) are ever wanted: WinRT toasts |
| D11 | (v1.5) Per-user install built into beam (`beam install` / `uninstall`), not an MSI/Inno installer. Everything under the user's profile and HKCU; the firewall rule is the only admin step, done by re-launching beam elevated (ShellExecuteEx "runas") with a fixed command that never reads a config (the elevated account may differ). "Start with Windows" = HKCU Run key, off by default, its state read from Run + Task Manager's StartupApproved. Self-deletion via a hidden PowerShell helper that waits for the uninstalling process itself to exit (v1.5.1; v1.5.0 waited a fixed 2 s and lost the race whenever the Settings > Apps window stayed open). The elevated child carries a hidden `-elevated` flag and may never elevate again; the wait for it is bounded (2 min). `-purge` only ever deletes folders named exactly "beam"; received files are never deleted | Zero dependencies, no machine-wide changes for a per-user tool, and every step is reversible and idempotent. Release builds are reproducible from a clean tagged commit (docs/RELEASING.md) | If machine-wide installs or enterprise deployment ever matter: MSI |
| D6 | qrxfer is a separate Go module | Experimental dependencies (raptorgo needs Go ≥ 1.26, plus QR libraries) shouldn't leak into beam | **Shelved (2026-12-04):** no webcam on the target laptop, the wrong direction for optical transfer, and Wi-Fi is already ~126 Mbps; see EXPERIMENT.md |

## 8. Milestones

Each milestone has an exit criterion. Don't start the next one until it's met.

| M | Work | Exit criterion |
|---|---|---|
| **M0** | Network de-risk (no beam code): firewall rule, isolation test, `iperf3` baseline | Phone browser loads a page served from the laptop. Baseline Mbps recorded |
| M1 | Module, config + token generation, server, `/v0/ping`, auth, limiter, slog | Correct 401/429/200 from curl and from the phone |
| M2 | `/v0/text` with the fake clipboard, then the Windows clipboard worker | Share from phone → Ctrl+V works. Clipboard-busy path returns 503 |
| M3 | Sensitive mode + TTL clear guarded by the sequence number | Win+V history is empty for sensitive items. Copying something newer survives the TTL |
| M4 | `/v0/file`: streaming, hashing, sanitizer, atomic rename | 500 MB transfer, hash verified. Killing Wi-Fi mid-transfer leaves no partial file |
| M5 | Measurement pass + `beam token rotate` | The numbers in §1 are met and written up in docs/M5-RESULTS.md (tooling: `-log-file` + `beam stats`) |

## 9. Test plan
- **Unit (table-driven).** The sanitizer: `CON.txt`, `a:b.txt`, `..\..\x`, `trailing. `, emoji, 300-byte names, empty input. Plus CRLF normalization, token comparison and limiter behaviour.
- **Fuzz.** `go test -fuzz` on the sanitizer. Invariants: the output is never empty, never contains forbidden characters, is never a device name, and always resolves inside the directory.
- **Integration.** `httptest` server with the fake clipboard and a temp-dir store. Cover 401, 413 (text over 64 KiB), 429, client disconnect mid-file (no `.part` left behind) and a hash-mismatch rejection.
- **Windows manual matrix.** Clipboard held by another process → retry or 503. Sensitive mode with Win+V. TTL behaviour with and without an intervening copy. Public vs Private firewall profile.
- **Performance.** Latency p50/p99 over 20+ shares. File throughput vs `iperf3`. Report medians, not means.
