# View-once reception: source findings, 2026-12-02

## Outcome and evidence limits

### Renewed issue check after deployed device failure

**Operator device result:** approved fresh personal Android companion pairing
on deployed `3226c713bc65` succeeded, then a NEW view-once followed by `.rvo`
returned media (operator: "Media keluar"). New Android crypto DB and old default
DB are both retained with the existing app-data. Readback: WA connected, cache
row present, zero unavailable-view_once logs since pairing, all DB quick_check
PASS. This verifies one operator case, not Business, every media type, historical
stub recovery, or reconnect behavior. No further restart required for this result.

Baileys [#2930](https://github.com/WhiskeySockets/Baileys/issues/2930) reports
new personal-account Android pairing restores content. Go's existing payload
globals support the exact three fields from merged #2201 without a library fork.
Business [#2782](https://github.com/WhiskeySockets/Baileys/issues/2782) reports
`SMB_ANDROID` + present `webInfo` + Chrome pairing type works, while `ANDROID`
is rejected and `MACOS` pairs but still receives empty view-once envelopes.
These were reporter results; the personal route now also has the operator's
device result above. Business remains unverified here.

Unmerged [#2393](https://github.com/WhiskeySockets/Baileys/pull/2393) proposes
MACOS for easier pairing; #2782 contradicts it for actual Business view-once
delivery. It is not treated as a proven receive fix. Pairing-code type remains
Chrome: changing it to Android was an incorrect parent proposal before this
issue check. Personal QR follows the Android profile; Business QR explicitly
uses Chrome as required by #2782. No automatic identity change for existing auth.

Candidate implementation uses existing `WA_DEVICE_BROWSER=android` or
`smb_android`, both explicit/experimental, with wire tests. It needs fresh
authorized pairing for an actual receive test. Existing session/DB are retained;
the code alone does not establish recovery. [#2935](https://github.com/WhiskeySockets/Baileys/issues/2935)
reports Business pairing stream-516 failures, so acceptance remains uncertain.
The earlier researcher's missing-key guard finding was stale: the deployed
adapter already checks keys at `internal/app/adapter.go:852-861`; no duplicate
handler patch is needed.

Receiving a usable encrypted media payload and retaining that payload are
different problems. SQLite retention fixes restart loss and incomplete quotes
only when this companion actually received the original media proto.

The operator's deployed Go log reported `<unavailable type="view_once">`.
The pinned library emits an event containing identity/flags, not a media proto.
Adding an event handler cannot reconstruct the missing media key or direct path.
No supported recovery without re-pairing was found in the sources inspected.
This is a bounded source finding, not proof that every possible client or future
WhatsApp version behaves identically.

## Sources inspected

- V1 read-only HEAD: `e368ae356a5617e95df90e0504532b4a91b7ea09`.
- Installed V1 `zapo-js` 1.12.0 and its SQLite message provider.
- Go whatsmeow pin:
  `v0.0.0-20261124172153-494ae5d707ac`.
- Baileys current source:
  `8e2544459b1e3015e278896aacd8f1f47045d82b`.
- [Baileys #2930](https://github.com/WhiskeySockets/Baileys/issues/2930):
  reporter describes withheld web-class view-once, empty quoted media keys,
  and successful Android-class re-pair. This is third-party device evidence.
- [Zapo #347](https://github.com/vinikjkkj/zapo/issues/347):
  quoted image now contains `mimetype` and `viewOnce`, without media fields.
- [whatsmeow #1362](https://github.com/tulir/whatsmeow/issues/1362) and
  [#1363](https://github.com/tulir/whatsmeow/issues/1363): linked-device
  filtering and unnecessary primary-phone placeholder requests.

## Actual V1 path

1. `connection/wa.js:336-344,561-567` passes a Zapo message event's original
   proto to V1 ingestion. Zapo `WaClient.js:190-203` and
   `client/persistence/mailbox.js:58-78` persist the incoming proto.
2. `helpers/utils.js:296-337,471-499` unwraps current/quoted messages and
   falls back to stored messages when the quote omits content.
   `connection/mediaDownload.js:17-34` resolves the actual media payload.
3. `helpers/Events/others.js:893-914` removes the leaf's `viewOnce` flag and
   relays the quoted proto. It does not invent a key or repair an unavailable
   frame. `.rvome` targets the sender's DM.
4. Zapo's `message/primitives/incoming.js:584-630` emits
   `message_unavailable` for an unavailable frame instead of a normal message.
   `WaRetryCoordinator.js:35-39,61-79,835-876` explicitly skips view-once
   placeholder resend. Therefore V1 success requires a received payload or
   stored usable quote; its unavailable path is not a working bypass.

## Library comparison

- whatsmeow `message.go:308-323` emits `UndecryptableMessage` and acknowledges
  an unavailable frame. It deliberately skips phone rerequest for `view_once`.
  The [pinned change](https://github.com/tulir/whatsmeow/commit/494ae5d707ac2fc63d90d0a0f12f30e01cfb6fdf)
  removed unnecessary requests; it did not remove media decryption.
- Baileys `decode-wa-message.ts:286-287` marks a literal `view_once` unavailable
  key. Its `messages-recv.ts:1628,1637-1647` does not recover
  `view_once_unavailable_fanout` through placeholder resend.
- Both V1 Zapo and whatsmeow default login payloads use `WEB` userAgent and
  `WEB_BROWSER` webInfo. Browser display identity is not a working recovery
  switch for an already-paired device.
- Manual `BuildUnavailableMessageRequest`/`SendPeerMessage` is technically
  available, but no evidence supports it as a view-once fix. Responses must come
  from the account's primary phone. It was not added as an automatic retry.

## Android-class route: reported, not verified in Go

[Baileys PR #2201](https://github.com/WhiskeySockets/Baileys/pull/2201), merge
`75d6588b7fac17c596de8ec2d7d1d91126947d3f`, adds Android-class support:

- `browser-utils.ts:24`: `Browsers.android`.
- `validate-connection.ts:23-25`: Android userAgent platform.
- `validate-connection.ts:63-65`: omit webInfo.
- `validate-connection.ts:88-92`: register `ANDROID_PHONE` device props.

Issue #2930 reports delivery working after a full re-pair with this identity.
It also reports WhatsApp Business rejecting that pairing. No equivalent tested
whatsmeow route was found. Mutating Go package-level payload variables is not
evidence that a Go Android-class session works.

No operator session was deleted, reset, re-paired or changed. A device experiment
requires separate approval, an agreed account/session and downtime, preservation
of existing auth/data, and observed receipt of new image/video/voice-once media.
Mocks, serialized PDO requests, readiness and a successful build do not prove it.

## Corrections delivered in the current worktree

- Retain received view-once proto in existing SQLite with 15-minute TTL,
  per-chat/global caps, caller cancellation, boot/janitor expiry and no shutdown
  purge of valid rows. No actual media bytes are archived.
- Hydrate stanza-only and recognized metadata-only quotes before `.s`'s media
  gate. Restore an owned view-once wrapper so replay guards retain provenance;
  do not mark the invoking command itself private. Preserve complete/ordinary quotes.
- Reject incomplete or mixed media before retaining it, so metadata-only
  duplicates cannot overwrite an already-usable descriptor for the same stanza.
- Recognize direct view-once leaves for `.rvo` as V1 does, including image,
  video/PTV and audio flags.
- Classify missing view-once crypto fields as unavailable before downloading.
  No fabricated keys, automatic PDO, identity mutation or pairing change.

These changes fix the available-payload path. They do not make a currently
withheld view-once payload arrive. Device verification remains outstanding.
SQLite TTL is logical access/deletion, not secure erasure from WAL or backups;
existing DB permissions and host ACL protection still apply.
