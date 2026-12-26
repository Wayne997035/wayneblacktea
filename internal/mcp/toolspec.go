package mcp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// argSpec holds derived validation metadata for one MCP tool argument. The
// required/type/enum/maxLength fields are derived from the tool's existing
// mcp.NewTool() registration (see registerToolSpec) — never hand-duplicated.
// isUUID is a separate, lightweight annotation layered on top (see
// uuidArgs): mcp-go's Pattern() option would express this in the advertised
// JSON schema, but changing the schema is out of scope for this seam (ADR
// 0001 non-goal), so UUID-ness is tracked out-of-band instead.
type argSpec struct {
	name      string
	required  bool
	typ       string // "string" | "number" | "boolean" | "array" | "object" (from schema "type")
	enum      []string
	maxLength int
	isUUID    bool

	// Optional per-arg message overrides, applied verbatim in place of the
	// seam's default-formatted message. Empty means "use the default".
	requiredMsg string
	uuidMsg     string
	enumMsg     string
	maxLenMsg   string
}

// toolSpec is the derived+cached validation metadata for one registered MCP
// tool, built once at registration time from its mcp.NewTool() call.
type toolSpec struct {
	args map[string]*argSpec
	// requiredOrder preserves mcp.NewTool()'s registration call order (from
	// tool.InputSchema.Required), so required-field checks fail in the same
	// order the original handlers checked them field-by-field.
	requiredOrder []string
	// orderedNames is a deterministic (alpha-sorted) iteration order for the
	// enum/maxLength/uuid constraint pass, independent of Go map iteration.
	orderedNames []string
}

var (
	toolSpecMu       sync.RWMutex
	toolSpecRegistry = map[string]*toolSpec{}
)

// registerToolSpec derives a toolSpec from tool's own InputSchema (already
// populated by whatever mcp.WithString/mcp.Required/mcp.Enum/mcp.MaxLength
// options the caller passed to mcp.NewTool) and caches it under tool.Name.
// This is the single point where validation metadata is read out of the
// registration — callers never hand-write a parallel declaration.
//
// Deliberately carries no *Server reference [F0930-18]: toolSpecRegistry
// below is a package-level, tool-name-keyed cache shared by every *Server
// instance in the process. In production exactly one *Server ever exists, so
// that sharing is harmless; in tests, many *Server instances share the same
// process (each newTestWorkSessionServer(t) call re-registers every tool),
// and a *Server stored ON the toolSpec at registration time would silently
// become whichever test's Server registered "get_task" (etc.) LAST — a
// different test's seam() call would then resolve a task_id prefix against
// the wrong (possibly already-closed) database. validate()'s task_id-prefix
// pass-0 (resolveTaskIDPrefix below) instead takes s as a per-call parameter,
// sourced from seam[T]'s own s argument — the *Server actually handling THIS
// request, never a value frozen at some earlier registration.
func registerToolSpec(tool mcp.Tool, opts ...specOption) *toolSpec {
	// The seam tolerates every unreadable-schema case (same behaviour as
	// before deriveToolSpec existed): fail-closed is the middleware's job,
	// which runs deriveToolSpec on the same tool before any handler.
	ts, _ := parseToolSpec(tool)

	// opts MUST run before ts is published into toolSpecRegistry below: once
	// the lock releases, a concurrent seam()/specFor() reader can reach this
	// same *toolSpec, and mutating it post-publish (the pre-F0925-01 bug) is
	// a data race that also lets a reader observe an incomplete spec (e.g.
	// isUUID not yet set), silently skipping a validation constraint.
	for _, opt := range opts {
		opt(ts)
	}

	toolSpecMu.Lock()
	toolSpecRegistry[tool.Name] = ts
	toolSpecMu.Unlock()
	return ts
}

// validArgTypes are the JSON-schema "type" values the validation layer reads.
var validArgTypes = map[string]bool{
	argTypeString: true, argTypeNumber: true, argTypeBoolean: true, "array": true, "object": true,
}

