# Releasing beam

A release is **a clean, tagged commit, built reproducibly**. `tools/release` refuses anything else (`-allow-dirty` exists only for local test builds that are never published).

1. Make sure `go test ./... -count=1` passes on Windows, and the opt-in tests you care about:
   `BEAM_CLIPBOARD_TEST`, `BEAM_TRAY_TEST`, `BEAM_INSTALL_TEST` (see each test file's comment).
2. Commit everything, then tag and push the tag:
   ```
   git tag v1.5.0
   git push origin v1.5.0
   ```
3. Build:
   ```
   go run ./tools/release -version v1.5.0
   ```
   Output in `dist/` (gitignored): `beam-v1.5.0-windows-amd64.zip` and `SHA256SUMS`.
4. Publish on GitHub: Releases → *Draft a new release* → choose the tag → attach the zip **and** `SHA256SUMS` → paste the hashes into the notes. Or with the GitHub CLI:
   ```
   gh release create v1.5.0 dist/beam-v1.5.0-windows-amd64.zip dist/SHA256SUMS --notes-file notes.md
   ```

## Why reproducible

The same commit, Go version and command produce **byte-identical** files (`-trimpath`, empty build ID, `CGO_ENABLED=0`, a zip with fixed timestamps and order). Anyone can rebuild the tag and compare against `SHA256SUMS`, so the zip can be checked against the public source instead of taken on trust.

Each binary also records the exact commit it came from: `go version -m beam.exe` shows `vcs.revision` and `vcs.modified=false`. The first reproducibility check failed precisely because two builds had different version-control state, which is why the tool insists on a clean tagged tree.

## Not code-signed

Signing needs a paid certificate. Without it, Windows SmartScreen warns about the downloaded `.exe` ("More info" → "Run anyway"). Checksums prove the file is the one published (integrity); a signature would also prove who published it (identity). The README in the zip explains this.
