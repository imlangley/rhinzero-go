// Package actions is the pure, typed AI action catalog ported from v1
// services/ai/aiToolRegistry.js + aiRuntimeCommands.js. It owns no dispatcher,
// router, sender or provider: descriptors validate model JSON and map it to a
// fixed Go command/args pair. A trusted parent callback executes the request
// through the guarded nested dispatch seam.
package actions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// MaxPayloadBytes bounds one action's JSON arguments. Long answer delivery
// carries file content, so this is deliberately larger than a normal command
// argument while still finite.
const MaxPayloadBytes = 128 << 10

// FieldKind is the small JSON type set the source catalog uses.
type FieldKind int

const (
	String FieldKind = iota
	Bool
	Int
	Number
	StringArray
	Object
	ObjectArray
)

// Field is one validated action field. It doubles as the JSON Schema source.
type Field struct {
	Name        string
	Kind        FieldKind
	Description string
	Required    bool
	Enum        []string
	Pattern     string
	MaxLen      int
	MaxItems    int
	MinItems    int
	Fields      []Field // Object fields, or ObjectArray item fields
	SafePath    bool
	Min         float64
	Max         float64
	HasRange    bool
}

// Request is the validated action handed to the trusted parent callback. It
// carries no JID, role, cost, balance or message provenance: those stay in the
// parent's live envelope/CommandContext.
type Request struct {
	Source        string
	Command       string // fixed Go route; empty for output/native
	RawArgs       string
	Args          []string
	Message       string
	Config        json.RawMessage // canonical validated fields
	Gen           json.RawMessage // validated generation controls for imageedit/text2img
	Target        string          // group target hint; parent resolves authority
	URL           string          // source URL for parent origin recheck
	Output        bool            // parent output callback owns delivery
	OutputCommand string          // source output name: send_button/send_list/text/...
	Native        bool            // existing native tool owns execution
	// Ref is a trusted reference token the model supplied instead of a payload
	// URL/text: "item:N", "quote", "prev" or "artifact:<id>". The parent
	// resolves it server-side (never a model URL/path) before building the
	// child invocation.
	Ref string
	// RefConsumes is the set of artifact kinds ("url", "text") this action can
	// accept through Ref. An incompatible ref is an explicit no-work.
	RefConsumes []string
	// Produces is the set of artifact kinds a successful stage can hand to a
	// later compatible stage in the same turn.
	Produces []string
	// Continue is the model's validated opt-in to open a next provider round
	// after this producer stage, so a URL/text/media producer can be followed by
	// a compatible consumer the model calls with the exposed handle. Ignored
	// unless the stage actually produced an artifact.
	Continue bool
	// ContinueSet reports that the model supplied a boolean "continue" field, so
	// the engine can distinguish an explicit false from an omitted opt-in.
	ContinueSet bool
	// StageOnly asks the parent to prepare this producer's result for a later
	// tool instead of delivering it. Only composition producers advertise the
	// field; omitted/false keeps the normal delivered output.
	StageOnly bool
}

// Descriptor is one finite source action.
type Descriptor struct {
	Name          string // action_<source>
	Source        string // v1 registry key
	Command       string // fixed Go route, empty for output/native
	Description   string
	Parameters    json.RawMessage
	Output        bool
	OutputCommand string
	Native        bool
	NotOffered    bool // inventory-only declaration, not in v1 offered union
	Eligible      func(ai.ToolContext) bool

	// Consumes/Produces classify the compatible-composition contract. A
	// non-empty Consumes adds the optional "ref" field and lets the parent
	// resolve a trusted reference instead of a model URL/text.
	Consumes   []string
	Produces   []string
	refPayload string // payload field a resolved ref replaces ("url", "args", ...)
	// offersContinue advertises the optional "continue" opt-in on actions that
	// can hand a result to a later stage (producer/consumer). Terminal actions
	// never carry it, so the field description is not repeated across the whole
	// tool schema.
	offersContinue bool

	fields     []Field
	commandFor func(map[string]any) string
	mapArgs    func(map[string]any) (args, target, url string, err error)
	validate   func(map[string]any) error
}

