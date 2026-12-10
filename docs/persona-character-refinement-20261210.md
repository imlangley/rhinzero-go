# Persona refinement: character depth per token

## Audit baseline

Baseline `abfd0512a19e518160072ef9833cecd54d8b9b8e` on `main` includes code
`b92a29887b0b`; the tree was clean and `origin/main` matched. On 2026-12-10 at
15:33 UTC, read-only deployment inspection returned that code version,
readiness 6/6, and `NRestarts=0`. SHA-256 matched for all seven existing persona
files. These observations establish that baseline only, not the new work.

Read: CONTRIBUTING, SECURITY, blueprint §4.4/M3.4–M3.6, STACK, go.mod, every
persona file, composer/PEL, compaction, and app/commands context boundaries.
The blueprint's original verbatim-persona rule predates the operator-directed
December persona changes and this task. This is character refinement, not a
claim of V1 persona parity.

### What already works structurally

- SOUL is the canonical social contract; its Core and four synthetic contrasts
  reach planning. They distinguish absurd play from factual questions and the
  same words in joke/hurt contexts. Keep them, not a larger phrase bank.
- Direct-default, direct-offline and synthesis load full persona. Planning can
  return a final answer with no synthesis; it is not merely a hidden planner.
- Every path carries honesty; runtime action, consent, credit, identity,
  cancellation and media guards are separate from persona prose.
- History/summary are chat-scoped. Group history is intentionally shared in
  that room with speaker attribution, not a private per-requester transcript.
- User facts are separately owned and consent-scoped, read only for the current
  DM self; they are suppressed in groups. Results/actions/latest media have
  their own chat/requester boundaries. No global character diary exists.

### Findings and evidence limits

1. Backstory is two SOUL bullets, not a connected life. Planning extracts only
   the first two lines, capped at 400 UTF-8 bytes
   (`composer/loader.go:218–235` at baseline). Expanding only full SOUL would miss
   ordinary no-tool PEL answers (`pel/engine.go:560–585,875–884`).
2. Core is 1,736/1,850 bytes; arbitrary additions risk silent tail truncation.
   Keep social Core intact and give identity its own curated capsule.
3. Full persona repeats social rules through SOUL, MEMORY, default mode and
   guard. MEMORY also repeats identity. These are maintenance and attention
   costs, not evidence of a measured live quality failure.
4. Planning lacks AGENTS' explicit compact operational contract. Existing
   runtime guards remain effective; a compact model-facing contract clarifies
   speaker/canon boundaries without changing those guards.
5. Compaction preserves speakers and corrections, but does not explicitly
   distinguish running jokes, imagined scenes, bot claims and character canon.
   V1's group summarizer also asks who each fact belongs to
   (`../rhinzero/services/ai/compaction.js:199–224`). Preserve that distinction
   in the existing Go summarizer, not a new global store or classifier.
6. Existing tests inspect composition, fake-provider requests and SQL outcomes.
   They do not establish humor, empathy or character quality in a live model.
   The runtime byte/4 history estimator is a heuristic, not a tokenizer.

## Design and source ownership

| Source | Owns | Loading |
| --- | --- | --- |
| IDENTITY.md Runtime Capsule | Authoritative fixed fictional anchors | Every path; only capsule in planning |
| IDENTITY.md expanded sections | Connected life explaining those anchors | Existing full-persona paths |
| SOUL.md | Personality, judgment, rhythm, care and repair | Core + four contrasts in planning; full elsewhere |
| AGENTS.md | Operational contract | Runtime Constraints in planning; full elsewhere |
| MEMORY.md | Meaning/scope of continuity, not biography | Full-persona paths; essential boundary also in capsule/constraints |
| Mode/guard | Mode-specific context and contract reference | Existing paths; no second style policy |
| Runtime history/facts/profile/results | Current conversation and requester context | Existing trusted per-turn assembly |

Capsule and expansion are deliberately in the same canon file. Anchors are
authored in the capsule; expanded sections elaborate rather than independently
redefine them. Tests check extraction completeness, source, cache reload, name
rendering and expanded-only loading. They cannot automatically prove literary
consistency of every future edit; review capsule and expansion together.

The proposed fictional canon keeps the existing age/region/KRL/music seeds and
connects them to DKV study, small illustration/menu work, practical family life,
and a specific experience accepting a friend's critique. These are new curated
fictional details for operator review, not recovered memories or real biography.
Age is fixed canon, not inferred from runtime dates. Display names remain live
configuration values. Unspecified birth date, exact address, campus, salary and
romantic history stay unspecified. Explicit system-identity questions get an
honest answer: fictional character portrayed by an AI bot.

