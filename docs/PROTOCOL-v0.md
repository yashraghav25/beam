# beam protocol v0

Transport (v1.1): **HTTPS**, TLS 1.2+ (TLS 1.3 in practice), HTTP/1.1 only, default port **53318**. The certificate is self-signed; clients must **pin** it by the SHA-256 fingerprint of the whole certificate (`beam fingerprint`, colon-separated hex). Plain HTTP is available only with `beam -insecure-http`, for migrating shortcuts. A plain-HTTP request to the HTTPS port gets `400 Client sent an HTTP request to an HTTPS server.` The API itself is unchanged from v0.
All endpoints except `/v0/ping` require `Authorization: Bearer <token>`.
Token: 32 bytes from `crypto/rand`, base64url without padding (43 chars).

## GET /v0/ping
No auth. Response `200 application/json`:
```
{"name": "<hostname>", "version": "0.1.0", "api": "v0", "uptime_s": 1234}
```
Deliberately reveals nothing beyond the fact that beam is running.

## POST /v0/text
| Header | Required | Meaning |
|---|---|---|
| `Content-Type` | yes | `text/plain; charset=utf-8` |
| `X-Beam-Sensitive` | no | `1` = keep out of Win+V history and cloud clipboard, and clear after 30 s if still on the clipboard. `0` or absent = normal. Any other value → 400 |
| `X-Beam-Sent-At` | no | epoch ms on the phone, used for latency logging only |

Body: UTF-8, at most 64 KiB, must be valid UTF-8.

| Status | When |
|---|---|
| 204 | Text is now on the clipboard |
| 400 | Empty body, invalid UTF-8, a NUL byte (the Windows clipboard would cut the text at the NUL), or an `X-Beam-Sensitive` value other than `0`/`1` (a typo must never copy a secret as ordinary text) |
| 401 | Missing or wrong token |
| 413 | Body over 64 KiB |
| 415 | Wrong content type |
| 429 | Too many failed auth attempts from this IP |
| 503 | Clipboard busy for more than 2 s, with `Retry-After: 1` (retry is safe: the operation is idempotent) |
| 500 | Unexpected Win32 failure (logged on the laptop) |

Validation happens before the clipboard is touched, so a rejected request never overwrites what you had copied. The text itself is never logged; only its size and timings are.

## POST /v0/file
Two body styles are accepted (changed in M4: HTTP Shortcuts can't easily put the shared file's name in a header, but a multipart form carries it):

- **Raw:** the body is the file. Name from `X-Beam-Filename`.
- **`multipart/form-data`:** an ordinary form upload. The first part with a filename is the file; other fields are skipped. The file is streamed, never buffered.

| Header | Required | Meaning |
|---|---|---|
| `Content-Length` | yes | size of the body (for multipart: the whole form). Chunked transfer encoding is rejected with 411 |
| `X-Beam-Filename` | no (raw only) | percent-encoded UTF-8 file name; sanitized server-side. Without a usable name the file is called `beam-YYYYMMDD-HHMMSS`. The extension comes from the **content** (magic bytes: JPEG, PNG, PDF, MP4, ZIP, …), falling back to `Content-Type` only when sniffing can't tell, because clients mislabel (an Android app sent JPEGs as `text/plain`). A name without an extension gets one the same way; a name with one is never changed |
| `X-Beam-SHA256` | no | 64 hex characters; if present, a mismatch → 422 and the file is discarded |

Limits: 4 GiB per file. An upload that sends nothing for 30 s is dropped (idle timeout; slow but moving uploads are fine).

Response `201 application/json`:
```
{"name": "photo (1).jpg", "size": 2483921, "sha256": "ab12…"}
```
The returned `name` is the **final, sanitized** name, which may differ from what was sent.

| Status | When |
|---|---|
| 201 | Stored, fsynced, published under its final name |
| 400 | Invalid `X-Beam-SHA256` or percent-encoding, malformed multipart / no file part, or the upload was incomplete (phone disconnected or stalled) |
| 411 | No Content-Length |
| 413 | Over 4 GiB |
| 422 | Hash mismatch |
| 507 | Not enough disk space (beam always leaves at least 512 MiB free) |
| 500 | Unexpected disk error (logged on the laptop) |

Every failure deletes the partial file: the download folder only ever contains complete, verified files. An existing file is never overwritten: a second `photo.jpg` becomes `photo (1).jpg`.

Not resumable in v0. A dropped connection means resending the whole file (v2 fixes this with chunks plus a "have" bitmap).

## Versioning
The path prefix carries the major version. v1 keeps `/v0/*` working for one release so phone shortcuts don't break mid-migration.
