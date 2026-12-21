// Package main — instance_boot_volume.go observes the boot volume of a compute instance and its size, as a read only.
//
// The size the instance was launched with is not the size of the volume it boots from: GetInstance reports only what was asked for. OCI keeps
// the relation in the boot volume attachment (a separate resource that names the instance and the volume), and the size in the boot volume.
// Observe therefore makes two more signed reads for an instance: the attachments of that instance (one page, in its availability domain and
// compartment), and the one boot volume that list names as attached. The identifier of the second read is the one the first read named, and the
// host admits no other (the send policy's related read); the answer has to name the same identifier as its own. Nothing is created,
// changed or detached, and the boot volume has no lifecycle of its own here: it is read as a part of the instance's observation.
//
// A value is reported only when both reads prove it. Anything less leaves bootVolume out of effective_config (a partial read never
// fabricates a value), and the Observe answer is still ok for the instance itself:
//
//	a read that got no answer, an error status, or a body of the wrong shape
//	a paged attachment list (opc-next-page): the list is incomplete
//	no attached attachment of this instance, or more than one, or an identifier that is not a boot volume's
//	an answer that names another identifier than the one asked for, or a size that is not a non-negative number
//
// The rule is the profile's (correspondence/instance.json), written once and applied here and by the relay's offline verifier.
package main

import (
	"encoding/json"
	"net/url"
	"strings"
)

// bootVolumeAttachmentsPath and bootVolumesPath are the OCI core API paths below the binding's base path.
const (
	// bootVolumeAttachmentsPath is the path of the boot volume attachment list.
	bootVolumeAttachmentsPath = "/bootVolumeAttachments"
	// bootVolumesPath is the path prefix of a boot volume read.
	bootVolumesPath = "/bootVolumes/"
)

// isNonNegativeNumber reports whether s is a JSON number (RFC 8259) that is not negative. It is written out and not a regular expression held
// in a package variable: the host runs no _start, so a package variable that needs an initializer is never set in the module.
func isNonNegativeNumber(s string) bool {
	i, n := 0, len(s)
	digits := func() int {
		start := i
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i - start
	}
	if i < n && s[i] == '0' {
		i++
	} else if i < n && s[i] >= '1' && s[i] <= '9' {
		digits()
	} else {
		return false
	}
	if i < n && s[i] == '.' {
		i++
		if digits() == 0 {
			return false
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if digits() == 0 {
			return false
		}
	}
	return i == n
}

// bootVolumeDerivation is the profile's rule for the instance's bootVolume.
func bootVolumeDerivation() (derivation, bool) {
	for _, d := range correspondences()[computeInstanceKind] {
		if d.Field == "bootVolume" && d.Rule == ruleSelectRelated {
			return d, true
		}
	}
	return derivation{}, false
}

// deriveBootVolume turns the outcome of the attachment list read into the identifier of the instance's boot volume, then asks readVolume
// for that one volume and turns its answer into {id, <then_pick>}. It is pure but for readVolume: no clock. found is false whenever either
// read does not prove the value.
func deriveBootVolume(d derivation, instanceID string, attach getOutcome, nextPage string, readVolume func(id string) getOutcome) (value json.RawMessage, found bool) {
	if attach.Transport != "" || attach.Status < 200 || attach.Status > 299 || nextPage != "" {
		return nil, false
	}
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(attach.Body, &list); err != nil || list == nil {
		return nil, false
	}
	picked, ok := selectUnique(d, list, instanceID)
	var id string
	if !ok || json.Unmarshal(picked, &id) != nil || id == "" {
		return nil, false
	}
	vol := readVolume(id)
	if vol.Transport != "" || vol.Status < 200 || vol.Status > 299 {
		return nil, false
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(vol.Body, &answer); err != nil || answer == nil {
		return nil, false
	}
	var named string
	if json.Unmarshal(answer[d.ThenID], &named) != nil || named != id {
		return nil, false
	}
	size, held := answer[d.ThenPick]
	if !held || !isNonNegativeNumber(strings.TrimSpace(string(size))) {
		return nil, false
	}
	quoted, _ := json.Marshal(id)
	out, _ := json.Marshal(map[string]json.RawMessage{"id": quoted, d.ThenPick: json.RawMessage(strings.TrimSpace(string(size)))})
	return out, true
}

// bootAttachmentsQueryPath is the request path of the boot volume attachment list for one instance, query included.
func bootAttachmentsQueryPath(b execBinding, compartmentID, availabilityDomain, instanceID string) string {
	q := url.Values{}
	q.Set("compartmentId", compartmentID)
	q.Set("availabilityDomain", availabilityDomain)
	q.Set("instanceId", instanceID)
	return b.BasePath + bootVolumeAttachmentsPath + "?" + q.Encode()
}

// observeInstanceBootVolume makes the signed reads for an instance and returns {id, size} when they prove it. state is the instance state just
// read: its compartmentId and availabilityDomain are the only inputs the list needs, and a missing one is a value that is not observed, never
// a guess. The list is read under the operation the profile names, the volume under the related operation it names.
func observeInstanceBootVolume(b execBinding, state map[string]json.RawMessage) (json.RawMessage, bool) {
	var comp, ad string
	if raw, ok := state["compartmentId"]; !ok || json.Unmarshal(raw, &comp) != nil || !wellFormedOCID("", comp) {
		return nil, false
	}
	if raw, ok := state["availabilityDomain"]; !ok || json.Unmarshal(raw, &ad) != nil || ad == "" {
		return nil, false
	}
	d, ok := bootVolumeDerivation()
	if !ok {
		return nil, false
	}
	status, headers, body, err := actuateSigned(d.Read, b, "GET", bootAttachmentsQueryPath(b, comp, ad, b.ResourceID), nil, "")
	attach := getOutcome{Status: status, Body: body}
	if err != nil {
		attach = getOutcome{Transport: err.Error()}
	}
	return deriveBootVolume(d, b.ResourceID, attach, headers[d.SinglePageHeader], func(id string) getOutcome {
		vs, _, vb, verr := actuateSigned(d.ThenRead, b, "GET", b.BasePath+bootVolumesPath+id, nil, "")
		if verr != nil {
			return getOutcome{Transport: verr.Error()}
		}
		return getOutcome{Status: vs, Body: vb}
	})
}
