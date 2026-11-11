<!--
  One PR per blueprint step (plans/rhinzero-go-v2-blueprint.md).
  Title: Conventional Commit with step ID, e.g. feat(m2.2): static command table
-->

## Step / Milestone ID

<!-- e.g. M2.2 — link to the blueprint section if non-obvious -->

## What & Why

<!-- What this PR does, and which blueprint requirement / critique it addresses -->

## Verification Evidence

<!-- Exact commands run and their output (tests, vet, lint, benchmarks). No "should pass" — paste real output. -->

```
$ make test
<paste output>
```

## Performance / Memory impact

<!-- RSS / allocation impact if relevant; "N/A" if pure docs or no hot-path change -->

## Config / Data / Migration impact

<!-- New config keys, schema/migration changes, data backfill needed? "None" if not -->

## Security / Secret check

- [ ] No live `config.json`, `.env`, tokens, cookies, or `.auth/` files touched or committed
- [ ] No real JIDs, phone numbers, IPs, or host paths in code, tests, fixtures, or output

## Device QA status

<!-- tested ondevice / N/A (unit-level only) / deferred to M8 device QA -->

- [ ] Tested on device
- [ ] N/A
- [ ] Deferred to M8