// Build validates raw model JSON and maps it to a Request.
func (d Descriptor) Build(raw json.RawMessage) (Request, error) {
	// Keep decodeObject's whitespace-only default, but bound JSON before parsing.
	if len(raw) > MaxPayloadBytes && len(bytes.TrimSpace(raw)) != 0 {
		return Request{}, fmt.Errorf("payload exceeds %d bytes", MaxPayloadBytes)
	}
	// One object decode feeds both composition peeks and closed-field validation.
	obj, err := decodeRawObject(raw)
	if err != nil {
		return Request{}, err
	}
	ref := ""
	if len(d.Consumes) > 0 {
		ref = peekRef(obj)
	}
	cont := false
	contSet := false
	if d.offersContinue {
		cont, contSet = peekContinue(obj)
	}
	fields := d.fields
	if ref != "" && d.refPayload != "" {
		fields = relaxRequired(d.fields, d.refPayload)
	}
	values, err := decodeFields(obj, fields)
	if err != nil {
		return Request{}, err
	}
	if d.validate != nil {
		if err := d.validate(values); err != nil {
			return Request{}, err
		}
	}
	// A ref-capable descriptor's payload is optional in the offered schema so
	// the model can pass EITHER a payload OR a trusted ref. Enforce "at least
	// one" here: a ref-only call is fine, but a call with neither is a schema
	// error, never an empty command.
	if ref == "" && d.refPayload != "" && ((d.refPayload == "items" && len(valueStrings(values[d.refPayload])) == 0) || (d.refPayload != "items" && strings.TrimSpace(valueString(values[d.refPayload])) == "")) {
		return Request{}, fmt.Errorf("missing required field %q (or a trusted ref)", d.refPayload)
	}
	canonical, err := json.Marshal(values)
	if err != nil {
		return Request{}, fmt.Errorf("canonical config: %w", err)
	}
	cmd := d.Command
	if d.commandFor != nil {
		cmd = d.commandFor(values)
	}
	req := Request{
		Source:        d.Source,
		Command:       cmd,
		Message:       valueString(values["msg"]),
		Config:        canonical,
		Output:        d.Output,
		OutputCommand: d.OutputCommand,
		Native:        d.Native,
		Ref:           ref,
		RefConsumes:   d.Consumes,
		Produces:      d.Produces,
		Continue:      cont,
		ContinueSet:   contSet,
		StageOnly:     valueBool(values["stage_only"]),
	}
	if gen, ok := values["gen"]; ok {
		rawGen, err := json.Marshal(gen)
		if err != nil {
			return Request{}, fmt.Errorf("canonical gen: %w", err)
		}
		req.Gen = rawGen
	}
	if ref != "" {
		// Validate the token before any use. A descriptor whose ref replaces a
		// JSON payload (url/args) stops here; a media consumer keeps its own
		// required fields (prompt/to/text) and the ref only swaps the media
		// source, so it still runs mapArgs below.
		if err := validateRef(ref); err != nil {
			return Request{}, err
		}
		if d.refPayload != "" {
			return req, nil
		}
	}
	if d.mapArgs != nil {
		args, target, url, err := d.mapArgs(values)
		if err != nil {
			return Request{}, err
		}
		req.RawArgs = args
		req.Args = strings.Fields(args)
		req.Target = target
		req.URL = url
	}
	return req, nil
}

// ResolvePayload substitutes a runtime-resolved value, then runs the same
// validators and mapper as a normal call; all other validated fields survive.
func ResolvePayload(req Request, value string) (Request, error) {
	for _, d := range catalog {
		if d.Source != req.Source || d.refPayload == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(req.Config, &fields); err != nil {
			return Request{}, err
		}
		delete(fields, "ref")
		if d.refPayload == "items" {
			field := findField(d.fields, d.refPayload)
			fields["items"] = []string{boundResolvedText(value, field.MaxLen)}
		} else {
			field := findField(d.fields, d.refPayload)
			fields[d.refPayload] = boundResolvedText(value, field.MaxLen)
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return Request{}, err
		}
		resolved, err := d.Build(raw)
		resolved.Ref = req.Ref
		return resolved, err
	}
	return Request{}, errors.New("action has no compatible text/URL payload")
}

