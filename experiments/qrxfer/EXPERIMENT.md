# qrxfer: RaptorQ over animated QR, phone screen → laptop webcam

> **Status: SHELVED (2026-12-04).** Kept as a record of the plan and why it stopped.
> - **Hardware:** the target laptop has no webcam, so the physical link (L2) can't be built at all.
> - **Direction:** phone → laptop is the weak direction for optical transfer (small screen, poor or no camera). The natural direction, laptop screen → phone camera, isn't what beam needs.
> - **Need:** beam already moves ~126 Mbps over Wi-Fi (M0). A 5–50 KB/s optical link only matters with no network at all, which isn't beam's use case.
>
> What stays worth studying without a camera: fountain codes (RaptorQ / RFC 6330), i.e. layer L0 below. v1.2's QR *pairing* uses the good direction (laptop screen → phone camera) for a one-time scan, not a data link.

A separate Go module (`experiments/qrxfer/go.mod`). It's a measurement project, not a product. The deliverable is **numbers plus an honest write-up**.

## 1. Question
What goodput can a phone screen → laptop webcam link sustain with RaptorQ, and **which stage is the bottleneck**: display, capture, QR decode or codec?

## 2. Hypotheses (write the predictions down *before* measuring)
- **H1 (capture-bound).** With a 30 fps webcam, each displayed frame must be held for at least 2 capture periods to be captured cleanly (rolling shutter and frame blending). So effective distinct frames ≤ about 15/s, whatever the phone displays.
- **H2 (resolution/focus-bound).** Laptop webcams are often fixed-focus and soft at 15–30 cm. Decode success will collapse above some QR version (guess: around 20) at ECC level L.
- **H3 (codec is not the bottleneck).** RaptorQ will need ≤ K+2 symbols to decode almost always, and encode/decode CPU will be negligible next to QR decoding.
- **Prediction.** Goodput of 5–50 KB/s. That's below BLE and orders of magnitude below LAN, so optical only makes sense when no radio link is possible. If you measure much more than this, suspect your measurement first.

## 3. Three layers, cheapest first

### L0: codec only (pure Go, no camera)
- Library: `github.com/fgn/raptorgo`. It's pure Go, RFC 6330, **v0.1**, and requires Go ≥ 1.26. Young code, so verify before trusting.
- **Cross-check:** encode with raptorgo and decode with the reference Rust `cberner/raptorq` (via a small CLI), then the reverse. If they disagree on the same OTI and ESIs, you've found an interop bug. Report it upstream, and use the same implementation on both ends until it's fixed.
- Sweep: object size {10 KB, 100 KB, 1 MB, 10 MB} × symbol size {256, 512, 1024, 1400} × random symbol loss {0, 10, 30, 50%}.
- Metrics: symbols needed / K (overhead), decode-failure probability at K, K+1, K+2; encode and decode ns/byte.

### L1: synthetic optical channel (no camera)
- Pipeline: symbol → frame bytes → QR image → **degrade** → decode → symbol.
- Degradations, modelling a webcam: downscale to 1280×720 and 640×480 effective, Gaussian blur, JPEG quality 60–90, small perspective skew, sensor noise.
- Purpose: find the region of (QR version, ECC level, module pixel size) worth testing physically, so you don't burn hours in front of a webcam testing configs that are doomed.

### L2: physical link
- **Sender:** a static web page on the phone (load it once, then it works offline). Encoding happens there.
  - If raptorgo passes the L0 cross-check: compile the Go encoder to WASM.
  - Otherwise: use `cberner/raptorq` compiled to WASM. In that case, use the same Rust codec on the receiver too.
- **Receiver: record, then decode.**
  1. Capture raw webcam video to disk with ffmpeg (DirectShow input on Windows), at a fixed resolution and frame rate.
  2. A Go program decodes the frames **offline**.
- **Why record-then-decode:** it separates capture from decoding. It's reproducible (rerun with new decoder settings on identical footage). It also lets you measure the *real* captured frame rate. Webcams cut it silently in low light. A real-time receiver comes later, once you know the parameters.

## 4. Frame format (one QR = one encoding symbol)
```
magic+ver (1B) | transfer_id (4B) | OTI (12B: common 8 + scheme-specific 4) | payload_id (4B: SBN+ESI) | symbol (T bytes)
```
- Every frame is self-describing, because the receiver can join at any point. That's the whole point of a fountain code.
- **Byte mode vs base45 in alphanumeric mode.** Some QR decoders mangle raw bytes by interpreting them as ISO-8859-1 or UTF-8. Base45 packs 2 bytes into 3 alphanumeric characters (16 bits in 16.5 bits of QR capacity, about 97% efficiency) and is robust. Measure both. (TXQR used base64 and lost about 25% of capacity for nothing.)

## 5. Parameters
Baseline: QR v20, ECC L, 10 fps display, 1 code per frame, 25 cm, phone at max brightness, room lights on.
Then vary **one factor at a time**: QR version {10, 15, 20, 25, 30}, ECC {L, M}, display fps {5, 10, 15, 20, 30}, codes per frame {1, 2, 4}, distance {15, 25, 35 cm}, lights {on, off}.
Finally run a small factorial around the best 2–3 settings. A full factorial would be about 900 configs. Don't.

## 6. Metrics (≥ 5 runs per config; report median and p90, never only the mean)
- **Goodput:** file bytes ÷ (time from first valid frame to object decoded).
- **Symbol yield:** unique valid symbols decoded ÷ frames displayed.
- **Captured fps:** measured from the recording, not the nominal setting.
- **Overhead:** symbols received ÷ K.
- **Receiver CPU** per decoded frame.
- **Failure rate:** runs that didn't complete within 120 s.

Controls: incompressible random files at fixed sizes {10 KB, 100 KB, 1 MB}, phone in a stand, distance measured, the same room.

## 7. Layout (created when L0 starts)
```
experiments/qrxfer/
├── go.mod
├── cmd/codecbench/     L0
├── cmd/synthbench/     L1
├── cmd/decodeoffline/  L2 receiver (recorded video → frames → symbols → object)
├── web/sender/         L2 sender page + WASM encoder
├── results/            raw CSV, one row per run, never edited by hand
└── analysis/           plots and the write-up
```

## 8. Output
CSV, plots (goodput vs fps per QR version, decode yield vs QR version), and a one-page write-up comparing the results with your measured LAN (`iperf3`) and the BLE figures from the literature. State plainly which hypotheses failed.
