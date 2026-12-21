// Package main — provider.go is the cic:provider ABI domain layer
// (docs/design/specs/provider-abi.md). It has no build tag so the same code is
// compiled into the TinyGo/wasip1 guest (dispatched by abi.go) AND exercised by
// host-side `go test` (provider_test.go) without going through wasm.
//
// Status discipline (three-level, see CIC/CLAUDE.md):
//   - describe  — implemented: deterministic module manifest.
//   - validate  — implemented: schema-conformance against the embedded generated
//     contract (required/unknown/type); reports validation-result.checked.
//   - plan      — implemented: real diff → update/replace/action/noop with
//     concrete provider_operations (HTTP method+path).
//   - execute   — implemented: OCI actuation through the relay's cic-flow.send
//     host capability (the host signs and sends; O-1 WP-04, D-11).
//   - observe   — implemented: signed GET → raw state + effective_config
//     projection + revision (etag).
//   - destroy   — implemented: signed DELETE (the resource's role="delete" op).
//   - invoke    — implemented: a named action operation with its config body.
//   - poll      — implemented: signed GET of an async Work Request → lifecycle.
//
// All eight ops are real; the sign+send ones actuate through the relay's
// cic-flow.send host capability (O-1 WP-04, D-11).
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// abiVersion is the provider interface this module implements.
const abiVersion = "cic:provider@0.1.0"

// providerName is the CIC provider identity this module actuates.
const providerName = "oracle-cloud"

// providerOps is the fixed op set of the cic:provider ABI, in spec order. The
// dispatcher (abi.go) routes exactly these; project.yaml's abi.operations must
// match. describe/validate/plan are host-boundary "none"; the rest are
// "sign+send" (provider-abi.md, "Operation meanings").
var providerOps = []string{
	"describe", "validate", "observe", "plan",
	"execute", "poll", "invoke", "destroy",
}

// ---- schema-payload envelope (provider-abi.md, "Envelope") ----

// schemaPayload crosses the boundary as a schema-tagged, hashed payload. Resource
// data never changes the ABI; it travels here. schema_hash is the hex sha256 of
// the schema the payload validates against; data is the instance, encoded per
// encoding. For canonical-json, data is the raw JSON instance.
type schemaPayload struct {
	SchemaID      string          `json:"schema_id"`
	SchemaVersion string          `json:"schema_version"`
	SchemaHash    string          `json:"schema_hash"`
	Encoding      string          `json:"encoding"`
	Data          json.RawMessage `json:"data"`
}

const (
	// encCanonicalJSON is the payload encoding whose data is a raw JSON
	// instance; it is the only encoding validate, plan and execute decode.
	encCanonicalJSON = "canonical-json"
	// encCBOR is accepted by the envelope check (data must be non-empty) but is
	// not decoded by this module.
	encCBOR = "cbor"
)

// ---- provider-error (provider-abi.md, "Error model") ----

// providerError is a CIC-canonical error. class drives host behaviour;
// provider_code preserves the provider-native code verbatim for evidence.
type providerError struct {
	Class        string `json:"class"`
	ProviderCode string `json:"provider_code,omitempty"`
	Retryable    bool   `json:"retryable"`
	RequestID    string `json:"request_id,omitempty"`
	FieldPath    string `json:"field_path,omitempty"`
	Message      string `json:"message"`
}

// Error classes (provider-abi.md). class is CIC-canonical, not provider-native.
const (
	// classSchema: a schema-payload envelope is malformed (missing tag, bad
	// hash, unknown encoding, undecodable data).
	classSchema = "schema"
	// classValidation: the request or the intent breaks the contract (also OCI
	// 400).
	classValidation = "validation"
	// classConflict: the provider refused a concurrent or stale change (OCI
	// 409/412, If-Match mismatch).
	classConflict = "conflict"
	// classNotFound: the provider reports no such resource (OCI 404, which does
	// not distinguish "deleted" from "not visible to the caller").
	classNotFound = "not-found"
	// classPermission: the provider refused the caller (OCI 401/403).
	classPermission = "permission"
	// classTransport: the request did not complete (the sign or actuate host
	// call failed), or OCI throttled it (429, retryable).
	classTransport = "transport"
	// classProvider: any other provider-side failure (OCI 5xx, retryable; an
	// unmapped status; an unusable response body).
	classProvider = "provider"
	// classInternal: a fault inside the module itself, such as an embedded
	// contract that lacks the operation an op needs.
	classInternal = "internal"
)

// ---- result discriminator ----
//
// Each op returns result<T, provider-error>. On the {data,error} transport wire
// (envelope.go), a DOMAIN error is an expected outcome of a SUCCESSFUL call, so
// it travels in data as the error arm of this discriminator — not in the
// transport error slot, which is reserved for malformed input / internal panics.

// providerResult is the result<T, provider-error> discriminator every op returns
// in the transport's data slot: Status "ok" with Result, or "error" with Error.
type providerResult struct {
	Status string          `json:"status"` // "ok" | "error"
	Result json.RawMessage `json:"result,omitempty"`
	Error  *providerError  `json:"error,omitempty"`
}

// okResult wraps v as the ok arm of providerResult. Its error is a marshalling
// failure, which the dispatcher (abi.go) reports in the transport error slot.
func okResult(v interface{}) ([]byte, error) {
	inner, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(providerResult{Status: "ok", Result: json.RawMessage(inner)})
}

// errResult wraps a domain error as the error arm of providerResult; the call
// itself still succeeds on the transport.
func errResult(pe *providerError) ([]byte, error) {
	return json.Marshal(providerResult{Status: "error", Error: pe})
}

// ---- describe (implemented) ----

// moduleManifest is what Describe returns: the module's identity, ABI version,
// resource kinds, op set, and its declared host imports and capability reach.
type moduleManifest struct {
	Name                 string      `json:"name"`
	Version              string      `json:"version"`
	ABIVersion           string      `json:"abi_version"`
	Provider             string      `json:"provider"`
	ResourceKinds        []string    `json:"resource_kinds"`
	Operations           []string    `json:"operations"`
	Imports              []importReq `json:"imports"`
	RequiredCapabilities capReq      `json:"required_capabilities"`
}

// importReq is a host-function requirement the module declares for its sign+send
// ops (P0.3). Declaration only — names are provisional until settled with the
// relay (relay-requirements.md R1/R2). Mirrors project.yaml abi.imports.
type importReq struct {
	Module    string   `json:"module"`
	Functions []string `json:"functions"`
}

// capReq is a summary of project.yaml's capability_manifest reach, so a host can
// read the module's declared boundary from describe() without parsing the repo.
type capReq struct {
	EgressHosts []string `json:"egress_hosts"`
	SecretOps   []string `json:"secret_ops"`
}

// Describe returns the module manifest: identity, supported resource kinds,
// the fixed op set, and the declared capability reach. Pure, deterministic.
func Describe(auth, data []byte) ([]byte, error) {
	m := moduleManifest{
		Name:       "cic-module-oracle-cloud",
		Version:    "1.0.0",
		ABIVersion: abiVersion,
		Provider:   providerName,
		// Derived from the embedded generated contracts, so describe() always
		// reports exactly the kinds the module can validate/plan.
		ResourceKinds: supportedKinds(),
		Operations:    providerOps,
		// The sign+send host surface this module requires (project.yaml
		// abi.imports): cic-flow.send only. The host signs and sends; the guest
		// has no raw sign or actuate import (O-1 WP-04, D-11).
		Imports: []importReq{
			{Module: "cic-flow", Functions: []string{"send"}},
		},
		RequiredCapabilities: capReq{
			EgressHosts: []string{"*.oraclecloud.com"},
			SecretOps:   []string{"oci/*:sign"},
		},
	}
	return okResult(m)
}

// supportedKinds is the sorted list of resource kinds the module has an embedded
// contract for (contracts.go).
func supportedKinds() []string {
	c := resourceContracts()
	kinds := make([]string, 0, len(c))
	for k := range c {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds
}

// ---- validate (envelope-level implemented; schema-conformance scaffold) ----

// validationRequest is the input of Validate: the resource kind and the intent
// payload to check.
type validationRequest struct {
	Kind   string        `json:"kind"`
	Intent schemaPayload `json:"intent"`
}

// validationResult is the output of Validate. Checked names the checks that
// actually ran ("envelope.well-formed", and "schema-conformance" when it ran), so
// Admissible never claims more than was verified.
type validationResult struct {
	Admissible bool            `json:"admissible"`
	Checked    []string        `json:"checked"` // what was actually verified
	Errors     []providerError `json:"errors,omitempty"`
}

// Validate checks the intent envelope for well-formedness and, when the module
// has an embedded contract for the kind and the envelope has no errors, checks the
// payload against that contract (conformIntent). validation-result.checked lists
// exactly the checks that ran, so for an unknown kind or a malformed envelope a
// caller is never misled into thinking schema-conformance was verified. Pure.
func Validate(auth, data []byte) ([]byte, error) {
	var req validationRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{
			Class: classValidation, Message: "validation-request is not valid JSON: " + err.Error(),
		})
	}

	var errs []providerError
	if req.Kind == "" {
		errs = append(errs, providerError{
			Class: classValidation, FieldPath: "kind", Message: "kind is required",
		})
	}
	errs = append(errs, checkEnvelope("intent", req.Intent)...)

	checked := []string{"envelope.well-formed"}
	// Schema-conformance against the generated contract (P2.3), when one exists
	// for the kind and the envelope decoded as canonical-json. Envelope errors
	// above already cover a malformed payload; only conform when it is usable.
	if c, ok := resourceContracts()[req.Kind]; ok && len(errs) == 0 {
		checked = append(checked, "schema-conformance")
		errs = append(errs, conformIntent(c, req.Intent)...)
	}

	res := validationResult{
		Admissible: len(errs) == 0,
		Checked:    checked,
		Errors:     errs,
	}
	return okResult(res)
}

