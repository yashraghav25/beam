# beam v0 — Setup and network de-risking

Do §1 **before writing any code**. If the phone can't reach the laptop, nothing else matters.

## 1. M0: can the phone reach the laptop at all?

1. Connect both devices to the same Wi-Fi, and turn off mobile data on the phone while testing so nothing silently goes over the cellular network.
2. In an **admin** PowerShell at the repo root, run `.\scripts\m0-firewall.ps1`. On your home network, add `-SetPrivate`. The script adds a **port-based** allow rule (every rebuild changes the binary path, so a program-based rule would stop matching), scoped to `LocalSubnet` so the port is never open to the internet. It also finds stray block rules left by a cancelled firewall prompt. If a "blocked some features" prompt ever appears, allow it on Private networks.
   - If PowerShell refuses to run the script: `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned`.
3. Build and run the probe (needs Go ≥ 1.22; `winget install GoLang.Go`):
   `go build -o m0probe.exe .\tools\m0probe\main.go` then `.\m0probe.exe`
4. Open the printed Wi-Fi URL in the phone's browser. A green box means the laptop is reachable. Press **Full run** and copy the numbers into `docs/M0-RESULTS.md`.

| Result | Meaning | Action |
|---|---|---|
| Page loads | LAN path works | Go on to step 5 |
| Times out, but works from the laptop itself | Firewall or **client isolation** | Temporarily disable the firewall for the Public profile to tell which. If it still fails → client isolation |
| Client isolation confirmed | The access point drops device-to-device traffic | Laptop joins the **phone's hotspot**. Note that the laptop IP then comes from the phone's subnet, usually `10.x` or `192.168.x`, and changes per session |

5. Throughput baseline: the probe measures **HTTP** goodput in both directions rather than raw TCP with `iperf3`. beam moves data over HTTP, so this is the ceiling that matters for M4, and nothing needs installing on the phone.

## 2. Phone side: HTTP Shortcuts (no Android code in v0)

**Shortcut "Beam text":**
- Global variable `shared`: type *Text*, multiline, **Allow Receiving Value from Share Dialogue** = on, **Data to Receive from Sharing** = *Text only*.
- Request: `POST https://<laptop-ip>:53318/v0/text` (https since v1.1; see §4 for pinning)
- Headers: `Authorization: Bearer <token>`, `Content-Type: text/plain; charset=utf-8`
- Body: the `shared` variable.
- Response handling: show a toast on success, show the error body on failure.

**Shortcut "Beam secret":** duplicate "Beam text" (long-press it → Duplicate), rename the copy, and add one more request header: `X-Beam-Sensitive` with the value `1` (exactly `1`; anything else is rejected with 400). Use it for passwords and OTPs: the text stays out of Win+V history and cloud clipboard and is cleared after 30 s, unless you've copied something newer by then. Since v1.1 it travels over pinned HTTPS (§4).

**Shortcut "Beam file":** `POST https://<laptop-ip>:53318/v0/file`, header `Authorization: Bearer <token>`, and a **form (multipart)** request body with one parameter of type **file** named `file`, taking its value from the shared file. A multipart form carries the file's own name, so photos arrive as `IMG_….jpg`. Enable receiving shared files for the shortcut (file sharing, not text). beam's log line `file saved … mbps=…` shows the speed; compare it with the M0 baseline (126 Mbps). If the app ever sends without `Content-Length` (chunked), beam answers 411; tell me and we revisit, rather than working around it silently.

## 3. Known v0 pain points (each one motivates v1)
- **The laptop's IP changes** (DHCP, hotspot), so you have to edit the shortcuts. → **v1.3: a DHCP reservation in the router (§5)**; discovery by name was tested and doesn't work on this setup (DESIGN D9).
- **No confidentiality on the wire.** → fixed in v1.1 (pinned HTTPS, §4).
- **Three separate shortcuts.** → v2's native share target picks text or file automatically.

## 4. v1.1: switch the shortcuts to pinned HTTPS (one time, ~5 minutes)

beam now speaks only HTTPS, with a self-signed certificate that your phone **pins**: it will talk to this exact certificate and nothing else, so nobody on the Wi-Fi can read or tamper with what you send. Old `http://` shortcuts stop working (beam logs `client sent an HTTP request to an HTTPS server`).

1. **Laptop:** rebuild and start beam. The banner prints the fingerprint; you can also run `.\beam.exe fingerprint` (add `| Set-Clipboard` to copy it). The fingerprint is **public, not secret**: it only identifies the laptop, so sending it to yourself on WhatsApp is fine.
2. **Phone, for each shortcut (Beam text, Beam secret, Beam file):**
   - URL: change `http://` to `https://`.
   - Open **Advanced Technical Settings → Host Verification**, change **Secure Default** to **Check Certificate Fingerprint only**, and paste the fingerprint.