func findField(fields []Field, name string) Field {
	for _, field := range fields {
		if field.Name == name {
			return field
		}
	}
	return Field{}
}

func boundResolvedText(value string, maxRunes int) string {
	if maxRunes > 0 && len([]rune(value)) > maxRunes {
		return string([]rune(value)[:maxRunes])
	}
	return value
}

// Routed reports whether this descriptor maps to a fixed or computed Go route.
func (d Descriptor) Routed() bool { return d.Command != "" || d.commandFor != nil }

// ToolSpec renders the descriptor for the PEL tool catalog. MaxSuccessPerTurn
// is 1 per action name; the parent engine owns the total one-action-per-turn
// terminal rule.
func (d Descriptor) ToolSpec() ai.ToolSpec {
	safeBroadly := d.Eligible == nil || d.Eligible(ai.ToolContext{})
	return ai.ToolSpec{
		Name:              d.Name,
		Description:       d.Description,
		Parameters:        d.Parameters,
		SafeBroadly:       safeBroadly,
		MaxSuccessPerTurn: actionSuccessLimit(d.Source),
	}
}

func actionSuccessLimit(source string) int {
	// Image searches may run twice in a user's explicit multi-stage composition;
	// the sticker producers may also run twice so an explicit "2 stickers" request
	// can consume both searched artifacts in one turn. Every other action stays 1.
	switch source {
	case "googleimage", "pinterest", "pinterestvideo", "safebooru", "danbooru",
		"waifu", "neko", "openimg", "pixiv_safe", "pixiv_nsfw", "sticker", "smeme", "pinsticker":
		return 2
	}
	return 1
}

// All returns a copy of the finite manifest in stable source order.
func All() []Descriptor {
	out := make([]Descriptor, len(catalog))
	copy(out, catalog)
	return out
}

// ── field constructors ─────────────────────────────────────────────────────

func text(name, desc string, required bool) Field {
	return Field{Name: name, Kind: String, Description: desc, Required: required, MaxLen: 4096}
}

func longText(name, desc string, required bool) Field {
	return Field{Name: name, Kind: String, Description: desc, Required: required}
}

func boundedText(name, desc string, required bool, max int) Field {
	return Field{Name: name, Kind: String, Description: desc, Required: required, MaxLen: max}
}

func enumField(name, desc string, required bool, values ...string) Field {
	return Field{Name: name, Kind: String, Description: desc, Required: required, Enum: values, MaxLen: 64}
}

func boolField(name, desc string, required bool) Field {
	return Field{Name: name, Kind: Bool, Description: desc, Required: required}
}

func intRangeField(name, desc string, required bool, min, max int64) Field {
	return Field{Name: name, Kind: Int, Description: desc, Required: required, Min: float64(min), Max: float64(max), HasRange: true}
}

func numberField(name, desc string, required bool, min, max float64) Field {
	return Field{Name: name, Kind: Number, Description: desc, Required: required, Min: min, Max: max, HasRange: true}
}

func listField(name, desc string, required bool, min, max int) Field {
	return Field{Name: name, Kind: StringArray, Description: desc, Required: required, MinItems: min, MaxItems: max}
}

func objectField(name, desc string, required bool, fields ...Field) Field {
	return Field{Name: name, Kind: Object, Description: desc, Required: required, Fields: fields}
}

func objectListField(name, desc string, required bool, min, max int, fields ...Field) Field {
	return Field{Name: name, Kind: ObjectArray, Description: desc, Required: required, MinItems: min, MaxItems: max, Fields: fields}
}

func msgField() Field {
	return boundedText("msg", "short natural acknowledgement or output text", false, 4096)
}

func argsField(required bool, desc string) Field { return text("args", desc, required) }

func queryField(required bool) Field {
	return boundedText("query", "clean source query/tag, no chat filler", required, 1000)
}

