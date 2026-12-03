# M0 results: network baseline

Fill this in after running the probe. These numbers are the ceiling that M2 latency and M4 file throughput are judged against.

## Environment
| Item | Value |
|---|---|
| Date | 2026-12-02 |
| Network | Home, Airtel Xstream fibre router |
| Wi-Fi band phone / laptop (2.4 or 5 GHz) | 5 GHz |
| Laptop link rate (`netsh wlan show interfaces` → Receive / Transmit rate) | 866.7 Mbps |
| Phone link speed (Android: Wi-Fi → network details) | 866.7 Mbps |
| Laptop ↔ router distance, walls | 1 m, 1 wall |
| Windows network profile (Private / Public) | Private |
| Phone model, Android version, browser | Vivo V30e, Android 16, Chrome 158 |

## Reachability
| Check | Result |
|---|---|
| Probe page loads on phone | yes (`reach` row, 20:50:43) |
| IP the laptop sees for the phone | 192.168.29.78 |
| Firewall changes needed (rule only / `-SetPrivate` / `-RemoveBlocks`) | |

## Measurements (from `m0-results.csv`, Full run, phone-measured)
| Metric | Run 1 | Run 2 | Run 3 | Median |
|---|---|---|---|---|
| Upload phone → laptop, 50 MiB (Mbps) | 126.2 | 127.7 | 122.8 | **126.2** |
| Upload phone → laptop, 50 MiB, laptop-measured (reference) | 129.6 | 133.3 | 129.3 | 129.6 |
| Download laptop → phone, 50 MiB (Mbps) | 118.7 | 120.9 | 118.8 | **118.8** |
| HTTP RTT p50 / p95 (ms) | 11.9 / 14.3 | — | — | 11.9 / 14.3 |

Spread across runs is under 4%, so the link is stable and a single Full run is a trustworthy baseline.
Phone-measured upload is 87–171 ms longer per 50 MiB than laptop-measured: that's request setup plus the response's trip back, outside the server's body-read window.

## Interpretation
1. **Goodput vs link rate: waiting on the laptop link rate.** Both devices are on Wi-Fi through the same router, so every byte crosses the air twice on one shared channel. The combined PHY rate is then `1 / (1/r_phone + 1/r_laptop)`, not the smaller of the two rates. With the phone at 866.7 Mbps:
   - if the laptop is also at 866.7, the combined rate is 433 Mbps and 126 Mbps is 29% of it. That's low, and worth investigating.
   - if the laptop is at 433.3 (a common 1×1 card), the combined rate is 289 Mbps and 126 Mbps is 44%. That's normal.
   Fill in the laptop rate, then pick the line that applies.
2. **Asymmetry is small: upload is about 6% above download.** I'd predicted download would win, since routers transmit more strongly than phones. The two-hop path masks that: both directions pay for both hops. Expected under the two-hop explanation, not a fault.
3. **RTT is tight: p95 is only 1.2× p50.** No sign of Wi-Fi power-save stalls or contention at test time. Roughly 12 ms is mostly browser `fetch` and Wi-Fi scheduling; a wired LAN would be under 1 ms.
4. **What this means for later milestones:**
   - **M2 (< 1 s share → clipboard):** the network costs about 12 ms, around 1% of the budget. Text latency will be decided by how fast HTTP Shortcuts starts and by the Windows clipboard, not by the network.
   - **M4 (≥ 70% of upload):** the target is **≥ 88 Mbps** phone → laptop. A 500 MB file should take ≤ 45 s; at the measured ceiling it's about 33 s.
   - **Untested hypothesis:** a laptop on Ethernet should roughly double throughput by removing one Wi-Fi hop. Worth one re-run.