// conformIntent checks an intent payload against a resource contract: required
// fields present, no unknown/provider-computed fields set (the config contract
// omits output-only fields, so an unknown key is either a typo or an attempt to
// set a computed field), and a coarse JSON-type match per field.
func conformIntent(c resourceContract, intent schemaPayload) []providerError {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(intent.Data, &obj); err != nil {
		return []providerError{{Class: classSchema, FieldPath: "intent.data", Message: "data is not a JSON object"}}
	}
	var errs []providerError
	for _, r := range c.required {
		if _, ok := obj[r]; !ok {
			errs = append(errs, providerError{
				Class: classValidation, FieldPath: "intent.data." + r, Message: "required field missing",
			})
		}
	}
	for name, raw := range obj {
		fd, ok := c.fields[name]
		if !ok {
			errs = append(errs, providerError{
				Class: classSchema, FieldPath: "intent.data." + name,
				Message: "unknown field: not in the config contract (provider-computed fields cannot be set)",
			})
			continue
		}
		if fd.jsonType != "" && !jsonKindMatches(fd.jsonType, raw) {
			errs = append(errs, providerError{
				Class: classSchema, FieldPath: "intent.data." + name,
				Message: "type mismatch: want " + fd.jsonType,
			})
		}
	}
	return errs
}

// jsonKindMatches does a coarse type check by the first significant byte of the
// raw JSON value. null is accepted for any type (tri-state edits). Adequate for
// catching gross type errors without a full JSON-Schema engine in the guest.
func jsonKindMatches(want string, raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return true
	}
	c := s[0]
	switch want {
	case "string":
		return c == '"'
	case "array":
		return c == '['
	case "object":
		return c == '{'
	case "boolean":
		return c == 't' || c == 'f'
	case "integer", "number":
		return c == '-' || (c >= '0' && c <= '9')
	default:
		return true
	}
}

// checkEnvelope validates a schema-payload's structural contract (provider-abi.md
// "Envelope"): required tags present, a known encoding, and — for canonical-json
// — a decodable data instance. Returns one providerError per problem, field_path
// rooted at field.
func checkEnvelope(field string, p schemaPayload) []providerError {
	var errs []providerError
	add := func(path, msg string) {
		errs = append(errs, providerError{Class: classSchema, FieldPath: field + "." + path, Message: msg})
	}
	if p.SchemaID == "" {
		add("schema_id", "schema_id is required")
	}
	if p.SchemaVersion == "" {
		add("schema_version", "schema_version is required")
	}
	if _, err := hex.DecodeString(p.SchemaHash); p.SchemaHash == "" || err != nil {
		add("schema_hash", "schema_hash must be a hex sha256")
	}
	switch p.Encoding {
	case encCanonicalJSON:
		if len(p.Data) == 0 || !json.Valid(p.Data) {
			add("data", "data must be a valid JSON instance for canonical-json encoding")
		}
	case encCBOR:
		if len(p.Data) == 0 {
			add("data", "data is required for cbor encoding")
		}
	default:
		add("encoding", "encoding must be canonical-json or cbor")
	}
	return errs
}

// ---- plan (noop implemented; diff scaffold) ----

// planRequest is the input of Plan: the kind, the desired and observed payloads
// to diff, and the target the plan will run against.
type planRequest struct {
	Kind     string        `json:"kind"`
	Desired  schemaPayload `json:"desired"`
	Observed schemaPayload `json:"observed"`
	// Target is where the plan will run: host, base_path, key_id, resource_id and
	// revision, as Execute will receive them in its binding. host and key_id are
	// required; resource_id is required for an existing resource and empty for one
	// to be created.
	Target execBinding `json:"target"`
}

// executionPlan is the output of Plan and the plan Execute receives back: the
// classified operation, the concrete provider operations in execution order,
// human-readable notes, and the digests that bind it.
type executionPlan struct {
	// PlanDigest identifies everything the plan will execute: kind, contract, desired,
	// observed, operation and the ordered provider operations. TargetDigest identifies
	// where it runs. ExecutionDigest binds the two and is the value an approval names.
	// All are sha256 over canonical JSON; see plan_binding.go.
	PlanDigest      string `json:"plan_digest,omitempty"`
	TargetDigest    string `json:"target_digest,omitempty"`
	ExecutionDigest string `json:"execution_digest,omitempty"`
	// PlanID is the retired identifier. Plan never emits it; it is declared only so that
	// Execute can see a request that still carries one and refuse it.
	PlanID             json.RawMessage     `json:"plan_id,omitempty"`
	Operation          string              `json:"operation"` // create|update|replace|action|noop
	ProviderOperations []providerOperation `json:"provider_operations,omitempty"`
	Notes              []string            `json:"notes,omitempty"`
}

