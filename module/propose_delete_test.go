//go:build !wasip1

package main

// propose_delete_test.go: the delete of an existing VCN is proposed by the same mechanism as the create and the update. The guest
// builds the request (DELETE on the named resource, If-Match the observed revision, no body), hands it to the host as a proposal under
// the proposal intent, sends nothing, and refuses what is no delete of a VCN.

import (
	"encoding/json"
	"strings"
	"testing"
)

type deleteReq struct {
	Kind    string      `json:"kind"`
	Binding execBinding `json:"binding"`
}

func proposeDeleteOverWasm(t *testing.T, mock *cicFlowMock, req any) envelope {
	t.Helper()
	ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
	raw, _ := json.Marshal(req)
	return callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, opDeleteVcn, "{}", string(raw))
}

func TestTheModuleProposesTheDeleteOverTheRealGuest(t *testing.T) {
	requireFreshGuest(t)
	mock := &cicFlowMock{Capture: true}
	env := proposeDeleteOverWasm(t, mock, deleteReq{Kind: kindVcn, Binding: updBinding()})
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
	if sent.Operation != proposalIntent || sent.Method != "DELETE" || sent.Path != "/20160918/vcns/"+updVcnID || sent.ResourceID != updVcnID {
		t.Errorf("proposal = %s %s intent %q/%q", sent.Method, sent.Path, sent.Operation, sent.ResourceID)
	}
	if len(sent.Headers) != 1 || sent.Headers["if-match"] != updRevision {
		t.Errorf("the delete is conditional on the observed revision, headers %v", sent.Headers)
	}
	if len(sent.Body) != 0 {
		t.Errorf("a delete carries no body, got %q", sent.Body)
	}
	if res.Result.Method != "DELETE" || res.Result.Path != sent.Path || res.Result.Operation != "DeleteVcn" || res.Result.ExecutionDigest == "" {
		t.Errorf("the module's report %+v is not what it handed to the host", res.Result)
	}
	// the same request gives the same digest, another revision another one
	m2 := &cicFlowMock{Capture: true}
	again := proposeDeleteOverWasm(t, m2, deleteReq{Kind: kindVcn, Binding: updBinding()})
	if string(again.Data) != string(env.Data) {
		t.Errorf("a proposal is a function of its input")
	}
	b := updBinding()
	b.Revision = "etag-other"
	m3 := &cicFlowMock{Capture: true}
	other := proposeDeleteOverWasm(t, m3, deleteReq{Kind: kindVcn, Binding: b})
	if string(other.Data) == string(env.Data) {
		t.Errorf("the revision is not in what the proposal reports")
	}
}

func TestADeleteProposalIsRefusedWhereItIsNoDeleteOfAVcn(t *testing.T) {
	requireFreshGuest(t)
	noRev, noRes, badRes := updBinding(), updBinding(), updBinding()
	noRev.Revision = ""
	noRes.ResourceID = ""
	badRes.ResourceID = "ocid1.vcn.oc1..a/../../subnets/x"
	other := updBinding()
	other.ResourceID = "ocid1.subnet.oc1.eu-frankfurt-1.aaaaaaaaaaaa"
	for name, req := range map[string]any{
		"no observed revision":          deleteReq{Kind: kindVcn, Binding: noRev},
		"no resource":                   deleteReq{Kind: kindVcn, Binding: noRes},
		"a resource id of another kind": deleteReq{Kind: kindVcn, Binding: other},
		"a resource id with a path":     deleteReq{Kind: kindVcn, Binding: badRes},
		"another kind":                  deleteReq{Kind: "cic:network:subnet", Binding: other},
		"not JSON":                      "x",
	} {
		mock := &cicFlowMock{Capture: true}
		env := proposeDeleteOverWasm(t, mock, req)
		if mock.sendCount() != 0 || strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("%s: sends=%d data=%s", name, mock.sendCount(), env.Data)
		}
	}
	for name, mock := range map[string]*cicFlowMock{
		"refused by the send policy":   {Refuse: func(n int, c cicFlowSend) (string, string, string) { return "denied", "POLICY_OPERATION", "" }},
		"answered as a completed send": {Reply: func(n int, c cicFlowCall) cicFlowReply { return cicFlowReply{Status: 200, Body: "{}"} }},
	} {
		env := proposeDeleteOverWasm(t, mock, deleteReq{Kind: kindVcn, Binding: updBinding()})
		if strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("%s: reported a proposal: %s", name, env.Data)
		}
	}
}