// parseEnum reads a schema enum as []string, or as a []any whose elements are
// all strings. Anything else is an error, never a silent drop. [F1127-03]
func parseEnum(raw any) ([]string, error) {
	switch e := raw.(type) {
	case []string:
		return e, nil
	case []any:
		out := make([]string, 0, len(e))
		for _, item := range e {
			sv, ok := item.(string)
			if !ok {
				return nil, errors.New("enum has a non-string member")
			}
			out = append(out, sv)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("enum has unsupported type %T", raw)
	}
}

// parseToolSpec is the shared schema-reading helper behind registerToolSpec
// and deriveToolSpec [F1127-03]. It always returns a usable spec, built
// leniently (an unreadable piece is skipped), plus the first problem found
// (nil when the whole schema is readable). enum is accepted as []string or as
// a []any of strings (the latter converted); any other enum type is a
// problem, never silently dropped.
func parseToolSpec(tool mcp.Tool) (*toolSpec, error) {
	ts := &toolSpec{args: map[string]*argSpec{}}
	var problem error
	note := func(format string, a ...any) {
		if problem == nil {
			problem = fmt.Errorf(format, a...)
		}
	}

	names := make([]string, 0, len(tool.InputSchema.Properties))
	for name := range tool.InputSchema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		propMap, ok := tool.InputSchema.Properties[name].(map[string]any)
		if !ok {
			note("property %q is not an object", name)
			continue
		}
		a := &argSpec{name: name}
		if t, ok := propMap["type"].(string); ok {
			a.typ = t
			if !validArgTypes[t] {
				note("property %q has unsupported type %q", name, t)
			}
		} else {
			note("property %q has no string type", name)
		}
		if enumRaw, present := propMap["enum"]; present {
			enum, err := parseEnum(enumRaw)
			if err != nil {
				note("property %q: %v", name, err)
			} else {
				a.enum = enum
			}
		}
		if ml, ok := propMap["maxLength"].(int); ok {
			a.maxLength = ml
		}
		ts.args[name] = a
		ts.orderedNames = append(ts.orderedNames, name)
	}

	ts.requiredOrder = append([]string(nil), tool.InputSchema.Required...)
	for _, name := range ts.requiredOrder {
		if a, ok := ts.args[name]; ok {
			a.required = true
		} else {
			note("required name %q is not in properties", name)
		}
	}
	return ts, problem
}

// deriveToolSpec builds a toolSpec from tool's own schema for the validation
// middleware and fails closed on anything it cannot read [F1127-03]: a
// RawInputSchema, an empty InputSchema.Type, or any parseToolSpec problem.
// It never writes toolSpecRegistry and never applies a specOption: seam-only
// metadata (uuidArgs, noEnum, requiredMsg) comes from the registry copy.
func deriveToolSpec(tool mcp.Tool) (*toolSpec, error) {
	if tool.RawInputSchema != nil {
		return nil, errors.New("tool uses a raw input schema")
	}
	if tool.InputSchema.Type == "" {
		return nil, errors.New("input schema has no type")
	}
	ts, err := parseToolSpec(tool)
	if err != nil {
		return nil, err
	}
	return ts, nil
}

// specFor returns the cached toolSpec for toolName. Panics if the tool was
// never registered via registerToolSpec — a programming error (a seam-wrapped
// handler with no matching addTool call), not a runtime/user condition.
func specFor(toolName string) *toolSpec {
	toolSpecMu.RLock()
	defer toolSpecMu.RUnlock()
	ts, ok := toolSpecRegistry[toolName]
	if !ok {
		panic("mcp: no toolSpec registered for " + toolName + " (missing addTool call?)")
	}
	return ts
}

// specOption customises a toolSpec immediately after registerToolSpec derives
// it from the tool's registration. Applied by addTool.
type specOption func(*toolSpec)

// uuidArgs marks the named arguments as UUID-formatted. Independent of the
// mcp.NewTool() registration (see argSpec doc) — only affects the seam's own
// validate() pass, never the advertised JSON schema.
func uuidArgs(names ...string) specOption {
	return func(ts *toolSpec) {
		for _, n := range names {
			if a, ok := ts.args[n]; ok {
				a.isUUID = true
			}
		}
	}
}

// requiredMsg overrides the default "<name> is required" message for a
// specific argument. Used where several arguments share one legacy combined
// message (e.g. create_project's "name, title and area are required").
func requiredMsg(name, msg string) specOption {
	return func(ts *toolSpec) {
		if a, ok := ts.args[name]; ok {
			a.requiredMsg = msg
		}
	}
}