// amountField is the explicit image count. V1 encoded the count as a --geser
// token inside cfg.query; this field is the structured path, while the legacy
// token is still accepted. No schema maximum: the bridge clamps 1..MaxAmount.
func amountField() Field {
	return Field{Name: "amount", Kind: Int, Description: "image count, 1-10; larger values clamp to 10"}
}

func urlField(required bool) Field {
	return boundedText("url", "exact URL already present in the current or quoted message", required, 2048)
}

func genField() Field {
	return objectField("gen", "optional generation controls", false,
		Field{Name: "size", Kind: String, Description: "auto, WxH (for example 1024x1024), 1K, 2K or 4K", Pattern: `(?i)^(?:auto|1k|2k|4k|[1-9][0-9]{1,3}x[1-9][0-9]{1,3})$`, MaxLen: 16},
		boundedText("negative_prompt", "things to avoid", false, 500),
		intRangeField("seed", "reproducible seed", false, 0, 2147483647),
		boolField("prompt_extend", "follow upstream prompt extension", false),
		boolField("watermark", "add provider watermark", false),
		enumField("prompt_extend_mode", "direct or agent", false, "direct", "agent"),
		boolField("enable_thinking", "qwen-3.0 thinking mode", false),
		boolField("thinking_mode", "provider thinking mode", false),
	)
}

// ── JSON validation ────────────────────────────────────────────────────────

func decodeObject(raw json.RawMessage, fields []Field) (map[string]any, error) {
	obj, err := decodeRawObject(raw)
	if err != nil {
		return nil, err
	}
	return decodeFields(obj, fields)
}

func decodeRawObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if len(raw) > MaxPayloadBytes {
		return nil, fmt.Errorf("payload exceeds %d bytes", MaxPayloadBytes)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		// On malformed input distinguish a bad first object from trailing data.
		dec := json.NewDecoder(bytes.NewReader(raw))
		if err := dec.Decode(&obj); err != nil {
			return nil, fmt.Errorf("invalid JSON object: %w", err)
		}
		if obj != nil {
			return nil, errors.New("trailing JSON data")
		}
	}
	if obj == nil {
		return nil, errors.New("null payload is not allowed")
	}
	return obj, nil
}

func decodeFields(obj map[string]json.RawMessage, fields []Field) (map[string]any, error) {
	// Field sets are small and schema-fixed; a linear scan avoids one map per
	// decoded object and keeps the same closed-object rejection.
	for name := range obj {
		known := false
		for _, f := range fields {
			if f.Name == name {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Errorf("unknown field %q", name)
		}
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		rawValue, ok := obj[f.Name]
		if !ok {
			if f.Required {
				return nil, fmt.Errorf("missing required field %q", f.Name)
			}
			continue
		}
		v, err := decodeValue(rawValue, f)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", f.Name, err)
		}
		out[f.Name] = v
	}
	return out, nil
}