// providerOperation is a concrete OCI operation the plan will run (P2.2 registry
// names + HTTP method/path). A plan carrying these is reviewable and signable
// before any mutation (provider-abi.md: plan/execute split).
type providerOperation struct {
	Operation string `json:"operation"` // e.g. UpdateVcn, ChangeVcnCompartment
	Method    string `json:"method,omitempty"`
	Path      string `json:"path,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// planProviderOps maps the classified operation + changed fields to the concrete
// OCI operations: the resource's role-tagged create/update/delete operation
// (whatever the SDK actually calls it — LaunchInstance, TerminateInstance, …,
// never assumed from a Create/Update/Delete<Resource> name) and each action
// field's own operation (x-cic-action), attaching each one's HTTP method+path
// from the embedded registry. A replace supersedes everything with
// Delete+Create; otherwise a single Update carries the mutable changes and each
// action field contributes its own operation.
func planProviderOps(c resourceContract, op string, changed []string) []providerOperation {
	mk := func(name, reason string) providerOperation {
		po := providerOperation{Operation: name, Reason: reason}
		if h, ok := c.operations[name]; ok {
			po.Method, po.Path = h.method, h.path
		}
		return po
	}
	mkRole := func(role, reason string) providerOperation {
		name, h, ok := c.opByRole(role)
		if !ok {
			return providerOperation{Reason: reason}
		}
		return providerOperation{Operation: name, Method: h.method, Path: h.path, Reason: reason}
	}
	switch op {
	case "noop":
		return nil
	case "replace":
		return []providerOperation{
			mkRole(roleDelete, "immutable field change requires replacement"),
			mkRole(roleCreate, "re-create with the desired configuration"),
		}
	}
	var ops []providerOperation
	hasUpdate := false
	for _, name := range changed {
		fd := c.fields[name]
		switch fd.policy {
		case "mutable":
			hasUpdate = true
		case "action-managed":
			if fd.action != "" {
				ops = append(ops, mk(fd.action, "field "+name+" changed"))
			}
		}
	}
	if hasUpdate {
		ops = append([]providerOperation{mkRole(roleUpdate, "mutable fields changed")}, ops...)
	}
	return ops
}

// Plan produces an execution plan from desired, observed and the target it will run
// on, and the three digests that identify it (plan_digest, target_digest,
// execution_digest; plan_binding.go). Pure, no mutation. Execute repeats this very
// derivation before it signs anything, so what Plan returns is also what Execute will
// accept, and nothing else.
func Plan(auth, data []byte) ([]byte, error) {
	var req planRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{
			Class: classValidation, Message: "plan-request is not valid JSON: " + err.Error(),
		})
	}
	plan, perr := planFromRequest(req, "target")
	if perr != nil {
		return errResult(perr)
	}
	return okResult(plan)
}

// planFromRequest derives the plan and its digests. targetField names the target in a
// refusal: "target" when Plan is called, "binding" when Execute re-derives.
//
// The lifecycle decides what the target must carry. A resource that does not exist yet
// (observed is empty) has no resource_id and is created; an existing resource (observed
// has state) needs a well-formed resource_id; any other combination is refused.
func planFromRequest(req planRequest, targetField string) (executionPlan, *providerError) {
	if envErrs := checkEnvelope("desired", req.Desired); len(envErrs) > 0 {
		return executionPlan{}, &envErrs[0]
	}
	if envErrs := checkEnvelope("observed", req.Observed); len(envErrs) > 0 {
		return executionPlan{}, &envErrs[0]
	}
	// Plan decides "noop" and which fields changed by comparing JSON values, so both
	// payloads must be strict, bounded JSON with exact numbers and no repeated key
	// (cic-canonical-json/1). A payload that is not is refused here instead of being
	// read with the last duplicate winning or a number rounded to a float64.
	for _, pl := range []struct {
		name string
		data json.RawMessage
	}{{"desired.data", req.Desired.Data}, {"observed.data", req.Observed.Data}} {
		if _, err := canonicalJSON(pl.data); err != nil {
			return executionPlan{}, &providerError{Class: classValidation, FieldPath: pl.name,
				Message: pl.name + " is not canonicalizable JSON: " + err.Error()}
		}
	}
	if pe := checkTarget(req.Kind, req.Target, targetField); pe != nil {
		return executionPlan{}, pe
	}

	c, known := resourceContracts()[req.Kind]
	if !known {
		// No generated contract for this kind: only the no-op case is decidable.
		if canonicalEqual(req.Desired.Data, req.Observed.Data) {
			return finishPlan(req, executionPlan{
				Operation: "noop",
				Notes:     []string{"desired == observed; no provider operations"},
			})
		}
		return executionPlan{}, &providerError{
			Class: classInternal, ProviderCode: "PLAN_CONTRACT_UNAVAILABLE", Retryable: false,
			Message: "plan: no generated contract for kind " + req.Kind + "; only the no-op case is decidable.",
		}
	}

	desired, err := decodeObject(req.Desired.Data)
	if err != nil {
		return executionPlan{}, &providerError{Class: classSchema, FieldPath: "desired.data", Message: err.Error()}
	}
	observed, err := decodeObject(req.Observed.Data)
	if err != nil {
		return executionPlan{}, &providerError{Class: classSchema, FieldPath: "observed.data", Message: err.Error()}
	}

	// Lifecycle. No observed state and no resource id: the resource does not exist
	// yet, so the plan is its creation. Observed state without a resource id, or a
	// resource id without observed state, describes no real resource and is refused
	// (cic-module-oracle-cloud#31: an empty observed used to read as "everything
	// changed" and could escalate to a replace that deleted a resource never created).
	switch {
	case len(observed) == 0 && req.Target.ResourceID == "":
		// A create is planned from nothing but the desired config, so the plan
		// must not exist for a config the kind's contract does not accept: a
		// missing required field, a field the caller cannot set, a gross type
		// error. (An update diffs against an existing resource and is judged
		// by what changed; Validate is where a partial intent is reviewed.)
		if errs := conformIntent(c, req.Desired); len(errs) > 0 {
			// conformIntent walks a map: the refusal names the first error by field
			// path, so the same request always gets the same answer.
			sort.Slice(errs, func(i, j int) bool { return errs[i].FieldPath < errs[j].FieldPath })
			pe := errs[0]
			pe.FieldPath = "desired.data" + strings.TrimPrefix(pe.FieldPath, "intent.data")
			return executionPlan{}, &pe
		}
		name, h, ok := c.opByRole(roleCreate)
		if !ok {
			return executionPlan{}, &providerError{Class: classInternal, Message: "no create operation for kind " + req.Kind}
		}
		return finishPlan(req, executionPlan{
			Operation:          "create",
			ProviderOperations: []providerOperation{{Operation: name, Method: h.method, Path: h.path, Reason: "the resource does not exist yet"}},
			Notes:              []string{"create: no observed state and no resource id"},
		})
	case len(observed) == 0:
		return executionPlan{}, &providerError{
			Class: classValidation, FieldPath: "observed.data",
			Message: "observed is empty but " + targetField + ".resource_id names a resource: observed must be the state of an already-existing resource (from Observe())",
		}
	case req.Target.ResourceID == "":
		return executionPlan{}, &providerError{
			Class: classValidation, FieldPath: targetField + ".resource_id",
			Message: targetField + ".resource_id is required: observed describes an existing resource",
		}
	}

	// Diff over the intent's declared fields. An absent desired field is
	// unmanaged (tri-state: don't touch — provider-abi.md payload conventions),
	// so only fields the intent sets are compared. Each changed field escalates
	// the operation by its policy: mutable→update, action-managed→action,
	// create-only/input-only→replace.
	var changed []string
	op := "noop"
	for name, dv := range desired {
		fd, ok := c.fields[name]
		if !ok {
			continue // unknown fields are a validate concern, not plan
		}
		if valueEqual(dv, observed[name]) {
			continue
		}
		changed = append(changed, name)
		op = escalateOp(op, policyOp(fd.policy))
	}
	sort.Strings(changed)

	return finishPlan(req, executionPlan{
		Operation:          op,
		ProviderOperations: planProviderOps(c, op, changed),
		Notes:              planNotes(op, changed),
	})
}

// finishPlan adds the three digests to a derived plan.
func finishPlan(req planRequest, p executionPlan) (executionPlan, *providerError) {
	env, err := planEnvelope(req.Kind, contractDigest(req.Kind), req.Desired, req.Observed, p.Operation, p.ProviderOperations)
	if err != nil {
		return executionPlan{}, &providerError{Class: classValidation, Message: "plan inputs cannot be digested: " + err.Error()}
	}
	p.PlanDigest = digestOf(env)
	p.TargetDigest = digestOf(targetEnvelope(req.Kind, req.Target))
	p.ExecutionDigest = digestOf(executionEnvelope(p.PlanDigest, p.TargetDigest))
	return p, nil
}

// decodeObject decodes a payload's data as a JSON object of raw member values.
// Anything other than an object or null is an error; null decodes to a nil map.
func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("data is not a JSON object")
	}
	return m, nil
}

// valueEqual compares two intent/state field values; an absent value on one side
// only is a change.
func valueEqual(a, b json.RawMessage) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	return canonicalEqual(a, b)
}

// policyOp maps a field's CIC policy to the plan operation a change to it forces.
func policyOp(policy string) string {
	switch policy {
	case "mutable":
		return "update"
	case "action-managed":
		return "action"
	case "create-only", "input-only":
		return "replace"
	default:
		return "update"
	}
}

// escalateOp keeps the most disruptive operation: replace > action > update > noop.
func escalateOp(cur, next string) string {
	rank := map[string]int{"noop": 0, "update": 1, "action": 2, "replace": 3}
	if rank[next] > rank[cur] {
		return next
	}
	return cur
}

// planNotes returns the plan's human-readable explanation: for a noop that
// nothing differs, otherwise the operation and the changed fields. Notes are not
// part of the plan digest.
func planNotes(op string, changed []string) []string {
	if op == "noop" {
		return []string{"desired == observed; no provider operations"}
	}
	return []string{op + ": changed fields " + strings.Join(changed, ", ")}
}

// canonicalEqual reports whether two JSON texts are the same value, by their
// cic-canonical-json/1 form (canonical_json.go): exact numbers, key order and
// whitespace and escape spelling ignored. A text that is not strict JSON, or beyond
// the bounds, is equal to nothing, itself included.
func canonicalEqual(a, b json.RawMessage) bool {
	na, err := canonicalJSON(a)
	if err != nil {
		return false
	}
	nb, err := canonicalJSON(b)
	if err != nil {
		return false
	}
	return string(na) == string(nb)
}

// ---- sign+send ops ----

// Observe/Execute/Poll/Invoke/Destroy all require the relay trust-flow sign+send
// host capability (relay-requirements.md R1/R2): they send through actuateSigned,
// which calls the single cic-flow.send host function — the HOST signs. When the
// host does not provide it (a host build with no injected stand-in), the call
// fails and the op reports a transport error — never a faked success.

// ---- destroy (implemented: signed DELETE) ----

// destroyRequest is the input of Destroy: the kind and the binding naming the
// resource to delete.
type destroyRequest struct {
	Kind    string      `json:"kind"`
	Binding execBinding `json:"binding"`
}

// Destroy tears down a resource with a signed DELETE (the resource's role="delete"
// operation — DeleteVcn, TerminateInstance, …). A 404 is reported as not-found
// (the resource is already gone); otherwise it returns an execution-result with
// the single delete step.
func Destroy(auth, data []byte) ([]byte, error) {
	var req destroyRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "destroy-request is not valid JSON: " + err.Error()})
	}
	opName, op, perr := resolveOp(req.Kind, roleDelete, req.Binding)
	if perr != nil {
		return errResult(perr)
	}
	status, headers, respBody, err := actuateSigned("destroy", req.Binding, op.method, opPath(req.Binding, op.path), nil, req.Binding.Revision)
	if err != nil {
		return errResult(&providerError{Class: classTransport, Message: err.Error()})
	}
	if status == 404 {
		// Short-circuit deliberately (the resource is already gone), but keep
		// OCI's native code/message as evidence — ociError already extracts them
		// and sets Class to not-found for a 404, so reuse it rather than
		// synthesizing a bare providerError that drops them.
		pe := ociError(status, respBody)
		pe.Message = "resource already gone: " + req.Binding.ResourceID + " (" + pe.Message + ")"
		return errResult(pe)
	}
	step := executionStep{
		Operation: opName, HTTPStatus: status,
		OpcRequestID: headers["opc-request-id"], WorkRequestID: headers["opc-work-request-id"],
	}
	result := executionResult{Status: "succeeded"}
	if status >= 400 {
		pe := ociError(status, respBody)
		step.Error, step.ErrorClass, step.ProviderCode = pe.Message, pe.Class, pe.ProviderCode
		result.Status = "failed"
	} else if step.WorkRequestID != "" {
		result.Status = "accepted"
	}
	result.Steps = []executionStep{step}
	return okResult(result)
}

// ---- invoke (implemented: a named non-CRUD action) ----

// invokeRequest is the input of Invoke: the kind, the exact name of an operation
// in the kind's registry, its input fields, and the binding of the target.
type invokeRequest struct {
	Kind      string        `json:"kind"`
	Operation string        `json:"operation"` // e.g. ChangeVcnCompartment
	Config    schemaPayload `json:"config"`    // the action's input fields
	Binding   execBinding   `json:"binding"`
}

// operationResult is the output of Invoke: the outcome of the one operation it ran,
// with the OCI request evidence (status, etag, opc-request-id) and, for an
// accepted async operation, the Work Request id to poll.
type operationResult struct {
	Status        string `json:"status"` // succeeded | accepted | failed
	Operation     string `json:"operation"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	Etag          string `json:"etag,omitempty"`
	OpcRequestID  string `json:"opc_request_id,omitempty"`
	WorkRequestID string `json:"work_request_id,omitempty"` // set when the op is async (202); poll it
	Error         string `json:"error,omitempty"`
}