// noMaxLength suppresses automatic maxLength enforcement for an argument that
// declares mcp.MaxLength() purely as a client-side schema hint, not a
// server-enforced constraint (e.g. assignee — see the doc comment on its
// registration in tools_gtd.go: NormalizeActor's allowlist is the real
// validation authority regardless of length).
func noMaxLength(names ...string) specOption {
	return func(ts *toolSpec) {
		for _, n := range names {
			if a, ok := ts.args[n]; ok {
				a.maxLength = 0
			}
		}
	}
}

// noEnum suppresses automatic enum enforcement for an argument whose schema
// advertises mcp.Enum() only as a client-side hint. [F1126-05] assignee
// advertises gtd.CanonicalActors, but the seam's enum check is case-sensitive
// and alias-blind while gtd.NormalizeActor (the real authority) also accepts
// "Claude", " codex " and aliases such as "claude-code"; without noEnum the
// seam would start rejecting values the handler accepts today.
func noEnum(names ...string) specOption {
	return func(ts *toolSpec) {
		for _, n := range names {
			if a, ok := ts.args[n]; ok {
				a.enum = nil
			}
		}
	}
}

// addTool derives+caches tool's toolSpec (applying opts), then registers it
// on ms exactly as ms.AddTool would. The mcp.NewTool() call itself (tool) is
// never altered by this wrapper — only the internal validation cache and the
// registration call site change shape.
func (s *Server) addTool(ms *server.MCPServer, tool mcp.Tool, handler server.ToolHandlerFunc, opts ...specOption) {
	registerToolSpec(tool, opts...)
	ms.AddTool(tool, handler)
}

// seam adapts a typed handler function into a server.ToolHandlerFunc: it
// validates the raw MCP arguments against toolName's cached toolSpec, decodes
// them into a T, and only then calls fn. Validation/decode failures never
// reach fn — it always receives a fully-populated, already-valid T.
//
// s is the *Server actually handling this request, threaded through to
// validate()'s task_id-prefix pass-0 (resolveTaskIDPrefix below) as a
// per-call argument rather than something toolSpec itself stores — see
// registerToolSpec's doc comment for why storing it on the shared,
// tool-name-keyed toolSpecRegistry would be wrong. May be nil for direct test
// callers that never exercise the task_id-prefix path.
func seam[T any](s *Server, toolName string, fn func(ctx context.Context, args T) (*mcp.CallToolResult, error)) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		ts := specFor(toolName)

		if errResult := ts.validate(ctx, s, args); errResult != nil {
			return errResult, nil
		}
		var parsed T
		if errResult := decodeToolArgs(args, &parsed); errResult != nil {
			return errResult, nil
		}
		return fn(ctx, parsed)
	}
}

// validate runs the seam's validation passes over raw MCP args: pass 0
// resolves an 8+-char task_id prefix into a full UUID in place (D3/D14,
// resolveTaskIDPrefix below) before anything else runs, so passes A and B
// below see an already-resolved value; pass A checks required-field presence
// (in registration order, delegating UUID-typed required fields to
// requireUUIDArg so its exact "X is required" / invalidMsg behaviour is
// reused rather than reimplemented — see ADR 0001); pass B checks
// enum/maxLength/UUID-format constraints on every present, non-empty string
// argument (alpha order, deterministic). Returns nil when every constraint
// passes.
func (ts *toolSpec) validate(ctx context.Context, s *Server, args map[string]any) *mcp.CallToolResult {
	if errResult := ts.resolveTaskIDPrefix(ctx, s, args); errResult != nil {
		return errResult
	}
	if errResult := ts.validateRequired(args); errResult != nil {
		return errResult
	}
	return ts.validateConstraints(args)
}

