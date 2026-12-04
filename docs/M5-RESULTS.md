# M5 results: closing v0

v0's exit criteria (DESIGN.md §1) are measured here, from a log `beam stats` can read. Until this file holds real numbers, M2 and M4 are **built but not measured**.

| Criterion | Status |
|---|---|
| M2: ≥ 20 text shares, none fail on beam's side, median phone → clipboard < 1 s | not yet measured |
| M3: sensitive text never in Win+V history; cleared after 30 s unless something newer was copied | manual check, not yet recorded |
| M4: a large file (≥ 400 MB) at ≥ 88 Mbps (70% of M0's 126.2 Mbps) | not yet measured |

## Procedure (about 15 minutes)

### 0. Optional but recommended: let the phone timestamp each share
Without this, `beam stats` still counts shares and failures, but reports end-to-end latency as **NOT MEASURED**.

In HTTP Shortcuts, for **Beam text** (and **Beam secret**):
1. Create a global variable `sentAt`, type **Constant** / static text, empty.
2. In the shortcut's **Scripting → code to run before execution**: `setVariable("sentAt", String(Date.now()));`
3. Add a request header `X-Beam-Sent-At` with the value `{sentAt}` (insert the variable with `{}`).

The phone's and laptop's clocks must agree. Both sync over the internet, usually to within tens of ms. To force Windows to resync, run `w32tm /resync` in an admin terminal.

### 1. Start beam with a log file
```
go build -o beam.exe ./cmd/beam
.\beam.exe -log-file m5.jsonl
```
The console stays human-readable; `m5.jsonl` gets one JSON object per line. Text you share is never logged, only sizes and timings.

### 2. M2: 20 text shares
Share 20 different things with **Beam text**: links, a multi-line note, Hindi and emoji, a long paragraph. Paste each one with Ctrl+V and note any share that didn't paste correctly.

### 3. M3: sensitive mode (manual)
1. Share something with **Beam secret**, press Win+V, and check it is **not** in the history.
2. Wait 30 s without copying anything. beam logs `sensitive text cleared from clipboard`.
3. Share a secret again and copy something yourself within 30 s. beam logs `sensitive text not cleared`, and your copy survives.

### 4. M4: one large video
Record or pick a video of **at least 400 MB** and share it with **Beam file**. Smaller files measure connection setup, not throughput, so `beam stats` deliberately ignores them for M4.

### 5. Stop beam (Ctrl+C) and get the verdicts
```
.\beam.exe stats m5.jsonl
```
Paste the full output below. `m5.jsonl` is gitignored, so keep the output here instead.

## Results

Date:
Network / band:

```
(paste `beam stats m5.jsonl` output here)
```

M3 manual check:
- Secret absent from Win+V history: yes / no
- Auto-cleared after 30 s: yes / no
- User's newer copy survived: yes / no

Notes (anything that failed or surprised you):
