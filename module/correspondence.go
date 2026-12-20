// Package main — correspondence.go carries the semantic correspondences that the
// SDK tags cannot express: how an input-only config field is realized as a
// different output-only state field (state-model.md, "effective_config"). These
// are hand-authored per kind (reviewed as code), separate from the generated
// schema so `make oci.generate` stays idempotent. observe applies them to
// complete effective_config so it is directly comparable to intent.
//
// Scope (honest): this covers derivations expressible from the read state alone
// (a boolean from a list's presence, a boolean inversion, a rename). It does NOT
// cover name↔ID resolution (intent name → observed OCID), which needs a further
// provider lookup — that stays out until a resolve step exists.
package main

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"
)

// vcnCorrespondence is the hand-authored derivation contract for the VCN kind.
//
//go:embed correspondence/vcn.json
var vcnCorrespondence []byte

// instanceCorrespondence is the same for the compute instance kind.
//
//go:embed correspondence/instance.json
var instanceCorrespondence []byte

// subnetCorrespondence is the same for the subnet kind.
//
//go:embed correspondence/subnet.json
var subnetCorrespondence []byte

// embeddedCorrespondences is every correspondence contract compiled in. Each is a
// CICEffectiveConfigProfileV1 document: the one definition of how the effective
// configuration of its resource kind follows from the read, which the relay's
// offline verifier takes (pinned by the digest of these exact bytes) and applies
// without knowing a field or a provider. This module applies the same document;
// it keeps no second, hand-written statement of the same rules.
var embeddedCorrespondences = [][]byte{vcnCorrespondence, instanceCorrespondence, subnetCorrespondence}

// profileKind is the kind of a correspondence document of version 1, and profileKindV2 the kind of one that may also derive a value from a
// related read (ruleSelectRelated). A document of version 1 cannot use that rule.
const profileKind = "CICEffectiveConfigProfileV1"

// profileKindV2 is the kind of a correspondence document that may carry ruleSelectRelated.
const profileKindV2 = "CICEffectiveConfigProfileV2"

// derivation fills a config field by a rule: from a state field (bool-from-nonempty,
// bool-invert, rename), or from the list read of another resource (select-unique).
type derivation struct {
	Field string `json:"field"`
	From  string `json:"from"`
	Rule  string `json:"rule"` // bool-from-nonempty | bool-invert | rename | select-unique
	// The members of select-unique: the list read's operation, the equalities of the one matching element ($resource_id stands
	// for the resource read), further equalities that element must satisfy, the member to take, the form it must have and the
	// response header that announces a further page.
	Read             string                     `json:"read"`
	Where            map[string]json.RawMessage `json:"where"`
	Require          map[string]json.RawMessage `json:"require"`
	Pick             string                     `json:"pick"`
	Pattern          string                     `json:"pattern"`
	SinglePageHeader string                     `json:"single_page_header"`
	// The members of select-related: the related read's operation, the member of its answer that has to be the identifier the list named,
	// and the member whose number is taken.
	ThenRead string `json:"then_read"`
	ThenID   string `json:"then_id"`
	ThenPick string `json:"then_pick"`
}

// profileDoc is the part of a correspondence document this module reads: the verifier reads the rest (operations, projection).
type profileDoc struct {
	Kind         string       `json:"kind"`
	ResourceKind string       `json:"resource_kind"`
	Projection   []string     `json:"projection"`
	Derivations  []derivation `json:"derivations"`
}

var (
	// corrCache holds the parsed derivations by resource kind; valid once
	// corrDone is set.
	corrCache map[string][]derivation
	// corrDone records that correspondences has filled corrCache, so the
	// embedded contracts are parsed at most once.
	corrDone bool
)

// correspondences lazily parses the embedded correspondence contracts (not init():
// the host runs no _start; //go:embed data is static).
func correspondences() map[string][]derivation {
	if corrDone {
		return corrCache
	}
	corrDone = true
	corrCache = map[string][]derivation{}
	for _, raw := range embeddedCorrespondences {
		var c profileDoc
		if err := json.Unmarshal(raw, &c); err != nil || (c.Kind != profileKind && c.Kind != profileKindV2) || c.ResourceKind == "" {
			continue
		}
		corrCache[c.ResourceKind] = c.Derivations
	}
	return corrCache
}

