<div align="center">

<img src="docs/images/logo.svg" width="112" alt="beam logo">

# beam

**Share on your Android phone. Press Ctrl+V on your Windows PC.**

Text, passwords and files, sent over your own Wi-Fi.<br>
No cloud, no account, no app to open on the PC.

<img src="docs/images/icons/badge-windows.svg" alt="Windows 10 and 11"> <img src="docs/images/icons/badge-android.svg" alt="Android"> <img src="docs/images/icons/badge-deps.svg" alt="Zero dependencies"> <a href="LICENSE"><img src="docs/images/icons/badge-license.svg" alt="MIT license"></a>

<a href="https://github.com/yashraghav25/beam/releases/latest"><img src="docs/images/icons/download.svg" alt="Download for Windows"></a>

[Set up the PC](#set-up-the-pc) · [Set up the phone](#set-up-the-phone) · [Use it](#use-it) · [Troubleshooting](#good-to-know)

</div>

<table align="center">
  <tr>
    <td align="center"><img src="docs/images/share-sheet.jpg" width="200" alt="Android share sheet with HTTP Shortcuts in the list of apps"><br><b>1.</b> Share as usual</td>
    <td align="center"><img src="docs/images/pick-shortcut.jpg" width="200" alt="HTTP Shortcuts asking which beam shortcut to run"><br><b>2.</b> Pick a beam shortcut</td>
    <td align="center"><img src="docs/images/notification.png" width="300" alt="Windows notification: beam file saved"><br><b>3.</b> It's on the PC</td>
  </tr>
</table>

## Why beam

<table>
  <tr>
    <td width="50%" valign="top"><img src="docs/images/icons/clipboard.svg" width="36" alt=""><br><b>Straight to the clipboard</b><br>Nothing to accept or copy on the PC. Just paste.</td>
    <td width="50%" valign="top"><img src="docs/images/icons/lock.svg" width="36" alt=""><br><b>Secret mode for passwords and OTPs</b><br>Kept out of Windows clipboard history (Win+V) and cloud clipboard, and wiped after 30 seconds unless you've copied something newer.</td>
  </tr>
  <tr>
    <td width="50%" valign="top"><img src="docs/images/icons/folder.svg" width="36" alt=""><br><b>Files where you expect them</b><br>Saved in <code>Downloads\beam</code> with their original names. Click the notification to open the folder.</td>
    <td width="50%" valign="top"><img src="docs/images/icons/wifi.svg" width="36" alt=""><br><b>Stays on your network</b><br>Nothing goes through the internet, and the firewall rule only accepts your local network.</td>
  </tr>
  <tr>
    <td width="50%" valign="top"><img src="docs/images/icons/shield.svg" width="36" alt=""><br><b>Encrypted and locked down</b><br>HTTPS with a pinned certificate, plus a secret token.</td>
    <td width="50%" valign="top"><img src="docs/images/icons/package.svg" width="36" alt=""><br><b>Small and boring</b><br>One Windows program with no dependencies, a tray icon, and an ordinary install and uninstall.</td>
  </tr>
</table>

**Why not something else?** Messaging yourself on WhatsApp or by email sends things through the internet and leaves passwords in a chat history. Quick Share needs Bluetooth, and Phone Link's copy-paste works only on some phones. If you need two-way transfers or other devices, [LocalSend](https://localsend.org) is excellent. beam does one thing, phone to Windows clipboard, in two taps.

## What you need

- A Windows 10 or 11 PC (64-bit) and an Android phone, **on the same Wi-Fi** (or the phone on the [PC's hotspot](#no-shared-wi-fi-use-the-pcs-hotspot))
- The free [HTTP Shortcuts](https://http-shortcuts.rmy.ch) app on the phone, listed in the stores as *HTTP Request Shortcuts* ([Play Store](https://play.google.com/store/apps/details?id=ch.rmy.android.http_shortcuts), [F-Droid](https://f-droid.org/packages/ch.rmy.android.http_shortcuts/))
- About 10 minutes, once

## Set up the PC

1. Download the latest `beam-vX.Y.Z-windows-amd64.zip` from [Releases](https://github.com/yashraghav25/beam/releases/latest) and unzip it.
2. Open PowerShell in that folder and run:
   ```
   .\beam.exe install
   ```
   Click **Yes** when Windows asks for permission. That step adds the firewall rule.
3. Start **beam** from the Start menu. A blue icon appears in the tray. Hover over it to see the PC's address, for example `https://192.168.29.20:53318`.
4. Get the two values the phone needs:
   ```
   $beam = "$env:LOCALAPPDATA\Programs\beam\beam.exe"
   & $beam token
   & $beam fingerprint
   ```
   The **token** is a password. Type it into the phone, or send it to yourself privately and delete the message afterwards. The **fingerprint** is public, so it's fine to send it any way you like.

> [!NOTE]
> **"Windows protected your PC"?** beam isn't code-signed (signing costs money every year), so SmartScreen warns about it. Click **More info → Run anyway**. You can check that your zip is the published one: `Get-FileHash` should match the line in `SHA256SUMS` on the release page.

> [!TIP]
> Your router may give the PC a new address after a restart, and then the shortcuts stop working. To stop that, reserve the address in your router ([how](docs/SETUP-v0.md#5-v13-give-the-laptop-a-fixed-ip-dhcp-reservation-5-minutes)).

## Set up the phone

You'll make three shortcuts in HTTP Shortcuts: **Beam text**, **Beam secret** and **Beam file**. Wherever this says `<PC address>`, use the address from the tray icon.

**1. Create the variable `shared`.** It receives whatever text you share. In the app: ⋮ → **Variables** → **+** → **Text Input**, name it `shared`, then turn on **Multiline** and **Allow Receiving Value from Share Dialog**, and set it to receive **Text only**.

**2. Create "Beam text"** (**+** → Regular shortcut):

| Setting | Value |
|---|---|
| Basic Request Settings | Method `POST`, URL `<PC address>/v0/text` |
| Request Headers | `Authorization` = `Bearer <your token>` |
| Request Body / Parameters | Custom Text, Content-Type `text/plain; charset=utf-8`, body `{shared}` (insert it with the `{}` button) |
| Advanced Technical Settings | Host Verification **Check Certificate Fingerprint only**, then paste the fingerprint |

**3. Create "Beam secret".** Long-press Beam text → **Duplicate**, rename it, and add one more header: `X-Beam-Sensitive` = `1`.

**4. Create "Beam file".** Use the same header and fingerprint as Beam text, with URL `<PC address>/v0/file`. Under Request Body / Parameters, choose **Parameters (form-data)** and add a parameter named `file` of type **File**.

<details>
<summary><b>Screenshots of each setting</b></summary>
<br>
<table>
  <tr>
    <td align="center"><img src="docs/images/text-variable.jpg" width="220" alt="The shared variable: multiline, allow receiving value from share dialog, text only"><br>Variable <code>shared</code></td>
    <td align="center"><img src="docs/images/text-url.jpg" width="220" alt="Basic request settings: POST to the /v0/text URL"><br>Beam text: URL</td>
    <td align="center"><img src="docs/images/text-headers.jpg" width="220" alt="Request headers: Authorization Bearer token"><br>Beam text: header</td>
  </tr>
  <tr>
    <td align="center"><img src="docs/images/text-body.jpg" width="220" alt="Request body: custom text, text/plain, {shared}"><br>Beam text: body</td>
    <td align="center"><img src="docs/images/fingerprint.jpg" width="220" alt="Advanced technical settings: check certificate fingerprint only"><br>Fingerprint (all three)</td>
    <td align="center"><img src="docs/images/secret-headers.jpg" width="220" alt="Beam secret headers: Authorization and X-Beam-Sensitive 1"><br>Beam secret: headers</td>
  </tr>
  <tr>
    <td align="center"><img src="docs/images/file-body.jpg" width="220" alt="Beam file body: form-data with a parameter named file of type File"><br>Beam file: body</td>
    <td align="center"><img src="docs/images/shortcuts.jpg" width="220" alt="HTTP Shortcuts home screen with the three beam shortcuts"><br>The finished shortcuts</td>
    <td align="center"><img src="docs/images/file-result.jpg" width="220" alt="Beam file result dialog after a successful upload"><br>A file was received</td>
  </tr>
</table>
</details>

## No shared Wi-Fi? Use the PC's hotspot

This helps on hostel, office or café networks that block devices from talking to each other. The phone connects straight to the PC.

1. On the PC, turn on **Settings → Network & internet → Mobile hotspot** and connect the phone to it.
2. In the shortcuts, use `https://192.168.137.1:53318` as `<PC address>`. That's the usual Windows hotspot address; if it doesn't work, run `ipconfig` and look for the `Local Area Connection*` adapter that has an IPv4 address. The token and fingerprint stay the same.
3. To test it, open `https://192.168.137.1:53318/v0/ping` in the phone's browser. Continue past the certificate warning and you should see JSON.

If the test times out, Windows Firewall is probably blocking the hotspot. Allow it in an **admin** PowerShell:

```
New-NetFirewallRule -DisplayName "beam-hotspot" -Direction Inbound -Action Allow -Protocol TCP -LocalPort 53318 -LocalAddress 192.168.137.1 -RemoteAddress 192.168.137.0/24
```

`beam uninstall` doesn't remove this rule. To delete it: `Remove-NetFirewallRule -DisplayName "beam-hotspot"`.

> [!TIP]
> Duplicate your shortcuts and keep one set for home and one for the hotspot.

## Use it

| | To send | Share it, then pick | On the PC |
|:---:|---|---|---|
| <img src="docs/images/icons/clipboard.svg" width="28" alt=""> | A link or text | **Beam text** | It's on the clipboard: press Ctrl+V |
| <img src="docs/images/icons/lock.svg" width="28" alt=""> | A password or OTP | **Beam secret** | Same, but not saved in clipboard history, and wiped after 30 s |
| <img src="docs/images/icons/folder.svg" width="28" alt=""> | A photo or file | **Beam file** | Saved in `Downloads\beam`; click the notification to open it |

**Limits:** 64 KiB of text per share, 4 GiB per file. Right-click the tray icon to open the download folder, copy the fingerprint, turn **Start with Windows** on or off (it's off by default), or quit.

<img src="docs/images/tray-menu.png" width="300" alt="beam tray menu: open download folder, copy TLS fingerprint, start with Windows, quit">

## Good to know

- **Phone can't connect?** Windows must treat your Wi-Fi as a **Private** network, because the firewall rule only applies there: Settings → Network & internet → Wi-Fi → your network → **Private network**. Also check that the address in the shortcuts still matches the tray icon.
- **One direction only:** phone to PC. Both devices must be on the same Wi-Fi, and some hostel, office or café networks block devices from talking to each other. If yours does, use the [PC's hotspot](#no-shared-wi-fi-use-the-pcs-hotspot).
- **If the token leaks,** anyone on your Wi-Fi could paste into your clipboard. Run `& $beam token rotate`, restart beam, then update the three shortcuts.
- **Uninstall** from Settings → Apps → beam. Your token and certificate are kept, so reinstalling needs no phone changes. `& $beam uninstall -purge` deletes them too. Received files are never deleted.

## Build from source

Go 1.24+, Windows. There are no third-party dependencies.

```
go test ./...
go build -o beam.exe ./cmd/beam
```

| Document | What's in it |
|---|---|
| [DESIGN](docs/DESIGN.md) | How it works and why |
| [PROTOCOL](docs/PROTOCOL-v0.md) | The HTTP API |
| [SETUP](docs/SETUP-v0.md) | Setup details and history |
| [RELEASING](docs/RELEASING.md) | Making a release |

## License

[MIT](LICENSE)