// Invoke runs a named action operation (start/stop/attach/changeCompartment, …)
// against the resource, carrying the request's config fields as the action body.
// A 202/opc-work-request-id response is reported as "accepted" with the Work
// Request id attached, not a false "succeeded" — the caller polls it to a
// terminal state (see Poll).
func Invoke(auth, data []byte) ([]byte, error) {
	var req invokeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "invoke-request is not valid JSON: " + err.Error()})
	}
	if req.Operation == "" {
		return errResult(&providerError{Class: classValidation, FieldPath: "operation", Message: "operation is required"})
	}
	c, ok := resourceContracts()[req.Kind]
	if !ok {
		return errResult(&providerError{Class: classValidation, FieldPath: "kind", Message: "no contract for kind " + req.Kind})
	}
	if req.Binding.Host == "" || req.Binding.KeyID == "" || req.Binding.ResourceID == "" {
		return errResult(&providerError{Class: classValidation, FieldPath: "binding", Message: "binding.host, binding.key_id and binding.resource_id are required"})
	}
	if pe := validateBindingResourceID(req.Kind, req.Binding.ResourceID); pe != nil {
		return errResult(pe)
	}
	op, ok := c.operations[req.Operation]
	if !ok {
		return errResult(&providerError{Class: classValidation, FieldPath: "operation", Message: "unknown operation for kind: " + req.Operation})
	}

	var body []byte
	if len(req.Config.Data) > 0 {
		body = []byte(req.Config.Data)
	} else {
		body = []byte("{}")
	}
	path := opPath(req.Binding, op.path)
	status, headers, respBody, err := actuateSigned("invoke", req.Binding, op.method, path, body, req.Binding.Revision)
	if err != nil {
		return errResult(&providerError{Class: classTransport, Message: err.Error()})
	}
	res := operationResult{
		Operation: req.Operation, HTTPStatus: status,
		Etag: headers["etag"], OpcRequestID: headers["opc-request-id"],
		WorkRequestID: headers["opc-work-request-id"],
	}
	switch {
	case status >= 400:
		pe := ociError(status, respBody)
		res.Status, res.Error = "failed", pe.Message
	case res.WorkRequestID != "":
		// A clean 202/opc-work-request-id is not done — the caller must poll the
		// Work Request. Surface the id, not a false success (matches Destroy's
		// accepted rule at :610-611, verified against real OCI).
		res.Status = "accepted"
	default:
		res.Status = "succeeded"
	}
	return okResult(res)
}

// ---- poll (implemented: advance an async job toward terminal) ----

// pollRequest is the input of Poll: the binding (host, key and API version) and
// exactly one of WorkRequestID or the legacy Path.
type pollRequest struct {
	Binding execBinding `json:"binding"`
	// WorkRequestID is the id an async execute step returned (work_request_id).
	WorkRequestID string `json:"work_request_id,omitempty"`
	// Path is the legacy alias: only "/<api version>/workRequests/<id>" is accepted.
	Path string `json:"path,omitempty"`
}

// pollResult is the output of Poll: the Work Request's status and progress as OCI
// reports them, and whether that status is terminal.
type pollResult struct {
	WorkStatus      string `json:"work_status"`      // OCI WorkRequest status
	PercentComplete int    `json:"percent_complete"` // 0..100
	Terminal        bool   `json:"terminal"`
	HTTPStatus      int    `json:"http_status"`
}

// Poll GETs an OCI Work Request and reports its lifecycle. terminal is true once the
// job reached SUCCEEDED, FAILED, or CANCELED — the caller stops polling then.
//
// The target of this signed GET is never chosen by the caller. The module builds it
// from a Work Request id (the work_request_id an async execute step returns) and the
// API version in binding.base_path. The legacy `path` field is only an alias: it must
// be exactly "/<api version>/workRequests/<id>" and is reduced to the same id and the
// same canonical path, so it is not a second, looser route. Exactly one of the two
// inputs is accepted. Everything is decided before anything is signed or sent.
func Poll(auth, data []byte) ([]byte, error) {
	var req pollRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "poll-request is not valid JSON: " + err.Error()})
	}
	if req.Binding.Host == "" || req.Binding.KeyID == "" {
		return errResult(&providerError{Class: classValidation, FieldPath: "binding", Message: "binding.host and binding.key_id are required"})
	}
	path, perr := pollTargetPath(req)
	if perr != nil {
		return errResult(perr)
	}
	status, _, respBody, err := actuateSigned("poll", req.Binding, "GET", path, nil, "")
	if err != nil {
		return errResult(&providerError{Class: classTransport, Message: err.Error()})
	}
	if status >= 400 {
		return errResult(ociError(status, respBody))
	}
	// percentComplete arrives as a JSON float ("percentComplete": 100.0), which an
	// int field cannot hold: encoding/json records a type error and leaves that
	// one field zero while still filling the rest of the struct. Decoding it as
	// float64 matches the wire; pollResult keeps it an int because progress is a
	// whole percent to every caller.
	var wr struct {
		Status          string  `json:"status"`
		PercentComplete float64 `json:"percentComplete"`
	}
	// Not discarded: dropping this error is what let a wrong value look real.
	if err := json.Unmarshal(respBody, &wr); err != nil {
		return errResult(&providerError{
			Class:   classProvider,
			Message: "work-request response could not be decoded: " + err.Error(),
		})
	}
	return okResult(pollResult{
		WorkStatus:      wr.Status,
		PercentComplete: int(wr.PercentComplete),
		Terminal:        isTerminalWorkStatus(wr.Status),
		HTTPStatus:      status,
	})
}

// pollTargetPath returns the canonical request path for a poll request, or a
// validation error. Both inputs go through canonicalWorkRequestPath.
func pollTargetPath(req pollRequest) (string, *providerError) {
	if (req.WorkRequestID == "") == (req.Path == "") {
		return "", &providerError{Class: classValidation, FieldPath: "work_request_id",
			Message: "exactly one of work_request_id and path is required"}
	}
	if req.WorkRequestID != "" {
		path, badVersion, badID := canonicalWorkRequestPath(req.Binding.BasePath, req.WorkRequestID)
		if badVersion {
			return "", &providerError{Class: classValidation, FieldPath: "binding.base_path",
				Message: "binding.base_path must be an API version such as /20160918 to poll by work_request_id (got \"" + shortASCII(req.Binding.BasePath) + "\")"}
		}
		if badID {
			return "", &providerError{Class: classValidation, FieldPath: "work_request_id",
				Message: "work_request_id is not a well-formed OCID (got \"" + shortASCII(req.WorkRequestID) + "\")"}
		}
		return path, nil
	}
	// Legacy alias: exactly "/<version>/workRequests/<id>". Splitting on "/" leaves
	// nothing to hide in: an extra segment, a trailing slash or an empty id changes
	// the part count, and a query, fragment or escape ends up inside the id, where
	// the OCID rule refuses it.
	bad := func() (string, *providerError) {
		return "", &providerError{Class: classValidation, FieldPath: "path",
			Message: "path must be exactly /<api version>/workRequests/<work request id> (got \"" + shortASCII(req.Path) + "\")"}
	}
	parts := strings.Split(req.Path, "/")
	if len(parts) != 4 || parts[0] != "" || parts[2] != "workRequests" {
		return bad()
	}
	version := "/" + parts[1]
	if req.Binding.BasePath != "" && req.Binding.BasePath != version {
		return bad()
	}
	path, badVersion, badID := canonicalWorkRequestPath(version, parts[3])
	if badVersion || badID {
		return bad()
	}
	return path, nil
}

// canonicalWorkRequestPath is the one place a Work Request path is built and
// checked: version must be "/" and 8 digits (an OCI API version such as /20160918),
// id a well-formed OCID of ANY type (OCI documents several Work Request types, so
// there is no allow-list). It says nothing about who may poll that Work Request or
// whether it belongs to a plan: those are other layers.
func canonicalWorkRequestPath(version, id string) (path string, badVersion, badID bool) {
	badVersion = !apiVersionOK(version)
	badID = !wellFormedOCID("", id)
	if badVersion || badID {
		return "", badVersion, badID
	}
	return version + "/workRequests/" + id, false, false
}

