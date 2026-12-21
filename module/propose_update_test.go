//go:build !wasip1

package main

// propose_update_test.go: the update of an existing VCN is proposed by the same mechanism as the create. The guest builds the request
// (PUT on the named resource, If-Match the observed revision, a body of mutable fields only), hands it to the host as a proposal under
// the proposal intent, sends nothing, and refuses what execute refuses and what is no update.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

const (
	updVcnID    = "ocid1.vcn.oc1.eu-frankfurt-1.aaaaaaaaaaaa"
	updRevision = "etag-observed-1"
)

func updBinding() execBinding {
	return execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "tenancy/user/fp", ResourceID: updVcnID, Revision: updRevision}
}

func vcnUpdate(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindVcn, providerOperation{Operation: "UpdateVcn", Method: "PUT", Path: "/vcns/{vcnId}"}, `{"displayName":"renamed-vcn"}`, updBinding())
}

func proposeOpOverWasm(t *testing.T, mock *cicFlowMock, op string, req executeRequest) envelope {
	t.Helper()
	ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
	raw, _ := json.Marshal(req)
	return callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, op, "{}", string(raw))
}

func TestTheModuleProposesTheUpdateOverTheRealGuest(t *testing.T) {
	requireFreshGuest(t)
	mock := &cicFlowMock{Capture: true}
	env := proposeOpOverWasm(t, mock, opUpdateVcn, vcnUpdate(t))
	if string(env.Error) != "null" {
		t.Fatalf("transport error %s", env.Error)
	}
	var res struct {
		Status string         `json:"status"`
		Result proposalResult `json:"result"`
	}
	if err := json.Unmarshal(env.Data, &res); err != nil || res.Status != "ok" {
		t.Fatalf("not an ok result: %v %s", err, env.Data)
	}
	if mock.sendCount() != 1 || mock.signCount() != 0 || mock.actuateCount() != 0 {
		t.Fatalf("sends=%d signs=%d actuates=%d, want 1/0/0", mock.sendCount(), mock.signCount(), mock.actuateCount())
	}
	sent := mock.lastSend(t)
	if sent.Operation != proposalIntent || sent.Method != "PUT" || sent.Path != "/20160918/vcns/"+updVcnID || sent.ResourceID != updVcnID {
		t.Errorf("proposal = %s %s intent %q/%q", sent.Method, sent.Path, sent.Operation, sent.ResourceID)
	}
	if len(sent.Headers) != 1 || sent.Headers["if-match"] != updRevision {
		t.Errorf("the update is conditional on the observed revision, headers %v", sent.Headers)
	}
	sum := sha256.Sum256(sent.Body)
	if res.Result.BodySHA256 != "sha256:"+hex.EncodeToString(sum[:]) || res.Result.Method != "PUT" || res.Result.Path != sent.Path {
		t.Errorf("the module's report %+v is not what it handed to the host", res.Result)
	}
	var body map[string]any
	if json.Unmarshal(sent.Body, &body) != nil || body["displayName"] != "renamed-vcn" || len(body) != 1 {
		t.Errorf("the proposed body is %s: an update carries the fields it changes and no create-only one", sent.Body)
	}
}

func TestAnUpdateProposalIsRefusedWhereExecuteOrTheUpdateRulesWouldRefuse(t *testing.T) {
	requireFreshGuest(t)
	noRev := updBinding()
	noRev.Revision = ""
	for name, c := range map[string]struct {
		op    string
		build func() executeRequest
	}{
		"a create offered to update_vcn":  {opUpdateVcn, func() executeRequest { return vcnCreate(t) }},
		"an update offered to create_vcn": {opCreateVcn, func() executeRequest { return vcnUpdate(t) }},
		"no observed revision": {opUpdateVcn, func() executeRequest {
			return m4aForOp(t, kindVcn, providerOperation{Operation: "UpdateVcn", Method: "PUT", Path: "/vcns/{vcnId}"}, `{"displayName":"renamed-vcn"}`, noRev)
		}},
		"another kind": {opUpdateVcn, func() executeRequest {
			b := updBinding()
			b.ResourceID = "ocid1.subnet.oc1.eu-frankfurt-1.aaaaaaaaaaaa"
			return m4aForOp(t, "cic:network:subnet", providerOperation{Operation: "UpdateSubnet", Method: "PUT", Path: "/subnets/{subnetId}"}, `{"displayName":"s"}`, b)
		}},
		"a tampered plan": {opUpdateVcn, func() executeRequest { r := vcnUpdate(t); r.Plan.ProviderOperations[0].Path = "/vcns"; return r }},
		"a resource id that is not a VCN's": {opUpdateVcn, func() executeRequest {
			r := vcnUpdate(t)
			r.Binding.ResourceID = "ocid1.vcn.oc1..a/../../subnets/x"
			return r
		}},
	} {
		mock := &cicFlowMock{Capture: true}
		env := proposeOpOverWasm(t, mock, c.op, c.build())
		if mock.sendCount() != 0 || strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("%s: sends=%d data=%s", name, mock.sendCount(), env.Data)
		}
	}
	// a host that does not take the proposal leaves no proposal (the same as for the create)
	for name, mock := range map[string]*cicFlowMock{
		"refused by the send policy":   {Refuse: func(n int, c cicFlowSend) (string, string, string) { return "denied", "POLICY_OPERATION", "" }},
		"answered as a completed send": {Reply: func(n int, c cicFlowCall) cicFlowReply { return cicFlowReply{Status: 200, Body: "{}"} }},
	} {
		env := proposeOpOverWasm(t, mock, opUpdateVcn, vcnUpdate(t))
		if strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("%s: reported a proposal: %s", name, env.Data)
		}
	}
}
