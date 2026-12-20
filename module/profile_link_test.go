//go:build !wasip1

package main

// profile_link_test.go ties the module's correspondence documents to the relay's offline verifier. Each document is a
// CICEffectiveConfigProfileV1 that the operator pins by the sha256 of its exact bytes; the verifier applies it. The digests below
// are the same constants the relay's own test pins for its copy of these documents, so a document changed on one side only fails
// the test of that side, and the two cannot drift into two definitions unnoticed.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"sort"
	"testing"
)

// pinnedProfileDigests are the digests of the correspondence documents the relay pins (its test holds the same values).
var pinnedProfileDigests = map[string]string{
	"cic:network:vcn":      "sha256:81d5c26b320b1d9cb80714a0eaee958d2e2595e1fb91d4f2b2a96592889b5e65",
	"cic:compute:instance": "sha256:bf445bef3b1d82d0722063bebcf16dc003cd6d6438be2c6ef9928608a353da1b",
	"cic:network:subnet":   "sha256:d864247eb3afb41b1760a5b2000b8224fe7713b5a26ae7309e3e9b03db173af2",
}

func TestTheCorrespondenceDocumentsAreTheOnesTheVerifierPins(t *testing.T) {
	docs := map[string][]byte{"cic:network:vcn": vcnCorrespondence, "cic:compute:instance": instanceCorrespondence, "cic:network:subnet": subnetCorrespondence}
	for kind, raw := range docs {
		sum := sha256.Sum256(raw)
		if got := "sha256:" + hex.EncodeToString(sum[:]); got != pinnedProfileDigests[kind] {
			t.Errorf("%s: the document is %s, the verifier pins %s: change both together", kind, got, pinnedProfileDigests[kind])
		}
	}
}

func TestTheProfilesProjectionIsTheContractsFieldsAndItIsTheOneDefinition(t *testing.T) {
	for kind, raw := range map[string][]byte{"cic:network:vcn": vcnCorrespondence, "cic:compute:instance": instanceCorrespondence, "cic:network:subnet": subnetCorrespondence} {
		var p profileDoc
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if (p.Kind != profileKind && p.Kind != profileKindV2) || p.ResourceKind != kind {
			t.Errorf("%s: kind %q resource_kind %q", kind, p.Kind, p.ResourceKind)
		}
		var fields []string
		for f := range resourceContracts()[kind].fields {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		if !reflect.DeepEqual(fields, p.Projection) {
			t.Errorf("%s: the profile's projection %v is not the contract's fields %v: the module and the verifier would project two things", kind, p.Projection, fields)
		}
		if !sort.StringsAreSorted(p.Projection) {
			t.Errorf("%s: the projection is not sorted", kind)
		}
		// the module reads its derivations from this very document
		if len(correspondences()[kind]) != len(p.Derivations) || (len(p.Derivations) > 0 && !reflect.DeepEqual(correspondences()[kind], p.Derivations)) {
			t.Errorf("%s: the module's derivations are not the document's", kind)
		}
	}
}

func TestEveryDerivationOfTheDocumentsIsOneTheModuleApplies(t *testing.T) {
	for kind, ds := range correspondences() {
		for _, d := range ds {
			switch d.Rule {
			case "bool-from-nonempty", "bool-invert", "rename":
				if d.From == "" {
					t.Errorf("%s.%s: a state rule without a source field", kind, d.Field)
				}
			case ruleSelectUnique:
				if d.Read == "" || len(d.Where) == 0 || d.Pick == "" || d.SinglePageHeader == "" {
					t.Errorf("%s.%s: an incomplete select-unique", kind, d.Field)
				}
			case ruleSelectRelated:
				if d.Read == "" || len(d.Where) == 0 || d.Pick == "" || d.SinglePageHeader == "" || d.ThenRead == "" || d.ThenID == "" || d.ThenPick == "" || d.Pattern == "" {
					t.Errorf("%s.%s: an incomplete select-related", kind, d.Field)
				}
			default:
				t.Errorf("%s.%s: rule %q is not one the module applies", kind, d.Field, d.Rule)
			}
		}
	}
}