3. **Check it's the right fingerprint:** compare the first and last few pairs on the phone with the laptop screen. This first transfer is the moment trust is established (like accepting an SSH host key), so it's the one step worth doing carefully.
4. **Prove the pin is enforced** (HTTP Shortcuts' docs suggest this too): change one character of the pinned fingerprint, share something, and confirm it **fails**. beam logs `TLS handshake error … bad certificate`. Then restore it.
5. Share text, a secret and a file once each to confirm everything works.

Notes:
- The certificate lives in `%AppData%\beam\tls\`. It's valid for 20 years and is never regenerated silently. If its files are damaged, beam refuses to start instead of making a new one, because a new certificate means re-pinning every shortcut.
- To roll back temporarily, run `.\beam.exe -insecure-http` (plain HTTP, loud warning) and switch the URLs back to `http://`. One port speaks one protocol at a time.

## 5. v1.3: give the laptop a fixed IP (DHCP reservation, ~5 minutes)

Your router hands out IP addresses (DHCP) and may give the laptop a different one after a reboot, which breaks every shortcut. A **reservation** tells the router to always give the laptop the same address. No beam code involved; see DESIGN D9 for why discovery by name was ruled out.

1. **Turn off random MAC addresses for your home Wi-Fi.** The router recognises the laptop by its MAC address; if Windows randomises it, the reservation never matches. Settings → Network & internet → Wi-Fi → (your network) properties → **Random hardware addresses: Off**. Reconnect afterwards.
2. **Note the laptop's MAC and current IP.** `ipconfig /all`: under the **Wi-Fi** adapter (not `vEthernet`), copy **Physical Address** and **IPv4 Address**; also note **Default Gateway**, which is the router's address.
3. **Open the router's admin page** at `http://<Default Gateway>` (for example `http://192.168.29.1`) and sign in (the credentials are often on a sticker on the router).
4. **Add a reservation.** Look under LAN / DHCP settings for **Address Reservation**, **Static DHCP**, **DHCP Binding** or similar (the name varies by router). Bind the laptop's MAC to its **current** IPv4 address. Reserving the address it already has means your shortcuts keep working with no edits.
5. **Check it held.** Reconnect Wi-Fi (or run `ipconfig /release` then `ipconfig /renew`) and confirm the IPv4 address is unchanged. Re-check after the next router reboot.

Limits: this only fixes your home network. On another network (hostel, hotspot) the IP differs and the shortcuts need editing; that's what a native app with real discovery would solve (v2).

## 6. v1.4: tray icon, notifications, running without a console

beam now shows a **blue icon in the notification area** (by the clock; it may start inside the **^** overflow, so drag it onto the taskbar to keep it visible) and a Windows notification for every share:

| Event | Notification |
|---|---|
| Text copied | "beam: text copied: 42 characters on the clipboard" (the text itself is **never** shown; Windows keeps notifications in its history, Win+N) |
| Secret copied | "beam: secret copied: cleared in 30 s" |
| File saved | "beam: file saved: IMG_2041.jpg (3.5 MB)". **Click it** to open Explorer with the file selected |

Tray icon: **left-click** opens the download folder; **right-click** gives *Open download folder*, *Copy TLS fingerprint*, *Quit beam* (a clean shutdown, same as Ctrl+C). `-no-tray` turns all of this off.

Check it works (shows a test icon and notification for a few seconds):
```
$env:BEAM_TRAY_TEST=1; go test ./internal/tray/ -run Live -v -count=1; Remove-Item Env:BEAM_TRAY_TEST
```
No notification? Check Settings → System → Notifications: notifications are on, Do Not Disturb is off, and the sender is allowed.

**Running without a console window** (optional). Build a GUI-subsystem binary; it has no console, so the tray is how you control it and the log file is its only output:
```
go build -ldflags "-H=windowsgui" -o beam-tray.exe ./cmd/beam
.\beam-tray.exe -log-file "$env:LOCALAPPDATA\beam\beam.jsonl"
```
- If the icon never appears, something failed at startup (e.g. port already in use). Run the normal `beam.exe` to see the error.
- The log file is appended to forever; delete it now and then (`beam stats` works on any slice of it).

**Start with Windows** (optional): press Win+R, type `shell:startup`, and in that folder create a shortcut with target
`C:\Users\ragha\Projects\beam\beam-tray.exe -log-file %LOCALAPPDATA%\beam\beam.jsonl`.

## 7. v1.5: install, uninstall, start with Windows

**Install** from a release zip (or from your own build folder holding `beam.exe` and `beam-tray.exe`):
```
.\beam.exe install
```
| Step | Where | Admin? |
|---|---|---|
| Copies `beam.exe`, `beam-tray.exe` and `beam.ico` | `%LOCALAPPDATA%\Programs\beam` | no |
| Start menu entry "beam" (starts the no-console build, logging to `%LOCALAPPDATA%\beam\beam.jsonl`) | your Start menu | no |
| Listed in **Settings → Apps** with an Uninstall button | `HKCU\...\Uninstall\beam` | no |
| Inbound firewall rule `beam-tcp-<port>` (local subnet, Private networks) | Windows Firewall | **yes: one UAC prompt** (decline it with no harm; `-no-firewall` skips it) |

Running it again **upgrades in place** and keeps your token, certificate and settings. beam must not be running (quit it from the tray first: Windows can't overwrite a running program).

**Start with Windows** is **off** unless you turn it on: tray icon → right-click → **Start with Windows** (a tick shows it's on), or `beam autostart on|off|status`. It's also visible, and can be disabled, in Task Manager → Startup apps; beam's checkbox reflects that too.

**Uninstall**: Settings → Apps → beam → Uninstall, or `beam uninstall`. It removes the program, the Start menu entry, the Apps entry, the autostart entry and the firewall rule (one UAC prompt). It **keeps** your settings, token and certificate (`-purge` deletes them; reinstalling then means re-pinning every phone shortcut) and **never** touches received files in `Downloads\beam` or anything else you put in the install folder. The program file itself is deleted the moment the uninstall window closes (v1.5.0 could leave `beam.exe` behind in `%LOCALAPPDATA%\Programs\beam`; delete it by hand if you see it).

Check it on your machine without touching the real Start menu or Apps list (a sandboxed install + uninstall):
```
$env:BEAM_INSTALL_TEST=1; go test ./internal/install/ -v -count=1; Remove-Item Env:BEAM_INSTALL_TEST
```