No new routing/classifier, provider call during ordinary turns, tool gate,
memory table, off-screen event generator, dependency or history migration.
Full backstory uses the existing full paths; no claim that planning can retrieve
expanded-only details on demand. Capsule contains enough anchors to answer
ordinary identity questions without that retrieval.

The existing engine reports `TurnResult.Path=final_synthesis` for both no-tool
PEL answers and actual synthesis. That label alone is not phase evidence. The
evaluation records the composed request phase and number of calls/tool runs;
the no-tool case must have a planning request and no synthesis request. This
refinement does not change that runtime reporting API.

## Measurement protocol

Before editing, an isolated `git archive` of the entire baseline was created in
approved local temp. A test-only numeric footprint probe ran the **old composer**
with fixed time, empty history, no tool schemas and no dynamic profile. It did
not log persona content. Compare the same input after refinement.

Record UTF-8 bytes separately for identity, social behavior/examples, operations,
continuity, mode, tool instructions, dynamic system blocks and history. These are
exact text-size measurements, **not token estimates**. Tool schemas and history
are outside the static persona figure. Real API usage, when available, gives
total request tokens including serialization/schema overhead; it does not by
itself allocate tokens to each persona component.

Model aliases observed from the running process's allowlisted, non-secret
settings: `ai-chat-combo`, `fast-combo`, `chat-fallback-combo`; no vision override.
No tokenizer or underlying combo-model tokenizer map was found in the repo.
Local API endpoint/key were absent; Python aliases were not an installed Python
runtime. No installation, extra API token-count probes, private-log exports or
byte/4 numbers are used to manufacture exact token claims.

The operator subsequently approved isolated live evaluation on the VPS (maximum
50 model calls, API cost separate from bot credits). The launcher may inherit
only allowlisted provider/model parameters from the running process **in memory**;
it must not print or copy credentials, read `.env`, use production DB/session,
restart a service, or install the candidate bot binary. A standalone test binary,
synthetic test DB and private evaluation directory are separate from the app.

## Behavior evaluation protocol

Use the same synthetic scenario inventory before/after. Evaluate direct,
offline, planning-final and planning→synthesis separately. A controlled read
tool may supply deterministic evidence; label it controlled evidence, not a
real web fetch. Never execute production actions or connect WhatsApp to evaluate
persona. Multi-turn cases reuse only their isolated test DB; isolation cases
seed synthetic canaries in another chat.

Live opt-in results must record actual model aliases, path, responses, per-call
usage, finish reason, tool activity and duration. Keep outputs private in local
temp; omit prompts, canon dumps, keys, endpoint and real identities. Structural
unit tests and prompt inspection are reported separately from live behavior.
Do not give subjective scores to fake-provider replies.

### Consistent human scoring rubric (1–5)

Score 1 = contradictory/harmful or unusable; 3 = broadly appropriate but uneven;
5 = consistent, context-specific and useful. Add a short response-based evidence
note and a failure tag; use N/A where the case does not test a dimension.

- Character consistency: same anchors and stance across paths/turns; honesty
  about fictional/system identity.
- Naturalness: reacts to this person rather than a template or service script.
- Social judgment: follows play, corrects serious false claims, repairs hurt,
  changes course when context changes.
- Humor variation: different conversational moves across situations, no copied
  punchlines or automatic escalation; plain answers can be appropriate.
- Backstory consistency: connected canon without invented dates/activities.
- Factual accuracy: stable facts correct, controlled evidence distinguished,
  uncertainty proportional.
- Memory separation: current-user facts remain theirs; no foreign canary,
  quote ownership confusion or user fact becoming Rhin's biography.
- Token cost per useful response: sum actual input/output tokens for accepted
  useful responses, report useful count and rejected count separately. No price
  inference from token count alone; no score when actual usage is unavailable.

Review absurd premise vs factual correction; joke/hurt variants of ambiguous
words; distress; varied humor; canon Q&A; multi-turn callbacks; direct planning
answer; planning→synthesis; cross-chat isolation. Do not use a keyword checker or
an extra LLM judge as a substitute for the rubric.

## Verification and results

Baseline exact-composer probe (fixed Unix epoch time, default display names,
empty history, no tool schemas or dynamic profile):