// applyDerivations (state rules only: a select-unique value depends on another read and is derived where the module makes it) completes effective_config with the input-only fields derived
// from state (in place). It only sets a field when the source state field is
// present, so a partial read never fabricates a value.
func applyDerivations(kind string, state, eff map[string]json.RawMessage) {
	for _, d := range correspondences()[kind] {
		sv, ok := state[d.From]
		if !ok {
			continue
		}
		switch d.Rule {
		case "bool-from-nonempty":
			eff[d.Field] = boolJSON(jsonNonEmpty(sv))
		case "bool-invert":
			eff[d.Field] = boolJSON(!jsonTrue(sv))
		case "rename":
			eff[d.Field] = sv
		}
	}
}

// ruleSelectUnique is the rule of a value that depends on the list read of another resource.
const ruleSelectUnique = "select-unique"

// ruleSelectRelated is the rule of a value that depends on the list read of another resource and on the read of the object that list names
// (version 2 of the profile).
const ruleSelectRelated = "select-related"

// selectUnique applies a select-unique derivation to the elements of a list that is known to be a whole page: the member d.Pick of
// the one element that satisfies every d.Where equality, provided it also satisfies d.Require and, when d.Pattern is set, has
// the form it names. found is false when no element or several match, or the one does not qualify: nothing is derived. resourceID
// replaces "$resource_id". This is the rule the verifier applies to the recorded list, written once in the profile.
func selectUnique(d derivation, list []map[string]json.RawMessage, resourceID string) (value json.RawMessage, found bool) {
	bind := func(in map[string]json.RawMessage) map[string]json.RawMessage {
		out := make(map[string]json.RawMessage, len(in))
		for k, v := range in {
			if strings.Trim(string(v), `"`) == "$resource_id" {
				q, _ := json.Marshal(resourceID)
				v = q
			}
			out[k] = v
		}
		return out
	}
	satisfies := func(el, eq map[string]json.RawMessage) bool {
		for k, w := range eq {
			v, ok := el[k]
			if !ok || canonicalScalar(v) != canonicalScalar(w) {
				return false
			}
		}
		return true
	}
	where, require := bind(d.Where), bind(d.Require)
	var hit map[string]json.RawMessage
	for _, el := range list {
		if satisfies(el, where) {
			if hit != nil {
				return nil, false
			}
			hit = el
		}
	}
	if hit == nil || !satisfies(hit, require) {
		return nil, false
	}
	v, ok := hit[d.Pick]
	if !ok {
		return nil, false
	}
	if d.Pattern != "" {
		var s string
		re, err := regexp.Compile(d.Pattern)
		if json.Unmarshal(v, &s) != nil || err != nil || !re.MatchString(s) {
			return nil, false
		}
	}
	return v, true
}

// canonicalScalar is the text of a JSON scalar with its outer whitespace trimmed, so that equal scalars compare equal.
func canonicalScalar(raw json.RawMessage) string { return strings.TrimSpace(string(raw)) }

// jsonNonEmpty reports whether a JSON value counts as present: it is false for
// null, [], "", {}, 0 and false (and for an empty text), true for anything else.
// The test is on the text with outer whitespace trimmed, so an empty container
// written with inner whitespace ("[ ]") counts as non-empty.
func jsonNonEmpty(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	switch s {
	case "", "null", "[]", `""`, "{}", "0", "false":
		return false
	}
	return true
}

// jsonTrue reports whether a JSON value is the literal true (outer whitespace
// ignored); anything else, including a missing or null value, is false.
func jsonTrue(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "true"
}

// boolJSON returns b as the JSON literal true or false.
func boolJSON(b bool) json.RawMessage {
	if b {
		return json.RawMessage("true")
	}
	return json.RawMessage("false")
}
