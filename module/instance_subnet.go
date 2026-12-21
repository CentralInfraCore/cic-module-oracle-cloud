// Package main — instance_subnet.go observes the CURRENT relation between a compute instance and its
// subnet, as a read only.
//
// The relation is not in the instance's own state: GetInstance returns no subnet, and the instance's
// subnetId / createVnicDetails fields are input-only (they are accepted at launch and never read back).
// OCI keeps the relation in the VNIC attachment, a separate resource that names the instance, the VNIC
// and the subnet. Observe therefore makes ONE more signed read for an instance — the attachments of
// that instance in its compartment — and realizes the input-only `subnetId` config field from it, the
// same way correspondence.go realizes the VCN's input-only fields from its state. No VNIC lifecycle is
// added: nothing is created, changed or detached, and no VNIC is fetched on its own.
//
// What the value is: the provider coordinate (the subnet OCID) of the instance's primary VNIC, as OCI
// reports it now. It is NOT the logical reference of the model (cic-reference, a logical_id), and nothing
// here maps one to the other: the reference-resolution step that would do so does not exist, and the
// registry's network_space_ref discrepancy stays open until it does. A caller that needs the logical
// subnet has to resolve this coordinate itself.
//
// A relation is reported only when the read PROVES it. Anything less leaves subnetId out of
// effective_config (a partial read never fabricates a value), and the Observe answer is still ok for the
// instance itself:
//
//	the list read gave no answer, an error status, or a body that is not a list of objects
//	the answer is paged (opc-next-page): the list is incomplete
//	no live (ATTACHED) attachment of this instance, or more than one
//	the one live attachment is not the primary VNIC (nicIndex 0), or its subnetId is not a subnet OCID
//
// The last two lines are the profile's rule (correspondence/instance.json), written once and applied here and by
// the relay's offline verifier. An attachment that is changing (ATTACHING, DETACHING) or gone does not count as
// live and no longer blocks the relation; a changing one beside a live primary VNIC leaves the live one's subnet.
//
// Status: the derivation is pure and unit-tested; the signed read is tested against the MOCK host only.
// Nothing here has been measured against a real OCI tenancy, and the host's send policy does not yet
// admit a query-bound list read, so the relay cannot execute it until the host side adds that. The
// committed module.wasm is not rebuilt by this change: the artifact the relay loads does not contain it.
package main

import (
	"encoding/json"
	"net/url"
)

// vnicAttachmentsPath is the OCI core API path of the VNIC attachment list, below the binding's base path.
const vnicAttachmentsPath = "/vnicAttachments"

// computeInstanceKind is the kind whose Observe reads the attachments.
const computeInstanceKind = "cic:compute:instance"

// subnetRelation is the verdict of reading the attachments of one instance.
type subnetRelation struct {
	// SubnetID is the provider coordinate of the primary VNIC's subnet; empty unless State is covObserved.
	SubnetID string
	// State says whether the relation was observed; it is never covObserved without a SubnetID.
	State coverageState
	// Why is a short fixed reason for a state other than covObserved.
	Why string
}

// relationUnobserved is a verdict that says nothing was learned.
func relationUnobserved(why string) subnetRelation {
	return subnetRelation{State: covUnobserved, Why: why}
}

// relationUnknown is a verdict for an answer that was read but cannot be trusted.
func relationUnknown(why string) subnetRelation {
	return subnetRelation{State: covUnknown, Why: why}
}

// deriveInstanceSubnet turns the outcome of the attachment list read into the relation of instanceID. It is pure:
// no network, no clock. nextPage is the opc-next-page header of the answer.
func deriveInstanceSubnet(instanceID string, o getOutcome, nextPage string) subnetRelation {
	if o.Transport != "" {
		return relationUnobserved("the attachment read got no answer")
	}
	if o.Status < 200 || o.Status > 299 {
		return relationUnknown("the attachment read was refused or failed")
	}
	if nextPage != "" {
		return relationUnknown("the attachment list is paged: it is incomplete")
	}
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(o.Body, &list); err != nil || list == nil {
		return relationUnknown("the attachment answer is not a list of objects")
	}
	// the rule is the profile's, the one the offline verifier applies to the recorded list: the unique live attachment of this
	// instance, which must also be the primary one and name a subnet OCID
	rule, ok := subnetDerivation()
	if !ok {
		return relationUnknown("the correspondence profile of the instance has no subnet rule")
	}
	v, found := selectUnique(rule, list, instanceID)
	var id string
	if !found || json.Unmarshal(v, &id) != nil {
		return relationUnknown("no single live primary attachment with a subnet OCID: omission is not proof that there is no subnet")
	}
	return subnetRelation{SubnetID: id, State: covObserved}
}

// subnetDerivation is the profile's rule for the instance's subnetId.
func subnetDerivation() (derivation, bool) {
	for _, d := range correspondences()[computeInstanceKind] {
		if d.Field == "subnetId" && d.Rule == ruleSelectUnique {
			return d, true
		}
	}
	return derivation{}, false
}

// attachmentsQueryPath is the request path of the attachment list for one instance in one compartment, query
// included; actuateSigned splits it into the structural path and query the host's policy checks separately.
func attachmentsQueryPath(b execBinding, compartmentID, instanceID string) string {
	q := url.Values{}
	q.Set("compartmentId", compartmentID)
	q.Set("instanceId", instanceID)
	return b.BasePath + vnicAttachmentsPath + "?" + q.Encode()
}

// observeInstanceSubnet makes the one extra signed read for an instance and returns the relation. state is the
// instance state just read; its compartmentId is the only input the list needs. A missing compartmentId is a
// relation that is not observed, never a guess.
func observeInstanceSubnet(b execBinding, state map[string]json.RawMessage) subnetRelation {
	var comp string
	if raw, ok := state["compartmentId"]; !ok || json.Unmarshal(raw, &comp) != nil || !wellFormedOCID("", comp) {
		return relationUnobserved("the instance state has no usable compartmentId")
	}
	rule, ok := subnetDerivation()
	if !ok {
		return relationUnknown("the correspondence profile of the instance has no subnet rule")
	}
	// the read is made under the operation the profile names for it (its own entry in the operator's send policy, with its own path and
	// query), not under "observe": that entry names the read of the instance itself, one path, and a list read cannot be admitted under it
	status, headers, body, err := actuateSigned(rule.Read, b, "GET", attachmentsQueryPath(b, comp, b.ResourceID), nil, "")
	if err != nil {
		return deriveInstanceSubnet(b.ResourceID, getOutcome{Transport: err.Error()}, "")
	}
	return deriveInstanceSubnet(b.ResourceID, getOutcome{Status: status, Body: body}, headers["opc-next-page"])
}