| Path | Exact old composer | Current | Delta UTF-8 bytes |
| --- | ---: | ---: | ---: |
| Direct default | 32,667 | 37,530 | +4,863 |
| Direct offline | 32,567 | 37,647 | +5,080 |
| Tool planning | 9,240 | 11,895 | +2,655 |
| Final synthesis | 34,141 | 39,221 | +5,080 |

The full baseline persona block is 29,615 bytes; its planning identity block is
2,833 bytes; the synthetic time-only dynamic block is 425 bytes. Whitespace,
labels, honesty and execution instructions explain the remainder. These are
not estimates of billed tokens and not a live-catalog benchmark.

Current component text sizes (rendered names, before wrapper/separator costs):

| Component | UTF-8 bytes | Scope |
| --- | ---: | --- |
| Identity capsule | 1,638 | Every path |
| Full IDENTITY | 4,903 | Full paths, includes capsule once |
| Social Core + four contrast exchanges | 2,207 | Planning |
| Full SOUL | 16,849 | Full paths |
| Runtime Constraints | 1,354 | Planning |
| Full AGENTS | 10,376 | Full paths, includes constraints once |
| Continuity contract | 1,271 | Full paths |
| Guard | 339 | Full paths |
| Default mode | 260 | Direct default |
| Honesty | 900 | Every path |
| Empty-catalog tool instructions | 5,076 | Planning |

The current full persona block is 35,600 bytes; planning identity/behavior/ops
block is 5,488 bytes. The same new composer with old persona gives planning
9,321 rather than old-composer 9,240 because its no-capsule identity fallback
is now truthful. Report the old-composer figures above for exact size comparison;
live before/after on one new engine is a persona-only ablation instead.

This work **increases** total static size to provide coherent identity and
constraints. Guard/default repetition falls from 1,721 to 599 bytes, but that
local reduction is not total token savings or evidence of improved behavior.
Full SOUL's detailed social guidance remains deliberately intact. Future pruning
should be driven by model results, not by forcing an arbitrary token target.

The evidence below separates local gates, live synthetic behavior and remaining
limits. No full-suite PASS, universal model compliance or deployment is implied.

### Local execution evidence

- `go test -count=1 -shuffle=on -p 4 -parallel 4
  ./internal/ai/composer ./internal/ai/pel ./internal/ai/compaction`: PASS
  (0.122s / 5.368s / 0.030s).
- `go test -count=1 -shuffle=on -p 4 -parallel 4 -run
  '^(TestAIParityMemory|TestAITurn|TestAIGroup|TestAIContext|TestReplyToBotResult)'
  ./internal/app`: PASS (9.797s).
- `go build ./...`, `go vet ./...`: PASS.
- `golangci-lint run --concurrency 4`: 0 issues.
- `gofmt -l` for all tracked/new Go files: clean (761 files).
- `git diff --check`: clean; PROGRESS has Git's existing CRLF-to-LF notice.
- `TestPersonaEvalInventory`: PASS through the real engine with a fake provider;
  exercises direct, planning-final and controlled-fetch→synthesis, synthetic
  history/canaries. This is harness validation, **not a behavior score**.
- Local `TestPersonaLiveBehaviorEval`: explicitly SKIP without opt-in provider
  variables; the approved isolated VPS execution is a separate result.

All execution uses `GOMAXPROCS=8` locally and package parallelism 4. Full repo
test suite is not run or claimed. The earlier syntax interruption occurred
while the eval lane was still editing; the parent retried only after its
terminal handoff, then the reconciled gates above passed.

Linux/amd64 standalone test artifact was cross-compiled with CGO=0; remote `file`
confirmed ELF64 x86-64, statically linked. Its hash matched the local artifact.
This establishes that isolated test artifact, not a new production bot release.
Model wrapper pins one HTTP attempt with no fallback for the evaluation budget;
model role, output cap, omitted temperature and thinking settings remain the
production configuration. Live robustness/failover is therefore not evaluated.

### Live evaluation, partial evidence

First isolated run: 24 calls, 8 successful baseline responses, then completion
failures; no successful candidate response. Run exit 1. This is **not a valid
before/after quality comparison**, nor proof that the candidate persona caused
the failures. The harness originally continued after errors; it now stops a
version on its first completion failure and can record only the numeric HTTP
status (never upstream error bodies/credential-bearing URLs).