// resolveTaskIDPrefix is validate()'s pass 0 [F0930-18]: keyed purely on
// whether this toolSpec has an argument literally named "task_id" — true for
// exactly the 9 seam-wrapped tools D3 enumerates (get_task, update_task,
// complete_task, delete_task, the 3 task_checklist_* tools, set_task_status,
// begin_task), false for every other seam tool (project_id/goal_id/item_id
// etc. are never touched — D3 is explicit: only the literal name "task_id").
//
// A raw value that already parses as a full UUID, or that doesn't match the
// 8+-hex-char prefix shape, is left untouched here — validateRequired/
// validateConstraints' existing UUID checks (pass A/B below) already produce
// the correct required/invalid message for both of those cases, and
// duplicating that logic here would risk the two message paths drifting.
//
// On a successful resolution this MUTATES args["task_id"] in place (D14) —
// not a shallow copy — so decodeToolArgs (called right after validate() by
// seam[T]) and every downstream middleware that later reads
// req.GetArguments() on the same request (autoLogMiddleware,
// decisionProposerMiddleware) see the resolved full UUID, never the raw
// prefix. This relies on req.GetArguments() returning the same map instance
// across reads within one request — confirmed against mcp-go v0.49.0
// (mcp/tools.go's GetArguments, no sync.Pool in server/ or mcp/) and pinned
// by TestSeamTaskIDPrefix_MutationVisibleToDownstreamMiddleware.
func (ts *toolSpec) resolveTaskIDPrefix(ctx context.Context, s *Server, args map[string]any) *mcp.CallToolResult {
	if _, ok := ts.args["task_id"]; !ok {
		return nil
	}
	raw, isStr := args["task_id"].(string)
	if !isStr || raw == "" {
		return nil
	}
	if _, err := uuid.Parse(raw); err == nil {
		return nil // already a full UUID — nothing to resolve
	}
	if !taskIDPrefixRe.MatchString(raw) {
		return nil // too short / non-hex — let validateRequired/validateConstraints reject it
	}
	if s == nil {
		// [F0930-18] A test called seam(nil, toolName, fn) or ts.validate(ctx,
		// nil, args) directly — fail cleanly instead of dereferencing nil below.
		return mcp.NewToolResultError(errMsgInvalidTaskIDUUID)
	}
	resolved, errResult := s.resolveTaskID(ctx, raw)
	if errResult != nil {
		return errResult
	}
	args["task_id"] = resolved.String()
	return nil
}

// validateRequired is validate()'s pass A: required-field presence, in
// registration order. UUID-typed required fields delegate to requireUUIDArg
// (ADR 0001 decision 3); everything else goes through checkRequiredPresent.
func (ts *toolSpec) validateRequired(args map[string]any) *mcp.CallToolResult {
	for _, name := range ts.requiredOrder {
		a := ts.args[name]
		if a.isUUID {
			// [F1126-03] A blank UUID argument gets the three-way report
			// before requireUUIDArg runs; a non-blank malformed value still
			// takes requireUUIDArg's invalid-UUID message unchanged.
			if stringArg(args, name) == "" {
				return requiredArgsErrorWith(name+" is required", args, ts.requiredOrder, ts.blankFor)
			}
			invalidMsg := a.uuidMsg
			if invalidMsg == "" {
				invalidMsg = "invalid " + name + " UUID"
			}
			if _, errResult := requireUUIDArg(args, name, invalidMsg); errResult != nil {
				return errResult
			}
			continue
		}
		if errResult := checkRequiredPresent(args, a, ts.requiredOrder, ts.blankFor); errResult != nil {
			return errResult
		}
	}
	return nil
}

// argTypeString is the schema "type" value of a string argument.
const argTypeString = "string"

// Other schema "type" values the validation layer reads.
const (
	argTypeNumber  = "number"
	argTypeBoolean = "boolean"
)

// blankFor is the seam's blank test for the three-way required report
// [F1126-03]: UUID arguments follow requireUUIDArg (empty string or non-string
// = blank), other string arguments follow checkRequiredPresent (TrimSpace),
// and number / boolean / structured arguments are blank only when null.
func (ts *toolSpec) blankFor(key string, v any) bool {
	a, ok := ts.args[key]
	if !ok {
		return isBlankStringValue(key, v)
	}
	if a.isUUID {
		s, isStr := v.(string)
		return !isStr || s == ""
	}
	if a.typ == argTypeString {
		return isBlankStringValue(key, v)
	}
	return v == nil
}

// validateConstraints is validate()'s pass B: enum/maxLength/UUID-format
// checks on every present, non-empty string argument (alpha order).
func (ts *toolSpec) validateConstraints(args map[string]any) *mcp.CallToolResult {
	for _, name := range ts.orderedNames {
		a := ts.args[name]
		raw, present := args[name]
		if !present {
			continue
		}
		sv, isStr := raw.(string)
		if !isStr || sv == "" {
			continue
		}
		if errResult := checkArgConstraints(name, sv, a); errResult != nil {
			return errResult
		}
	}
	return nil
}