// apiVersionOK reports whether v is "/" followed by exactly 8 ASCII digits.
func apiVersionOK(v string) bool {
	if len(v) != 9 || v[0] != '/' {
		return false
	}
	for i := 1; i < 9; i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

// isTerminalWorkStatus reports whether an OCI Work Request status is final:
// SUCCEEDED, FAILED or CANCELED (also the CANCELLED spelling), in any case.
func isTerminalWorkStatus(s string) bool {
	switch strings.ToUpper(s) {
	case "SUCCEEDED", "FAILED", "CANCELED", "CANCELLED":
		return true
	default:
		return false
	}
}

// shortASCII returns s cut to 40 bytes with every control or non-ASCII byte shown
// as "?", so a caller-supplied string can be quoted in an error as one short line.
func shortASCII(s string) string {
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '?'
		}
		return r
	}, s)
}

// checkPlanAgainstRegistry is the second layer of the execution boundary (M3): a
// plan step runs only if the registry of the kind defines its operation, with
// exactly the registry's HTTP method and path template. The plan can name an
// operation; it cannot invent one or override what the registry says it is. The
// comparison is exact (case, placeholder name, trailing slash): Plan itself copies
// method and path from the registry, so any difference is not a plan Plan made.
// A read-role operation is refused too (D-M3-1): it belongs to observe.
// The whole plan is checked here, before the first step is signed or sent.
func checkPlanAgainstRegistry(c resourceContract, ops []providerOperation) *providerError {
	for i, po := range ops {
		field := fmt.Sprintf("plan.provider_operations[%d]", i)
		reg, ok := c.operations[po.Operation]
		if !ok {
			return &providerError{Class: classValidation, FieldPath: field,
				Message: "operation " + shortASCII(po.Operation) + " is not defined for " + c.kind}
		}
		// A read is Observe's job, not a plan step: Plan never emits one, and Execute
		// does not run one even when it matches the registry exactly (D-M3-1).
		if reg.role == roleRead {
			return &providerError{Class: classValidation, FieldPath: field,
				Message: "operation " + po.Operation + " is a read, not an executable plan step: use observe"}
		}
		if po.Method != reg.method || po.Path != reg.path {
			return &providerError{Class: classValidation, FieldPath: field,
				Message: "method or path of " + po.Operation + " differs from the registry (" + reg.method + " " + reg.path + ")"}
		}
	}
	return nil
}

// validateBindingResourceID is the first layer of the binding contract: the id a
// caller supplies in binding.resource_id is spliced into a SIGNED request path, so
// it must be a well-formed OCID of the kind's type, decided before anything is
// signed or sent. It says nothing about whether the id is the right resource or
// whether the caller may act on it: those are other layers.
func validateBindingResourceID(kind, id string) *providerError {
	if wellFormedOCID(kind, id) {
		return nil
	}
	shown := shortASCII(id)
	return &providerError{Class: classValidation, FieldPath: "binding.resource_id",
		Message: "binding.resource_id is not a well-formed OCID of the type for " + kind + " (got \"" + shown + "\")"}
}

// resolveOp looks up a resource's lifecycle operation by role (read/create/
// update/delete — see roleRead etc.) and validates the binding — shared by the
// CRUD ops. Returns the operation's actual registry name (LaunchInstance,
// TerminateInstance, …), not one assumed from the resource's Go name.
func resolveOp(kind, role string, b execBinding) (string, httpOp, *providerError) {
	c, ok := resourceContracts()[kind]
	if !ok {
		return "", httpOp{}, &providerError{Class: classValidation, FieldPath: "kind", Message: "no contract for kind " + kind}
	}
	if b.Host == "" || b.KeyID == "" || b.ResourceID == "" {
		return "", httpOp{}, &providerError{Class: classValidation, FieldPath: "binding", Message: "binding.host, binding.key_id and binding.resource_id are required"}
	}
	if pe := validateBindingResourceID(kind, b.ResourceID); pe != nil {
		return "", httpOp{}, pe
	}
	name, op, ok := c.opByRole(role)
	if !ok {
		return "", httpOp{}, &providerError{Class: classInternal, Message: "no " + role + " operation for kind " + kind}
	}
	return name, op, nil
}

// ---- observe (implemented: read current state + effective_config) ----

// observeRequest is the input of Observe: the kind and the binding naming the
// resource to read.
type observeRequest struct {
	Kind    string      `json:"kind"`
	Binding execBinding `json:"binding"`
}

// observation is the output of Observe: the raw state, its config-surface
// projection, and the evidence of the read.
type observation struct {
	State            map[string]json.RawMessage `json:"state"`            // raw provider state as read
	EffectiveConfig  map[string]json.RawMessage `json:"effective_config"` // config-surface projection, comparable to intent
	ProviderMetadata provMeta                   `json:"provider_metadata"`
}

// provMeta is the provider-side evidence of a read: the resource id, its etag
// (the revision used for optimistic concurrency), the OCI request id, and when it
// was observed.
type provMeta struct {
	ResourceID   string `json:"resource_id"`
	Etag         string `json:"etag,omitempty"`
	OpcRequestID string `json:"opc_request_id,omitempty"`
	ObservedAt   string `json:"observed_at,omitempty"`
}

// Observe reads the current provider state with a signed GET (the resource's
// role="read" operation) and returns the raw state plus effective_config — the
// config-surface projection that is directly comparable to intent (so plan
// diffs like against like). The revision (etag) is first-class for optimistic
// concurrency.
func Observe(auth, data []byte) ([]byte, error) {
	var req observeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "observe-request is not valid JSON: " + err.Error()})
	}
	if req.Binding.Host == "" || req.Binding.KeyID == "" || req.Binding.ResourceID == "" {
		return errResult(&providerError{Class: classValidation, FieldPath: "binding", Message: "binding.host, binding.key_id and binding.resource_id are required"})
	}
	c, ok := resourceContracts()[req.Kind]
	if !ok {
		return errResult(&providerError{Class: classValidation, FieldPath: "kind", Message: "no contract for kind " + req.Kind})
	}
	if pe := validateBindingResourceID(req.Kind, req.Binding.ResourceID); pe != nil {
		return errResult(pe)
	}
	_, getOp, ok := c.opByRole(roleRead)
	if !ok {
		return errResult(&providerError{Class: classInternal, Message: "no read operation for kind " + req.Kind})
	}

	path := opPath(req.Binding, getOp.path)
	status, headers, respBody, err := actuateSigned("observe", req.Binding, getOp.method, path, nil, "")
	if err != nil {
		return errResult(&providerError{Class: classTransport, Message: err.Error()})
	}
	if status >= 400 {
		return errResult(ociError(status, respBody))
	}

	var state map[string]json.RawMessage
	if err := json.Unmarshal(respBody, &state); err != nil {
		return errResult(&providerError{Class: classProvider, Message: "provider response is not a JSON object"})
	}
	// effective_config: the structural config-surface projection, then the
	// semantic derivations that realize input-only fields from state.
	eff := effectiveConfig(c, state)
	applyDerivations(req.Kind, state, eff)
	if req.Kind == computeInstanceKind {
		// the relation to the subnet is not in the instance's state: one more read, and only a proven relation is reported
		// A subnetId in the instance's own state is not that proof (the provider does not read it back from the instance): it is dropped
		// from the effective configuration unless the VNIC attachment proves the value, which then replaces it.
		delete(eff, "subnetId")
		if rel := observeInstanceSubnet(req.Binding, state); rel.State == covObserved {
			eff["subnetId"] = json.RawMessage(strconv.Quote(rel.SubnetID))
		}
		// likewise the boot volume and its size: two more reads, the second of the identifier the first named, and only a proven value is reported
		if bv, ok := observeInstanceBootVolume(req.Binding, state); ok {
			eff["bootVolume"] = bv
		}
	}
	return okResult(observation{
		State:           state,
		EffectiveConfig: eff,
		ProviderMetadata: provMeta{
			ResourceID:   req.Binding.ResourceID,
			Etag:         headers["etag"],
			OpcRequestID: headers["opc-request-id"],
			ObservedAt:   nowFunc().Format(observedAtFormat),
		},
	})
}

// effectiveConfig projects raw provider state onto the config surface: the subset
// of state fields the contract declares settable. This is the normalized,
// read-only view comparable to intent — provider-computed fields and operational
// state are dropped, so a subsequent plan compares like against like.
func effectiveConfig(c resourceContract, state map[string]json.RawMessage) map[string]json.RawMessage {
	eff := map[string]json.RawMessage{}
	for name := range c.fields {
		if v, ok := state[name]; ok {
			eff[name] = v
		}
	}
	return eff
}

// ---- execute (implemented against the relay cic-flow host module, R1/R2) ----

// executeRequest is the input of Execute: the plan with its digests, the desired
// and observed payloads it was derived from, the config to send, and the binding.
type executeRequest struct {
	Kind string        `json:"kind"`
	Plan executionPlan `json:"plan"` // the plan, with its three digests
	// Desired and Observed are the inputs the plan was derived from. Execute derives
	// the plan from them again and requires it to match Plan, so the plan it runs is
	// the one that follows from them.
	Desired  schemaPayload `json:"desired"`
	Observed schemaPayload `json:"observed"`
	Config   schemaPayload `json:"config"` // must be the same JSON value as desired.data
	Binding  execBinding   `json:"binding"`
}