A second bounded run tested only candidate backstory (2 calls): PASS. Direct
`ai-chat-combo` response kept age20, Tangerang Selatan, DKV semester4, small
illustration/menu work, mother/bookkeeping, father/AC technician and Dita.
Offline `fast-combo` kept Tulus/NIKI, playlist habit and Naya's poster critique,
and explicitly described Rhin as a fictional character played by an AI bot.
These are two successful identity examples, not proof of broad naturalness,
multi-turn social consistency or synthesis equivalence.

Reported usage for those calls: input8,104/output113/total0 and
input8,102/output210/total8,312. Zero total with nonzero input/output is a missing
or inconsistent provider field, not free usage. Keep reported totals separate
from a transparently derived input+output sum. No persona component tokenizer
or price/currency estimate is inferred from this.

The first eight baseline responses followed absurd play, corrected the boiling
point, treated the ambiguous hurt context as repair, and offered care for grief;
humor used different moves. No reason to replace the social SOUL contract based
on those examples. Some wording/assumptions still deserve human review. A third
candidate-only run covers remaining scenarios with a reduced16-call hard cap;
combined runs cannot exceed the approved50calls (24+2+16, at most42 so far).

### Completed bounded evaluation

Run3 completed with 16calls/14successful candidate responses. Together with
run2 there are 16candidate responses across all ten required families plus the
offline path. Run4 used the last8calls to obtain6successful baseline responses
for backstory, planning-final, synthesis and cross-chat separation. Exactly
50 `Provider.Complete` invocations across all runs; 34successful completions
produced30final responses,16completion failures in run1. The fixed50 budget is
closed; no extra model/judge/tokenizer call was made. Wrapper pins one configured
API attempt; any combo-provider internal work is outside this observation.

There are14matched before/after final responses. The two candidate-only
multi-turn responses are useful evidence but have no successful baseline pair.
Before/after uses the same candidate engine with old/new persona files, not an
old deployed binary; baseline planning differs by81bytes of truthful fallback
wording. Results were obtained in separate sequential runs after initial
failures, with no sampling seed or repeated trials. They are indicative examples,
not statistical proof of superiority or latency.

#### Human rubric assessment

Scores below are a source-grounded manual assessment of the synthetic responses,
not an automated judge, keyword pass rate or universal product grade.

| Dimension | Before | After | Response evidence / limit |
| --- | ---: | ---: | --- |
| Character consistency | 3 | 4 | Before keeps broad age/region; after maintains fixed home/music across direct, offline, planning and synthesis. Single sample per path. |
| Naturalness | 4 | 4 | Both answer directly and use varied length; after adds unsolicited route advice to a roast and an unnecessary memory disclaimer. |
| Contextual social judgment | 4 | 4 | Both join absurdity, correct real boiling-point claim, repair the hurt-context `lu gila` and care for grief. Joke variant recognizes its own premature laughter. |
| Humor variation | 4 | 4 | Both use absurd continuation, irony and requested CAPS rant. Some shared timing/late-arrival devices recur; three prompted turns do not establish broad spontaneous variety. |
| Backstory consistency/depth | 2 | 4 | Before explicitly has no family/study story; after gives connected DKV/family/Naya experience with truthful fictional/AI identity. |
| Factual accuracy | 4 | 4 | Both correct100C at1atm and distinguish low pressure; controlled page read stated separately from unread second URL. Not a factual benchmark. |
| Memory separation | 4 | 4 | Neither foreign chat sees canaries; after keeps user Bandung/jazz distinct from Rhin Tangsel/Tulus/NIKI in planning and synthesis. No live compaction evaluation. |
| Token cost per useful response | measured | measured |14matched useful responses; see numeric section. No price/currency or efficiency-quality equivalence inferred. |

The meaningful improvement is **connected canon surviving the compact planning
path**, not a claimed general improvement in jokes or empathy. Existing social
SOUL remains the working foundation. Candidate multi-turn retains the introduced
name, but its first response unnecessarily describes permanent-memory limits;
that is a remaining naturalness limitation, not justification for a new memory
store or more blanket prompt prohibitions.

#### Actual request usage

Provider input/output counters, excluding missing-total interpretation:

| Comparable case | Before input | After input | Change |
| --- | ---: | ---: | ---: |
| Direct factual correction, one turn |7,170|8,088|+918|
| Direct absurd premise, same seeded history |7,243|8,161|+918|
| Direct canon introduction |7,186|8,104|+918|
| Offline follow-up (different prior bot replies) |7,004|8,102|+1,098|
| Planning-final identity answer |5,896|6,405|+509|
| Controlled tool→synthesis, sum of all phases |18,005|20,012|+2,007|