func decodeValue(raw json.RawMessage, f Field) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("null is not allowed")
	}
	switch f.Kind {
	case String:
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, errors.New("must be a string")
		}
		if f.MaxLen > 0 && len([]rune(s)) > f.MaxLen {
			return nil, fmt.Errorf("exceeds %d characters", f.MaxLen)
		}
		if f.Pattern != "" {
			ok, err := regexp.MatchString(f.Pattern, s)
			if err != nil {
				return nil, errors.New("invalid field pattern")
			}
			if !ok {
				return nil, errors.New("does not match the allowed format")
			}
		}
		if len(f.Enum) > 0 && !slices.Contains(f.Enum, s) {
			return nil, fmt.Errorf("must be one of %s", strings.Join(f.Enum, ", "))
		}
		if f.SafePath {
			if err := validateSafeRelPath(s); err != nil {
				return nil, err
			}
		}
		if f.Required && strings.TrimSpace(s) == "" {
			return nil, errors.New("must not be empty")
		}
		return s, nil
	case Bool:
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return nil, errors.New("must be a boolean")
		}
		return b, nil
	case Int:
		var n json.Number
		if err := json.Unmarshal(trimmed, &n); err != nil {
			return nil, errors.New("must be an integer")
		}
		v, err := strconv.ParseInt(string(n), 10, 64)
		if err != nil {
			return nil, errors.New("must be an integer")
		}
		if f.HasRange && (float64(v) < f.Min || float64(v) > f.Max) {
			return nil, fmt.Errorf("must be between %g and %g", f.Min, f.Max)
		}
		return v, nil
	case Number:
		var n json.Number
		if err := json.Unmarshal(trimmed, &n); err != nil {
			return nil, errors.New("must be a number")
		}
		v, err := strconv.ParseFloat(string(n), 64)
		if err != nil {
			return nil, errors.New("must be a number")
		}
		if f.HasRange && (v < f.Min || v > f.Max) {
			return nil, fmt.Errorf("must be between %g and %g", f.Min, f.Max)
		}
		return v, nil
	case StringArray:
		var values []string
		if err := json.Unmarshal(trimmed, &values); err != nil {
			return nil, errors.New("must be an array of strings")
		}
		if len(values) < f.MinItems {
			return nil, fmt.Errorf("needs at least %d item(s)", f.MinItems)
		}
		if f.MaxItems > 0 && len(values) > f.MaxItems {
			return nil, fmt.Errorf("allows at most %d item(s)", f.MaxItems)
		}
		return values, nil
	case Object:
		return decodeObject(trimmed, f.Fields)
	case ObjectArray:
		var raws []json.RawMessage
		if err := json.Unmarshal(trimmed, &raws); err != nil {
			return nil, errors.New("must be an array of objects")
		}
		if len(raws) < f.MinItems {
			return nil, fmt.Errorf("needs at least %d item(s)", f.MinItems)
		}
		if f.MaxItems > 0 && len(raws) > f.MaxItems {
			return nil, fmt.Errorf("allows at most %d item(s)", f.MaxItems)
		}
		out := make([]any, 0, len(raws))
		for i, item := range raws {
			v, err := decodeObject(item, f.Fields)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i+1, err)
			}
			out = append(out, v)
		}
		return out, nil
	default:
		return nil, errors.New("unsupported field kind")
	}
}

