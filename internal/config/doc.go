// Package config provides rhinzero-go v2's configuration contract:
//
//   - dotenv.go: a minimal `.env` file loader that never overwrites variables
//     already present in the process environment.
//   - env.go: a typed Env built via LoadEnv(lookup) with v1-compatible
//     fallback aliases (ZAPO_SESSION_ID → WA_SESSION_ID, ZAPO_MAX_RECONNECT →
//     WA_MAX_RECONNECT). Legacy ZAPO_* crypto flags, HOT_RELOAD_EVENTS and
//     DETECTOR_FILE_WATCH are deliberately rejected — they have no v2 meaning.
//   - file.go: FileConfig mirrors v1's config.json shape with unknown-field
//     preservation (root level and inside "cfg"), so an atomic save never
//     drops live operator fields this package does not model. Recovery
//     semantics follow v1's loadConfigWithRecovery: restore from ".bak" only
//     when the primary file is missing or 0 bytes; a corrupt non-empty primary
//     is preserved verbatim at "<path>.invalid" and reported as
//     ErrConfigInvalidPreserved — never silently reset.
//
// Unlike v1, which rewrote config.json from memory every 20 seconds, v2 only
// writes when a setting explicitly mutates (Manager.Update → SaveFileAtomic).
package config