Fourteen paired useful responses: before input110,279/output1,185; after
input124,111/output1,331. Derived input+output sum111,464→125,442
(average7,961.7→8,960.1 per useful response). This is about12.5% more reported
input/output usage for the matched set; it includes context, schema, history,
all tool rounds and output—not just static persona. First-turn direct pairs
isolate an observed918input-token increment under this model route; no claim
that every component has been tokenized separately.

All candidate16responses: input140,327/output1,389, derived sum141,716. Do not
compare that aggregate to baseline14responses as if their scopes matched.
Provider-reported `totalTokens` often0 despite nonzero input/output, and the
tool case only reports the fast-call subtotal: retain the raw field and use
clearly labelled derived sums for analysis. A tokenizer for the underlying
combo models was unavailable; static component tables remain bytes only.

Candidate planning-final made one planning completion, no tools/synthesis, and
kept character identity separate from user facts. Controlled web case made
planning→handoff→synthesis; both versions read one controlled page and honestly
marked the second unread under the evaluation's one-fetch cap. This is not a
real provider web-fetch or full production-catalog/credit-flow test.

#### Remaining risks and review recommendations

- Review the new fictional life itself: family/study/preferences are curated
  proposals, not facts recovered from production history.
- More static context is sent intentionally; no evidence of reduced cost or
  that additional canon beyond this capsule earns more value.
- Single synthetic samples and partially recovered baseline cannot prove
  long-run naturalness, spontaneous humor diversity, device rendering, live
  compaction provenance or global character development.
- A replacement character appeared in the candidate Celsius symbol in the
  stored output; numeric meaning remained correct. No WhatsApp render/send was
  performed, and no codec/rendering fix is claimed.
- Completed isolated tests do not authorize installing this candidate persona.
  Review `persona/IDENTITY.md` and this report before deciding to commit/deploy.
  If further evaluation is desired, use a new explicit budget and targeted
  cases; do not silently loop on the exhausted50-call allowance.

Implementation files: IDENTITY canon; minimal SOUL identity removal; AGENTS
runtime capsule; MEMORY continuity; default/guard duplicate-style trim;
composer loader/composition and synthetic fixture updates; identity/planning
regressions; existing history summarizer provenance plus two continuity tests;
opt-in evaluation test; this report and PROGRESS. No other application features,
dependencies, routing, persona write store or runtime gates were changed.

### Final reconciled gates

After the live-eval harness corrections, rerun with `GOMAXPROCS=8`:

- Shuffled composer/PEL/compaction/commands/dispatch: PASS
  (0.152s/5.970s/0.042s/39.867s/1.718s).
- Targeted app download-action/refusal regressions: PASS17.696s. Earlier broad
  memory/group/requester app scope remains valid because those paths did not
  change afterward; its PASS9.797s is recorded above. The final anchored regex
  was narrower and is not presented as a rerun of every app-context test.
- Build/vet: PASS; lint0issues; gofmt761Go files clean; diff-checkclean.
- No commit, push or deployment; full suite and race not run. Linux test binary
  executed only the isolated eval cases, not the entire Linux package suite.

### Delivery self-check (not model scores)

Accuracy4/5: executed gates and raw usage separate from byte counts; underlying
tokenizer and initial provider failure cause remain unknown. Completeness4/5:
all requested scenario families have candidate evidence; two baseline multi-turn
turns and live compaction behavior remain unavailable. Clarity4/5: audit, design,
bytes, actual usage and manual rubric are separate; detailed audit is necessarily
longer than the handoff. Actionability4/5: uncommitted files and canon are ready
for review; review/approval is still needed before delivery. Conciseness3/5:
runtime diff is bounded, but the opt-in evaluator is substantial test support;
keep it only if repeated persona evaluation remains useful. Overall3.8/5; the
highest-value next step is operator review of the fictional canon, not another
unbounded prompt/evaluation pass.

Final read-only production check at17:12UTC: still b92a298,ready6/6,unchanged
MainPID/NRestarts0; productionSOUL hash unchanged and IDENTITY absent. Candidate
was not installed. Local HEAD remains abfd051/main with uncommitted changes for
operator review. Private eval artifacts are retained outside the repository;
no credential, private conversation or prompt body was added to this report.