// checkArgConstraints applies a's uuid/enum/maxLength constraints (in that
// order) to a single present, non-empty string value sv.
func checkArgConstraints(name, sv string, a *argSpec) *mcp.CallToolResult {
	if a.isUUID {
		if _, err := uuid.Parse(sv); err != nil {
			msg := a.uuidMsg
			if msg == "" {
				msg = "invalid " + name + " UUID"
			}
			return mcp.NewToolResultError(msg)
		}
	}
	if len(a.enum) > 0 && !containsString(a.enum, sv) {
		msg := a.enumMsg
		if msg == "" {
			msg = name + " must be one of: " + strings.Join(a.enum, ", ")
		}
		return mcp.NewToolResultError(msg)
	}
	if a.maxLength > 0 && len([]rune(sv)) > a.maxLength {
		msg := a.maxLenMsg
		if msg == "" {
			msg = fmt.Sprintf("%s exceeds %d characters", name, a.maxLength)
		}
		return mcp.NewToolResultError(msg)
	}
	return nil
}

// checkRequiredPresent validates presence (and, for strings, non-emptiness —
// matching every legacy `if x == "" { return "x is required" }` check this
// seam replaces) plus basic JSON-type correctness for a single required,
// non-UUID argument.
//
// Non-emptiness is checked against the trimmed value (strings.TrimSpace), not
// the raw value: a whitespace-only string like "   " is not "provided" in any
// meaningful sense and previously slipped past this seam's `sv == ""` check
// while the HTTP layer's equivalent handlers (CreateGoal, UpdateGoal,
// UpdateProject, …) already trimmed first — sprint 8-7 gap F. The stored
// value itself is untouched (decodeToolArgs still decodes the raw string);
// only the required/empty decision uses the trimmed form.
//
// [F1126-03] When the argument is absent or blank the error is the three-way
// report over ALL of required (see required_args.go), with the legacy message
// as its prefix. Type-mismatch errors above still win.
func checkRequiredPresent(args map[string]any, a *argSpec, required []string, blank blankFn) *mcp.CallToolResult {
	raw, present := args[a.name]
	empty := !present
	if present {
		switch a.typ {
		case "string":
			sv, ok := raw.(string)
			if !ok {
				return mcp.NewToolResultError(a.name + " must be a string")
			}
			empty = strings.TrimSpace(sv) == ""
		case argTypeBoolean:
			if _, ok := raw.(bool); !ok {
				return mcp.NewToolResultError(a.name + " must be a boolean")
			}
		case argTypeNumber:
			if _, ok := raw.(float64); !ok {
				return mcp.NewToolResultError(a.name + " must be a number")
			}
		}
	}
	if empty {
		msg := a.requiredMsg
		if msg == "" {
			msg = a.name + " is required"
		}
		return requiredArgsErrorWith(msg, args, required, blank)
	}
	return nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

var uuidType = reflect.TypeOf(uuid.UUID{})

// decodeToolArgs populates out (a pointer to a struct) from args by walking
// its fields via reflection. Each field tagged `mcp:"<arg name>"` is decoded
// according to its Go type:
//
//   - string / bool / int32 / int16: zero value when args[key] is absent
//     (matching the legacy stringArg/boolArg getters this seam replaces); the
//     raw arg value otherwise. An integer that does not fit its field is
//     refused.
//   - *string / *uuid.UUID: nil when args[key] is absent from the map at
//     all (presence-based — needed for preserve-on-omit business logic like
//     handleUpdateProject); populated when the key is present, even with a
//     zero value.
//   - uuid.UUID: the seam only ever decodes this for fields the caller has
//     already validated as required+UUID via validate(), so args[key] is
//     guaranteed present and well-formed; decode still checks defensively
//     rather than trusting that invariant silently.
//
// Any JSON-type mismatch (e.g. a number arg holding a string) returns a
// clear tool error instead of silently decoding a zero value — the decode
// step is the last line of defence against a malformed/adversarial payload
// reaching handler business logic with a silently-wrong field.
func decodeToolArgs[T any](args map[string]any, out *T) *mcp.CallToolResult {
	v := reflect.ValueOf(out).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		key := field.Tag.Get("mcp")
		if key == "" {
			continue
		}
		if errResult := decodeField(args, key, v.Field(i)); errResult != nil {
			return errResult
		}
	}
	return nil
}