// execBinding carries the provider coordinates the module needs to actuate: the
// service host, the OCI API version prefix, the OCI keyId (public:
// tenancy/user/fingerprint), and the target resource id for path templating.
// Not secret; supplied with the intent.
type execBinding struct {
	Host     string `json:"host"`      // e.g. iaas.eu-frankfurt-1.oraclecloud.com
	BasePath string `json:"base_path"` // OCI API version prefix, e.g. /20160918 (core); prepended to op paths
	// KeyID is informational only since O-1 WP-04: the HOST owns the key identifier and builds the
	// Authorization header. The guest neither signs nor names a key; it is kept because the binding
	// shape is part of the published request schema and callers still supply it.
	KeyID string `json:"key_id"` // <tenancyOCID>/<userOCID>/<fingerprint>
	// BindingDigest is the digest of the deployment-policy binding of ResourceID. It is supplied by
	// the caller (never derived here) and validated by the host against the operator policy before
	// anything is signed (contract SS-03).
	BindingDigest string `json:"binding_digest"`
	ResourceID    string `json:"resource_id"` // ocid1.vcn... — fills {vcnId}/{subnetId} path params
	Revision      string `json:"revision"`    // observed etag; sent as If-Match on mutations (optimistic concurrency)
}

// opPath is the full request path for an operation: the API version prefix from
// the binding + the registry path with {param}s filled from the resource id.
func opPath(b execBinding, rawPath string) string {
	return b.BasePath + templatePath(rawPath, b.ResourceID)
}

// executionResult is the output of Execute and Destroy: the overall status and
// one executionStep per provider operation that ran.
type executionResult struct {
	Status string          `json:"status"` // succeeded | failed
	Steps  []executionStep `json:"steps"`
	// ExecutionDigest echoes the digest of the plan and target that ran, so a receipt
	// names exactly what was executed. Set by Execute only.
	ExecutionDigest string `json:"execution_digest,omitempty"`
}