func validateSafeRelPath(p string) error {
	if strings.TrimSpace(p) == "" {
		return errors.New("path must not be empty")
	}
	if strings.ContainsRune(p, 0) {
		return errors.New("path contains NUL")
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || strings.Contains(p, ":") {
		return errors.New("path must be relative")
	}
	clean := path.Clean(strings.ReplaceAll(p, `\`, "/"))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errors.New("path must stay inside the delivery root")
	}
	return nil
}

func valueString(v any) string {
	s, _ := v.(string)
	return s
}

func valueBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func valueStrings(v any) []string {
	out, _ := v.([]string)
	return out
}

// peekRef extracts a non-empty "ref" from the decoded object without validating
// the rest; decodeFields still rejects unknown/malformed fields. A missing ref
// yields "".
func peekRef(obj map[string]json.RawMessage) string {
	var s string
	if json.Unmarshal(obj["ref"], &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// peekContinue extracts the optional producer "continue" opt-in from the
// decoded object. It only ever turns a producer stage into a next-round
// handoff; absence is false and is reported as not-set so the engine can
// auto-continue a media producer.
func peekContinue(obj map[string]json.RawMessage) (bool, bool) {
	var b bool
	if json.Unmarshal(obj["continue"], &b) != nil {
		return false, false
	}
	return b, true
}

// relaxRequired returns a copy of fields with the named payload field made
// optional, so a ref-based call does not need the model to also supply it.
func relaxRequired(fields []Field, name string) []Field {
	out := make([]Field, len(fields))
	copy(out, fields)
	for i := range out {
		if out[i].Name == name {
			out[i].Required = false
		}
	}
	return out
}

// validateRef bounds the accepted reference tokens so a model cannot smuggle a
// URL/path through Ref. Only item:N, quote, prev and artifact:<id> are valid.
func validateRef(ref string) error {
	switch {
	case ref == "quote" || ref == "prev":
		return nil
	case strings.HasPrefix(ref, "item:"):
		n, err := strconv.Atoi(strings.TrimPrefix(ref, "item:"))
		if err != nil || n < 1 || n > 8 {
			return errors.New("ref item must be item:1..item:8")
		}
		return nil
	case strings.HasPrefix(ref, "artifact:"):
		if strings.TrimSpace(strings.TrimPrefix(ref, "artifact:")) == "" {
			return errors.New("ref artifact id is empty")
		}
		return nil
	}
	return errors.New("ref must be item:N (1-8), quote, prev or artifact:<id>")
}

// ── mapping helpers ────────────────────────────────────────────────────────

type mapFn func(map[string]any) (args, target, url string, err error)

func argsFrom(field string) mapFn {
	return func(v map[string]any) (string, string, string, error) {
		return strings.TrimSpace(valueString(v[field])), "", "", nil
	}
}

func fixedArgs(s string) mapFn {
	return func(map[string]any) (string, string, string, error) { return s, "", "", nil }
}

func messageArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		return strings.TrimSpace(valueString(v["msg"])), "", "", nil
	}
}

func targetOnly() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		return "", strings.TrimSpace(valueString(v["target"])), "", nil
	}
}

func urlOnly() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		u := strings.TrimSpace(valueString(v["url"]))
		if err := validateURL(u); err != nil {
			return "", "", "", err
		}
		return u, "", u, nil
	}
}

func downloadCommandFor(v map[string]any) string {
	switch valueString(v["type"]) {
	case "mp3":
		return "ytmp3"
	case "audio":
		return "ytm4a"
	case "vn":
		return "playvn"
	default:
		return "ytdlp"
	}
}

func urlFromArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		u := strings.TrimSpace(valueString(v["args"]))
		if err := validateURL(u); err != nil {
			return "", "", "", err
		}
		return u, "", u, nil
	}
}

func hasConfirmToken(s string) bool {
	for _, token := range strings.Fields(strings.ToLower(s)) {
		if token == "--confirm" || strings.HasPrefix(token, "--confirm=") {
			return true
		}
	}
	return false
}

func queryArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		q := strings.TrimSpace(valueString(v["query"]))
		if q == "" {
			return "", "", "", errors.New("query must not be empty")
		}
		if hasConfirmToken(q) {
			return "", "", "", errors.New("--confirm requires an explicit user confirmation, not a model argument")
		}
		return q, "", "", nil
	}
}

// nekoArgs keeps V1's optional neko query: the handler ignores the text and the
// provider is category/random, so an empty query is valid. --confirm stays
// user-owned, never a model argument.
func nekoArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		q := strings.TrimSpace(valueString(v["query"]))
		if hasConfirmToken(q) {
			return "", "", "", errors.New("--confirm requires an explicit user confirmation, not a model argument")
		}
		return q, "", "", nil
	}
}

func argsQuery() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		q := strings.TrimSpace(valueString(v["args"]))
		if q == "" {
			return "", "", "", errors.New("query must not be empty")
		}
		if hasConfirmToken(q) {
			return "", "", "", errors.New("--confirm requires an explicit user confirmation, not a model argument")
		}
		return q, "", "", nil
	}
}

func remindArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		action := valueString(v["action"])
		if action == "preview" {
			// Non-mutating fallback if the bridge is bypassed; the bridge owns
			// the actual draft rendering.
			return "list", "", "", nil
		}
		if action != "add" {
			return "", "", "", errors.New("action must be add or preview")
		}
		duration := strings.TrimSpace(valueString(v["duration"]))
		text := strings.TrimSpace(valueString(v["text"]))
		if duration == "" || text == "" {
			return "", "", "", errors.New("duration and text are required")
		}
		if strings.Contains(duration, "|") {
			return "", "", "", errors.New("duration must not contain |")
		}
		return "add " + duration + "|" + text, "", "", nil
	}
}

func checklistArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		action := valueString(v["action"])
		if action == "preview" {
			// Non-mutating fallback if the bridge is bypassed.
			return "list", "", "", nil
		}
		if action != "add" {
			return "", "", "", errors.New("action must be add or preview")
		}
		title := strings.TrimSpace(valueString(v["title"]))
		items := valueStrings(v["items"])
		if title == "" || len(items) == 0 {
			return "", "", "", errors.New("title and at least one item are required")
		}
		if strings.Contains(title, "|") {
			return "", "", "", errors.New("title must not contain |")
		}
		clean := make([]string, 0, len(items))
		for _, raw := range items {
			item := strings.TrimSpace(raw)
			if item == "" {
				continue
			}
			if strings.ContainsAny(item, ",\n\r|") {
				return "", "", "", fmt.Errorf("item %q contains a separator", item)
			}
			clean = append(clean, item)
		}
		if len(clean) == 0 {
			return "", "", "", errors.New("at least one non-empty item is required")
		}
		return "add " + title + "|" + strings.Join(clean, ", "), "", "", nil
	}
}

func docAskArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		question := strings.TrimSpace(valueString(v["question"]))
		if question == "" {
			return "", "", "", errors.New("question must not be empty")
		}
		pages := strings.TrimSpace(valueString(v["pages"]))
		if pages == "" {
			return question, "", "", nil
		}
		return pages + "|" + question, "", "", nil
	}
}

func stickerArgs() mapFn {
	return func(v map[string]any) (string, string, string, error) {
		if strings.TrimSpace(valueString(v["text"])) != "" {
			return "", "", "", errors.New("sticker AI action only creates a plain sticker; text belongs to smeme")
		}
		return "", "", "", nil
	}
}

func convertCommand(v map[string]any) string {
	switch valueString(v["to"]) {
	case "mp4", "video":
		return "tomp4"
	case "gif":
		return "togif"
	case "image", "img":
		return "toimage"
	case "jpg", "jpeg":
		return "webp2jpg"
	case "png":
		return "webp2png"
	case "audio":
		return "toaudio"
	case "mp3":
		return "tomp3"
	case "vn":
		return "tovn"
	default:
		return ""
	}
}

func toggleCommand(v map[string]any) string {
	if valueBool(v["enabled"]) {
		return "on"
	}
	return "off"
}

func validateURL(raw string) error {
	if raw == "" {
		return errors.New("url must not be empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("url is not valid")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("url must be http(s)")
	}
	if u.Host == "" {
		return errors.New("url must include a host")
	}
	return nil
}

// ── eligibility ────────────────────────────────────────────────────────────

func always(ai.ToolContext) bool { return true }

func never(ai.ToolContext) bool { return false }

func groupBotAdmin(tc ai.ToolContext) bool { return tc.IsGroup && tc.IsBotAdmin }

func groupManager(tc ai.ToolContext) bool {
	return tc.IsGroup && tc.IsBotAdmin && (tc.IsOwner || tc.IsAdmin)
}

func mediaKind(kinds ...string) func(ai.ToolContext) bool {
	return func(tc ai.ToolContext) bool {
		for _, kind := range kinds {
			if tc.MediaKind == kind {
				return true
			}
			for _, produced := range tc.ArtifactKinds {
				if produced == kind || (kind == "pdf" && produced == "document") {
					return true
				}
			}
		}
		return false
	}
}

// hasURLOrRef offers a URL consumer when the turn carries a trusted current or
// quoted URL, or when the requester has a live durable result reference with a
// usable URL that the action may consume. The bridge still resolves the exact
// ref and re-checks scope before any work.
func hasURLOrRef(tc ai.ToolContext) bool { return tc.HasURL || tc.HasResultRef }

func voiceAvailable(tc ai.ToolContext) bool { return !tc.VoiceLimitHit }

func voiceLimitHit(tc ai.ToolContext) bool { return tc.VoiceLimitHit }

func memoryConsent(tc ai.ToolContext) bool {
	return tc.MemoryConsent && !tc.IsGroup && tc.ChatJID != "" && tc.ChatJID == tc.SenderJID
}