// decodeField decodes a single struct field from args[key] per fv's Go type.
func decodeField(args map[string]any, key string, fv reflect.Value) *mcp.CallToolResult {
	raw, present := args[key]
	if !present {
		return nil
	}

	switch {
	case fv.Type() == uuidType:
		return decodeUUIDField(key, raw, fv, false)
	case fv.Kind() == reflect.Ptr && fv.Type().Elem() == uuidType:
		return decodeUUIDField(key, raw, fv, true)
	case fv.Kind() == reflect.String:
		return decodeStringField(key, raw, fv, false)
	case fv.Kind() == reflect.Ptr && fv.Type().Elem().Kind() == reflect.String:
		return decodeStringField(key, raw, fv, true)
	case fv.Kind() == reflect.Bool:
		return decodeBoolField(key, raw, fv, false)
	case fv.Kind() == reflect.Ptr && fv.Type().Elem().Kind() == reflect.Bool:
		return decodeBoolField(key, raw, fv, true)
	case fv.Kind() == reflect.Int32, fv.Kind() == reflect.Int16, fv.Kind() == reflect.Int:
		return decodeIntField(key, raw, fv)
	default:
		return mcp.NewToolResultError(fmt.Sprintf("internal: unsupported arg field type for %s", key))
	}
}

// decodeUUIDField decodes a uuid.UUID (ptr=false) or *uuid.UUID (ptr=true)
// field. For ptr fields, an empty string is a no-op (leaves the pointer nil)
// rather than a parse error — matching every optional-UUID call site's
// existing `if raw != "" { ... }` guard.
func decodeUUIDField(key string, raw any, fv reflect.Value, ptr bool) *mcp.CallToolResult {
	sv, ok := raw.(string)
	if !ok {
		return mcp.NewToolResultError(key + " must be a string")
	}
	if ptr && sv == "" {
		return nil
	}
	id, err := uuid.Parse(sv)
	if err != nil {
		return mcp.NewToolResultError("invalid " + key + " UUID")
	}
	if ptr {
		fv.Set(reflect.ValueOf(&id))
	} else {
		fv.Set(reflect.ValueOf(id))
	}
	return nil
}

// decodeStringField decodes a string (ptr=false) or *string (ptr=true)
// field. The ptr form always sets the pointer when the key is present, even
// to an empty string — presence-based semantics for preserve-on-omit fields.
func decodeStringField(key string, raw any, fv reflect.Value, ptr bool) *mcp.CallToolResult {
	sv, ok := raw.(string)
	if !ok {
		return mcp.NewToolResultError(key + " must be a string")
	}
	if ptr {
		fv.Set(reflect.ValueOf(&sv))
	} else {
		fv.SetString(sv)
	}
	return nil
}

// decodeBoolField decodes a bool (ptr=false) or *bool (ptr=true) field.
func decodeBoolField(key string, raw any, fv reflect.Value, ptr bool) *mcp.CallToolResult {
	bv, ok := raw.(bool)
	if !ok {
		return mcp.NewToolResultError(key + " must be a boolean")
	}
	if ptr {
		fv.Set(reflect.ValueOf(&bv))
	} else {
		fv.SetBool(bv)
	}
	return nil
}

// decodeIntField decodes a JSON number into an int/int16/int32 field,
// rejecting values with a fractional part instead of silently truncating
// them (F9, U12): int64(nv) used to accept
// e.g. priority=2.5 and store 2 with no error at all — the caller had no way
// to know their input was not applied as given. isWholeNumber is the same
// guard requireIntArg (server.go) uses for the non-seam call sites this
// decode path does not cover.
func decodeIntField(key string, raw any, fv reflect.Value) *mcp.CallToolResult {
	nv, ok := raw.(float64)
	if !ok {
		return mcp.NewToolResultError(key + " must be a number")
	}
	if !isWholeNumber(nv) {
		return mcp.NewToolResultError(fmt.Sprintf("%s must be a whole number, got %v", key, nv))
	}
	if !fitsSignedInt(nv, fv.Type().Bits()) { // [F1224-132]
		return mcp.NewToolResultError(fmt.Sprintf("%s is out of range, got %v", key, nv))
	}
	fv.SetInt(int64(nv))
	return nil
}