// executionStep is the record of one signed provider request: the operation, the
// OCI response evidence, the Work Request id when it is async, the created
// resource id for a create, and the error when it failed.
type executionStep struct {
	Operation     string `json:"operation"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	Etag          string `json:"etag,omitempty"`
	OpcRequestID  string `json:"opc_request_id,omitempty"`
	WorkRequestID string `json:"work_request_id,omitempty"` // set when the op is async (202); poll it
	// ResourceID is the OCID of the resource a role="create" step created, read
	// from the create response's own "id". Set on create steps only, so every
	// other step's bytes are unchanged (omitempty). It is NEVER echoed from
	// binding.resource_id: a create's path carries no resource id (/vcns), so the
	// binding cannot know it — only the provider's answer can.
	ResourceID   string `json:"resource_id,omitempty"`
	Error        string `json:"error,omitempty"`
	ErrorClass   string `json:"error_class,omitempty"`   // CIC class (conflict/not-found/…)
	ProviderCode string `json:"provider_code,omitempty"` // OCI-native code, verbatim
}

// ociError maps an OCI error response to a CIC provider-error. OCI 4xx/5xx bodies
// are {"code": "...", "message": "..."}; the HTTP status drives the CIC-canonical
// class, and the native code is preserved for evidence (provider-abi.md error
// model + concurrency: 409/412 → conflict, never a silent overwrite).
func ociError(status int, body []byte) *providerError {
	var oe struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	json.Unmarshal(body, &oe)
	pe := &providerError{ProviderCode: oe.Code, Message: oe.Message}
	if pe.Message == "" {
		pe.Message = "provider returned HTTP " + strconv.Itoa(status)
	}
	switch {
	case status == 400:
		pe.Class = classValidation
	case status == 401 || status == 403:
		pe.Class = classPermission
	case status == 404:
		pe.Class = classNotFound
	case status == 409 || status == 412:
		pe.Class = classConflict
	case status == 429:
		pe.Class, pe.Retryable = classTransport, true
	case status >= 500:
		pe.Class, pe.Retryable = classProvider, true
	default:
		pe.Class = classProvider
	}
	return pe
}

// observedAtFormat is the RFC 1123 GMT layout of provider_metadata.observed_at. It is an
// observation timestamp, NOT a request header: the request date is set by the host.
const observedAtFormat = "Mon, 02 Jan 2006 15:04:05 GMT"

// nowFunc is the clock, injectable for deterministic tests.
var nowFunc = func() time.Time { return time.Now().UTC() }

// Execute runs an approved plan verbatim: for each provider_operation it renders
// the OCI body, builds the draft-cavage canonical string, has the host sign it
// (cic-flow.sign), assembles the Authorization header, and sends the request
// (cic-flow.actuate). It stops at the first failing step. The module never sees
// the key; the host enforces egress + scope from the signed manifest.
func Execute(auth, data []byte) ([]byte, error) {
	var req executeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "execute-request is not valid JSON: " + err.Error()})
	}
	c, derived, config, pe := checkExecuteRequest(req)
	if pe != nil {
		return errResult(pe)
	}
	result := executeSteps(c, req.Plan.ProviderOperations, config, req.Binding)
	result.ExecutionDigest = derived.ExecutionDigest
	return okResult(result)
}

// checkExecuteRequest runs every check that stands before a plan is acted on, for execute and for a proposal alike: the binding,
// the resource id, the registry (M3), the plan binding (M4a) and the desired config. It returns the kind's contract, the plan
// derived again and the config.
func checkExecuteRequest(req executeRequest) (resourceContract, executionPlan, map[string]json.RawMessage, *providerError) {
	var none resourceContract
	if req.Binding.Host == "" || req.Binding.KeyID == "" {
		return none, executionPlan{}, nil, &providerError{Class: classValidation, FieldPath: "binding", Message: "binding.host and binding.key_id are required"}
	}
	c, ok := resourceContracts()[req.Kind]
	if !ok {
		return none, executionPlan{}, nil, &providerError{Class: classValidation, FieldPath: "kind", Message: "no contract for kind " + req.Kind}
	}
	// binding.resource_id is spliced into the path of every step whose EXECUTED path
	// has a placeholder (templatePath), and into every step the registry does not
	// know as a create. The decision follows the path that will really be sent, not
	// only the role of the operation NAME: a plan may carry a create's name with a
	// path that needs the id. Decide once, before any step runs, so a plan never
	// half-executes on a bad id. An unknown operation name counts as non-create.
	for _, po := range req.Plan.ProviderOperations {
		if c.operations[po.Operation].role != roleCreate || pathSplicesID(po.Path) {
			if pe := validateBindingResourceID(req.Kind, req.Binding.ResourceID); pe != nil {
				return none, executionPlan{}, nil, pe
			}
			break
		}
	}

	// M3, independent of the M1 id check above: every step must be an operation of
	// this kind's registry with exactly the registry's method and path. Decided for
	// the whole plan before any step runs.
	if pe := checkPlanAgainstRegistry(c, req.Plan.ProviderOperations); pe != nil {
		return none, executionPlan{}, nil, pe
	}

	// M4a: the plan, the desired and observed state it comes from, and the target it
	// runs on must agree with each other and with the plan derived from them again.
	derived, pe := checkPlanBinding(req)
	if pe != nil {
		return none, executionPlan{}, nil, pe
	}
	config, err := decodeObject(req.Desired.Data)
	if err != nil {
		return none, executionPlan{}, nil, &providerError{Class: classSchema, FieldPath: "desired.data", Message: err.Error()}
	}
	return c, derived, config, nil
}

// checkPlanBinding is the M4a gate. Before anything is signed it requires that the
// request names no retired plan_id and carries all three digests and both payloads;
// that the plan derived again from desired, observed and the target has the same
// operation and the same provider operations in the same order as the plan received
// (a derivation, not just a digest check: swapping an update for an M3-valid delete
// is caught here); that the three digests match the ones computed here; and that the
// config is the same JSON value as desired.data.
//
// A request that passes is internally consistent. That is all it shows: not that the
// plan was approved, that the caller may run it, or that it has not run before.
func checkPlanBinding(req executeRequest) (executionPlan, *providerError) {
	missing := func(field string) *providerError {
		return &providerError{Class: classValidation, FieldPath: field, Message: field + " is required"}
	}
	if len(req.Plan.PlanID) > 0 {
		return executionPlan{}, &providerError{Class: classValidation, FieldPath: "plan.plan_id",
			Message: "plan_id is retired: send plan_digest, target_digest and execution_digest"}
	}
	for _, d := range []struct{ field, value string }{
		{"plan.plan_digest", req.Plan.PlanDigest},
		{"plan.target_digest", req.Plan.TargetDigest},
		{"plan.execution_digest", req.Plan.ExecutionDigest},
	} {
		if d.value == "" {
			return executionPlan{}, missing(d.field)
		}
	}
	// An absent payload decodes to an empty or JSON-null Data; neither is a payload.
	if isAbsent(req.Desired.Data) {
		return executionPlan{}, missing("desired.data")
	}
	if isAbsent(req.Observed.Data) {
		return executionPlan{}, missing("observed.data")
	}

	derived, pe := planFromRequest(planRequest{
		Kind: req.Kind, Desired: req.Desired, Observed: req.Observed, Target: req.Binding,
	}, "binding")
	if pe != nil {
		return executionPlan{}, pe
	}
	if req.Plan.Operation != derived.Operation {
		return executionPlan{}, &providerError{Class: classValidation, FieldPath: "plan.operation",
			Message: "plan.operation is " + shortASCII(req.Plan.Operation) + ", the plan derived from desired and observed is " + derived.Operation}
	}
	got, want := req.Plan.ProviderOperations, derived.ProviderOperations
	if len(got) != len(want) {
		return executionPlan{}, &providerError{Class: classValidation, FieldPath: "plan.provider_operations",
			Message: fmt.Sprintf("the plan has %d provider operations, the plan derived from desired and observed has %d", len(got), len(want))}
	}
	for i := range want {
		if got[i].Operation != want[i].Operation || got[i].Method != want[i].Method || got[i].Path != want[i].Path {
			return executionPlan{}, &providerError{Class: classValidation, FieldPath: fmt.Sprintf("plan.provider_operations[%d]", i),
				Message: "this step differs from the plan derived from desired and observed (" + want[i].Operation + ")"}
		}
	}
	for _, d := range []struct{ field, got, want string }{
		{"plan.plan_digest", req.Plan.PlanDigest, derived.PlanDigest},
		{"plan.target_digest", req.Plan.TargetDigest, derived.TargetDigest},
		{"plan.execution_digest", req.Plan.ExecutionDigest, derived.ExecutionDigest},
	} {
		if d.got != d.want {
			return executionPlan{}, &providerError{Class: classValidation, FieldPath: d.field,
				Message: d.field + " does not match the digest computed from the request"}
		}
	}
	if !canonicalEqual(req.Config.Data, req.Desired.Data) {
		return executionPlan{}, &providerError{Class: classValidation, FieldPath: "config.data",
			Message: "config.data is not the same JSON value as desired.data"}
	}
	return derived, nil
}

// isAbsent reports whether a payload's data is missing: empty, or exactly the
// text null.
func isAbsent(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// executeSteps runs the provider operations in order and stops at the first failing
// step. It assumes the plan has passed every gate in Execute; it decides nothing about
// whether the plan may run.
func executeSteps(c resourceContract, ops []providerOperation, config map[string]json.RawMessage, b execBinding) executionResult {
	result := executionResult{Status: "succeeded"}
	async := false
	for _, po := range ops {
		step, fatal := executeOne(c, po, config, b)
		result.Steps = append(result.Steps, step)
		if step.WorkRequestID != "" {
			async = true
		}
		if fatal {
			result.Status = "failed"
			break
		}
	}
	// A clean run with an outstanding Work Request is "accepted", not "succeeded"
	// — the caller polls to reach a terminal state.
	if result.Status == "succeeded" && async {
		result.Status = "accepted"
	}
	return result
}

// executeOne runs a single provider operation: render → cic-flow.send (the host
// signs and sends). fatal is true when the step failed and the plan must stop.
func executeOne(c resourceContract, po providerOperation, config map[string]json.RawMessage, b execBinding) (executionStep, bool) {
	step := executionStep{Operation: po.Operation}
	body := renderBody(c, po, config)

	status, headers, respBody, err := actuateSigned("execute", b, po.Method, opPath(b, po.Path), body, b.Revision)
	if err != nil {
		step.Error = err.Error()
		return step, true
	}
	step.HTTPStatus = status
	step.Etag = headers["etag"]
	step.OpcRequestID = headers["opc-request-id"]
	// An async op (202 Accepted, or an opc-work-request-id) is not done — the
	// caller must poll the Work Request. Surface the id, not a false success.
	step.WorkRequestID = headers["opc-work-request-id"]
	if status >= 400 {
		pe := ociError(status, respBody)
		step.Error, step.ErrorClass, step.ProviderCode = pe.Message, pe.Class, pe.ProviderCode
		return step, true
	}
	// A create is the one step whose outcome cannot be re-derived from its input:
	// the new resource's OCID exists only in the provider's answer, and a caller
	// that loses it cannot observe, update or destroy what it just made. So a
	// create that answered 2xx without a usable id is a FAILED step, not a silent
	// success — see createdResourceID for why that is the safe direction.
	if c.operations[po.Operation].role == roleCreate {
		id, pe := createdResourceID(c.kind, respBody, status, step.WorkRequestID)
		if pe != nil {
			step.Error, step.ErrorClass, step.ProviderCode = pe.Message, pe.Class, pe.ProviderCode
			return step, true
		}
		step.ResourceID = id
	}
	return step, false
}

// createdResourceID extracts the created resource's OCID from a create
// response's "id". It never invents or guesses one: every answer it cannot read
// as a well-formed id of the expected kind is an error.
//
// Failing is deliberate and it is the SAFE direction. The provider answered 2xx,
// so the resource very likely exists while its id is lost to us; the message
// says so, because the tempting repair — call create again — would create a
// SECOND resource. There is no retry here, by design: Execute runs the approved
// plan verbatim and the recovery decision (reconcile by listing, or discard)
// belongs to the caller, who alone knows the intent.
//
// status and workRequestID only choose the wording of the failure, never its
// outcome. A 202 that carries a Work Request means the provider ACCEPTED the
// create: the resource's final state is not known yet, so the message must not say
// it was created, and it points at the Work Request instead. Every other 2xx keeps
// the original "was created" wording.
func createdResourceID(kind string, body []byte, status int, workRequestID string) (string, *providerError) {
	fail := func(detail string) *providerError {
		msg := "create returned 2xx, so the resource was created, but its id is unknown (" +
			detail + "); do NOT retry the create — a second create would duplicate the " +
			"resource. Reconcile against the provider (list/read) to recover the id."
		if status == 202 && workRequestID != "" {
			msg = "the provider accepted the create (HTTP 202) and returned Work Request " + workRequestID +
				", but the response carries no usable id (" + detail + "); the resource's final state " +
				"is not known yet; do NOT retry the create — check the Work Request's state instead, " +
				"because a second create could duplicate the resource."
		}
		return &providerError{Class: classProvider, Retryable: false, Message: msg}
	}
	raw, why := topLevelID(body)
	if why != "" {
		return "", fail(why)
	}
	var id string
	if err := json.Unmarshal(raw, &id); err != nil {
		return "", fail(`the "id" member is not a JSON string`)
	}
	if id == "" {
		return "", fail(`the response body carries no non-empty "id"`)
	}
	if !wellFormedOCID(kind, id) {
		shown := id
		if len(shown) > 80 {
			shown = shown[:80] + "..."
		}
		return "", fail("the id " + strconv.Quote(shown) + " is not a well-formed " + ocidPrefixForKind(kind) + "<...> OCID")
	}
	return id, nil
}

// topLevelID reads body as exactly ONE JSON object and returns the raw value of
// its "id" member. It is deliberately stricter than json.Unmarshal into a struct,
// which keeps the LAST of repeated keys and matches keys case-insensitively: a
// resource id must never be decided by "last one wins". It therefore refuses a
// repeated "id" (even with two valid strings), any other spelling of the key
// ("ID", "Id", ...), a missing "id", and anything after the object. Members other
// than "id", and the contents of nested values, are skipped without being read.
// A non-empty why means the body is refused.
func topLevelID(body []byte) (id json.RawMessage, why string) {
	notObject := func(err error) string {
		if err != nil {
			return "the response body is not a single JSON object: " + err.Error()
		}
		return "the response body is not a single JSON object"
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, notObject(err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, notObject(nil)
	}
	seen := 0
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, notObject(err)
		}
		key, ok := kt.(string)
		if !ok {
			return nil, notObject(nil)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, notObject(err)
		}
		if strings.EqualFold(key, "id") {
			if key != "id" {
				return nil, `the response body has a member spelled "` + key + `" next to or instead of "id": the id would be ambiguous`
			}
			seen++
			id = v
		}
	}
	if end, err := dec.Token(); err != nil {
		return nil, notObject(err)
	} else if d, ok := end.(json.Delim); !ok || d != '}' {
		return nil, notObject(nil)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "the response body has data after the JSON object"
	}
	switch {
	case seen == 0:
		return nil, `the response body carries no non-empty "id"`
	case seen > 1:
		return nil, `the response body repeats the "id" member`
	}
	return id, ""
}

// maxOCIDLen bounds an id we are willing to carry; real OCIDs are far shorter.
const maxOCIDLen = 255

// wellFormedOCID reports whether id is an OCID of the type kind creates:
//
//	ocid1 . <type> . <realm> [. <region>] [. <future use>] . <unique id>
//
// that is 4 to 6 dot-separated segments. The first is "ocid1", the second is the
// resource type derived from kind, the others use only [A-Za-z0-9_-]; the realm
// and region segments may be empty (the repo's fixtures use "ocid1.vcn..z" and
// "ocid1.vcn.oc1..xyz") but the unique id may not. Nothing else is accepted:
// the id is later spliced into a SIGNED request path, so it must never carry
// "/", "?", "#", "%", "{", "}", whitespace or any non-ASCII byte.
//
// An empty kind accepts any non-empty, well-formed type segment (used for Work
// Request ids, whose type OCI documents as several different values).
func wellFormedOCID(kind, id string) bool {
	if len(id) > maxOCIDLen {
		return false
	}
	parts := strings.Split(id, ".")
	if len(parts) < 4 || len(parts) > 6 || parts[0] != "ocid1" {
		return false
	}
	if want := strings.TrimSuffix(strings.TrimPrefix(ocidPrefixForKind(kind), "ocid1."), "."); want != "" {
		if parts[1] != want {
			return false
		}
	} else if !ocidSegmentOK(parts[1], true) {
		return false
	}
	for i := 2; i < len(parts); i++ {
		if !ocidSegmentOK(parts[i], i == len(parts)-1) {
			return false
		}
	}
	return true
}

// ocidSegmentOK reports whether s is made only of [A-Za-z0-9_-] and, when
// nonEmpty, is not empty.
func ocidSegmentOK(s string, nonEmpty bool) bool {
	if nonEmpty && s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ocidPrefixForKind is the OCID prefix a kind's resources must carry: OCI names
// the type segment after the resource ("ocid1.vcn.", "ocid1.subnet.",
// "ocid1.instance."), which is the last segment of the CIC kind. Derived rather
// than hard-coded so the check stays correct for every kind the module carries.
func ocidPrefixForKind(kind string) string {
	if i := strings.LastIndexByte(kind, ':'); i >= 0 && i+1 < len(kind) {
		return "ocid1." + kind[i+1:] + "."
	}
	return "ocid1."
}

// ociSigningProfile and ociKeyRef are the identifiers the guest names in a cic-flow.send request.
// The signing profile is a host-side component (D-11): the guest does not build the canonical
// string, the date, the content digest or the Authorization header, and it never names a key or a
// key identifier beyond this manifest handle.
const (
	// ociSigningProfile names the host-side signing profile that builds the OCI canonical string.
	ociSigningProfile = "http-signature:oci:draft-cavage@1"
	// ociKeyRef is the manifest key handle the host resolves to an actual key; it is not a key id.
	ociKeyRef = "oci/default"
)

// sendRequest is the structured cic-flow.send request (relay pkg/hostsign wireRequest v1). It has
// no field for a signature, an Authorization header, a date, a limit or a key.
type sendRequest struct {
	V              int        `json:"v"`
	SigningProfile string     `json:"signing_profile"`
	KeyRef         string     `json:"key_ref"`
	Request        sendHTTP   `json:"request"`
	Intent         sendIntent `json:"intent"`
}

// sendHTTP is the structural description of the HTTP request the host is asked to sign and send.
type sendHTTP struct {
	Method  string            `json:"method"`
	Host    string            `json:"host"`
	Path    string            `json:"path"`
	Query   map[string]string `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    *sendBody         `json:"body,omitempty"`
}

