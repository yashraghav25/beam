# beam protocol v0

Transport: HTTP/1.1, plain text (TLS arrives in v1). Default port **53318**.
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
| Header | Required | Meaning |
|---|---|---|
| `Content-Length` | yes | exact size in bytes; chunked transfer encoding is rejected |
| `X-Beam-Filename` | yes | percent-encoded UTF-8 file name; sanitized server-side |
| `X-Beam-SHA256` | no | hex; if present, a mismatch → 422 and the file is discarded |

Body: raw file bytes.

Response `201 application/json`:
```
{"name": "photo (1).jpg", "size": 2483921, "sha256": "ab12…"}
```
The returned `name` is the **final, sanitized** name, which may differ from what was sent.

| Status | When |
|---|---|
| 201 | Stored, fsynced, renamed |
| 400 | Missing or invalid filename header |
| 411 | No Content-Length |
| 413 | Over the configured maximum |
| 422 | Hash mismatch |
| 507 | Not enough disk space |

Not resumable in v0. A dropped connection means resending the whole file (v2 fixes this with chunks plus a "have" bitmap).

## Versioning
The path prefix carries the major version. v1 keeps `/v0/*` working for one release so phone shortcuts don't break mid-migration.
