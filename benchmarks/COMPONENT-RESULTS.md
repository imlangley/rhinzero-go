# VPS local-component results — 2026-12-03

Accepted evidence: [`results/vps-local-20261203T175615Z-e6698a6d/accepted/`](results/vps-local-20261203T175615Z-e6698a6d/accepted/).
Read [`COVERAGE.md`](COVERAGE.md) for the 153 canonical routes and 80 production-style
tools; inventory counts are not counts of live commands benchmarked end to end.

## What passed

- 23 Go component packages: 22 passed the original focused gates; the PEL
  package passed a standalone synthetic-context fixture and targeted recovery.
- 331 Go benchmark cases, three samples each, with time/allocation metrics.
  Four final owner/admin cases were appended without rerunning the earlier 327.
- 88 actual Node-v1 component scenarios, three samples each. The original file
  contained 21 failed mutation rows and six passing rows that timed already-
  changed state. All 27 were excluded and replaced by fresh-state single-
  operation measurements. The other 237 rows were reused, not rerun.
- Real v1 SQLite source/driver ran against synthetic memory/WAL databases;
  no bot boot, production data, config, cookies, or session was opened. A no-op
  logger is the explicit import boundary. All 22 reviewed source/HTML asset
  hashes were unchanged after both runs.

The original driver status remains **failed**, not rewritten to green.
`accepted/reconciliation.json` records how the accepted dataset was derived;
the original and recovery metadata remain separate.

## Example: profile lookup scaling

Medians on the same VPS, not a full-command speedup claim:

| Synthetic users / storage | Go SQL `GetProfile` | v1 document `findOne` |
| --- | ---: | ---: |
| 100 / memory | 0.0267 ms | 0.2067 ms |
| 10,000 / memory | 0.0253 ms | 30.0021 ms |
| 100 / WAL | 0.0313 ms | 0.2305 ms |
| 10,000 / WAL | 0.0314 ms | 47.0472 ms |

References: `store.bench.txt` / `BenchmarkLocalStorePointLookup`, and
`node-local.jsonl` / `store-profile-find`. Go uses the typed indexed schema;
v1 loads/parses JSON documents before scanning. Both return checked synthetic
profiles, but record shapes and key-access patterns differ (Go cycles keys,
v1 repeats a middle key). The result demonstrates the scaling difference in
these fixtures, not a controlled universal ratio. v1 update rows are not
equivalent to Go's update-plus-read operation and are not compared here.

## Limits

The final local owner/admin cases use real handlers plus temp state: owner
vCard 0.0261 ms, ban SQL 0.2092 ms, unban SQL 0.1961 ms, and thumbnail JPEG
persistence 9.9423 ms (medians). Thumbnail download and outbound WhatsApp remain
fake boundaries. Raw samples and preflight are in `owner-admin-final/`.

- Network providers, model execution, WhatsApp upload/send/render and external
  host work remain boundaries. Zero-latency seams are labeled, not live latency.
- Single-operation mutation measurements are noisy; three samples do not
  support microsecond rankings. Fixture resets are outside the timed interval.
- The earlier media matrix is a separate dataset. Later QC crop changes its
  measured geometry; old QC timing is not evidence for the new framing.
- The December 4 `.burik` v1 correction replaces the old level parser and
  full-resolution `ApplyBurik` transform with the actual image/video/audio
  FFmpeg profiles. Historical `burik-level`/`burik-512` rows are retained, but
  do not measure or validate the corrected command. No new latency claim.
- This is measurement and coverage evidence, not proof that every command is
  faster, all local helper functions were exercised, or all device behavior is
  correct. No performance optimization was inferred from missing tests.