// sendBody carries the request body as base64; absent when there is no body.
type sendBody struct {
	Base64 string `json:"base64"`
}

// sendIntent names what the call is for, so the host can validate it against the operator policy
// (contract SS-03): the ABI operation, the target resource id and the caller-supplied binding digest.
type sendIntent struct {
	Operation     string `json:"operation"`
	ResourceID    string `json:"resource_id"`
	BindingDigest string `json:"binding_digest"`
}

// sendResponse is the part of the cic-flow.send answer the guest reads. A host-level error (not a
// v1 answer at all) arrives as {"error","code"}.
type sendResponse struct {
	Outcome string     `json:"outcome"`
	Denial  *sendFault `json:"denial"`
	Failure *sendFault `json:"failure"`
	HTTP    *struct {
		Status     int               `json:"status"`
		Headers    map[string]string `json:"headers"`
		BodyBase64 string            `json:"body_base64"`
	} `json:"http"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// sendFault is a named denial or failure of the host: the code is the contract code (POLICY_PATH,
// POLICY_METHOD, SIGNER_ERROR, ...), which the guest surfaces verbatim instead of masking it.
type sendFault struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// buildSendHTTP is the structural description of one request: the path is split from its query, If-Match is the guest's one
// header and the body, when there is one, travels as base64.
func buildSendHTTP(b execBinding, method, path string, body []byte, ifMatch string) sendHTTP {
	hr := sendHTTP{Method: method, Host: b.Host, Path: path}
	// The policy validates path and query separately (SS-03), so a path that already carries a
	// query string is split into the two structural fields rather than sent as one opaque string.
	if i := strings.IndexByte(path, '?'); i >= 0 {
		hr.Path = path[:i]
		hr.Query = map[string]string{}
		for _, kv := range strings.Split(path[i+1:], "&") {
			k, v, _ := strings.Cut(kv, "=")
			hr.Query[k] = v
		}
	}
	// If-Match (optimistic concurrency) is a guest header: the host adds it to the wire request and
	// decides whether the signing profile covers it. The guest may not set date/host/authorization/
	// content-length/x-content-sha256 — those are the host's (ForbiddenRequestHeaders).
	if ifMatch != "" {
		hr.Headers = map[string]string{"if-match": ifMatch}
	}
	if len(body) > 0 {
		hr.Body = &sendBody{Base64: base64.StdEncoding.EncodeToString(body)}
	}
	return hr
}

// marshalSend is the structured cic-flow.send request for one HTTP request and its intent.
func marshalSend(operation string, b execBinding, hr sendHTTP) []byte {
	reqJSON, _ := json.Marshal(sendRequest{
		V:              1,
		SigningProfile: ociSigningProfile,
		KeyRef:         ociKeyRef,
		Request:        hr,
		Intent:         sendIntent{Operation: operation, ResourceID: b.ResourceID, BindingDigest: b.BindingDigest},
	})
	return reqJSON
}

// actuateSigned is the shared sign+send core used by observe, execute, invoke, destroy and poll:
// it describes the request structurally (method, host, path, query, intent, body) and hands it to
// cic-flow.send. The HOST validates the target against the operator policy, builds the canonical
// string, signs it with a key the guest cannot name, sends it, and answers with the HTTP result
// only. operation is the ABI operation name carried as the intent. The error text keeps the host's
// contract code so a denial is never mistaken for a transport hiccup.
func actuateSigned(operation string, b execBinding, method, path string, body []byte, ifMatch string) (status int, headers map[string]string, respBody []byte, err error) {
	hr := buildSendHTTP(b, method, path, body, ifMatch)
	reqJSON := marshalSend(operation, b, hr)
	raw, err := callHostSend(reqJSON)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("send: %s", err.Error())
	}
	var resp sendResponse
	if uerr := json.Unmarshal(raw, &resp); uerr != nil {
		return 0, nil, nil, fmt.Errorf("send: unreadable host answer")
	}
	switch {
	case resp.Error != "":
		if resp.Code != "" {
			return 0, nil, nil, fmt.Errorf("send: %s: %s", resp.Code, resp.Error)
		}
		return 0, nil, nil, fmt.Errorf("send: %s", resp.Error)
	case resp.Outcome == "denied" && resp.Denial != nil:
		return 0, nil, nil, fmt.Errorf("send denied: %s", resp.Denial.Code)
	case resp.Outcome == "failed" && resp.Failure != nil:
		return 0, nil, nil, fmt.Errorf("send failed: %s", resp.Failure.Code)
	case resp.Outcome == "completed" && resp.HTTP != nil:
		respBody, _ = base64.StdEncoding.DecodeString(resp.HTTP.BodyBase64)
		return resp.HTTP.Status, resp.HTTP.Headers, respBody, nil
	}
	return 0, nil, nil, fmt.Errorf("send: unexpected host answer")
}

// renderBody builds the OCI request body for one operation from the desired
// config, keyed by the operation's lifecycle role (from the embedded registry,
// never from its Go name — LaunchInstance is role="create", TerminateInstance
// is role="delete"): create carries all settable fields; update the mutable
// ones; an action its own field(s); delete none.
func renderBody(c resourceContract, po providerOperation, config map[string]json.RawMessage) []byte {
	role := c.operations[po.Operation].role
	if role == roleDelete {
		return nil
	}
	fields := map[string]json.RawMessage{}
	switch role {
	case roleCreate:
		for name := range c.fields {
			if v, ok := config[name]; ok {
				fields[name] = v
			}
		}
	case roleUpdate:
		for name, fd := range c.fields {
			if fd.policy == "mutable" {
				if v, ok := config[name]; ok {
					fields[name] = v
				}
			}
		}
	default: // action operation (e.g. ChangeVcnCompartment); keyed by exact name
		for name, fd := range c.fields {
			if fd.policy == "action-managed" && fd.action == po.Operation {
				if v, ok := config[name]; ok {
					fields[name] = v
				}
			}
		}
	}
	out, _ := json.Marshal(fields)
	return out
}

// pathSplicesID reports whether templatePath would put the resource id into path.
// It mirrors templatePath's own rule (a "{" followed later by a "}"), so the two
// cannot disagree about what counts as a placeholder.
func pathSplicesID(path string) bool {
	i := strings.IndexByte(path, '{')
	return i >= 0 && strings.IndexByte(path[i:], '}') >= 0
}

// templatePath replaces each {param} segment with the bound resource id, so a
// registry path like /vcns/{vcnId} targets the concrete resource.
//
// It is a single left-to-right pass over the path: the inserted id is copied
// literally and is never scanned again, so an id that itself contains "{...}"
// cannot make the substitution loop (it used to re-scan its own output without
// end). For an id with no "{" the result is exactly what the previous
// re-scanning loop produced. It does NOT escape the id: callers that hand it an
// id from an untrusted source must validate it first (createdResourceID does).
func templatePath(path, resourceID string) string {
	var out strings.Builder
	for {
		i := strings.IndexByte(path, '{')
		if i < 0 {
			break
		}
		j := strings.IndexByte(path[i:], '}')
		if j < 0 {
			break
		}
		out.WriteString(path[:i])
		out.WriteString(resourceID)
		path = path[i+j+1:]
	}
	out.WriteString(path)
	return out.String()
}
