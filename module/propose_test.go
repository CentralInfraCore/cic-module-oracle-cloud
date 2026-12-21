//go:build !wasip1

package main

// propose_test.go: the module itself builds the request of a create and hands it to the host as a proposal. Over the real Call export
// (a binary built from the current sources, CIC_MODULE_WASM_PATH) the guest makes exactly one cic-flow.send request under the proposal
// intent, signs and sends nothing, and reports the digest of what it proposed.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// vcnCreate is a plan, desired state and target for the create of a VCN.
func vcnCreate(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindVcn, providerOperation{Operation: "CreateVcn", Method: "POST", Path: "/vcns"},
		`{"compartmentId":"ocid1.compartment.oc1..c","displayName":"prod-vcn","cidrBlocks":["10.0.0.0/16"]}`,
		execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "tenancy/user/fp"})
}

// proposeOverWasm runs the proposal over the real guest and returns the envelope data.
func proposeOverWasm(t *testing.T, mock *cicFlowMock, req executeRequest) (envelope, string) {
	t.Helper()
	ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
	raw, _ := json.Marshal(req)
	return callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, opCreateVcn, "{}", string(raw)), string(raw)
}

func TestTheModuleProposesTheCreateOverTheRealGuest(t *testing.T) {
	requireFreshGuest(t)
	mock := &cicFlowMock{Capture: true}
	env, _ := proposeOverWasm(t, mock, vcnCreate(t))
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
	if sent.Operation != proposalIntent || sent.Method != "POST" || sent.Path != "/20160918/vcns" || sent.ResourceID != "" {
		t.Errorf("proposal = %s %s intent %q/%q", sent.Method, sent.Path, sent.Operation, sent.ResourceID)
	}
	if len(sent.Headers) != 0 {
		t.Errorf("a create is conditional on nothing, the proposal carries headers %v", sent.Headers)
	}
	sum := sha256.Sum256(sent.Body)
	if res.Result.BodySHA256 != "sha256:"+hex.EncodeToString(sum[:]) || res.Result.Status != "proposed" || res.Result.Path != sent.Path {
		t.Errorf("the module's report %+v is not what it handed to the host", res.Result)
	}
	var body map[string]any
	if json.Unmarshal(sent.Body, &body) != nil || body["displayName"] != "prod-vcn" || body["compartmentId"] != "ocid1.compartment.oc1..c" {
		t.Errorf("the proposed body is %s", sent.Body)
	}
}

// A host that sends instead of taking the proposal is not a host the module accepts as having taken it; and a plain engine
// that refuses the proposal intent leaves the module reporting an error, never a proposal.
func TestAHostThatDoesNotTakeTheProposalGetsNoProposal(t *testing.T) {
	requireFreshGuest(t)
	for name, mock := range map[string]*cicFlowMock{
		"refused by the send policy":   {Refuse: func(n int, c cicFlowSend) (string, string, string) { return "denied", "POLICY_OPERATION", "" }},
		"answered as a completed send": {Reply: func(n int, c cicFlowCall) cicFlowReply { return cicFlowReply{Status: 200, Body: "{}"} }},
	} {
		env, _ := proposeOverWasm(t, mock, vcnCreate(t))
		if strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("%s: reported a proposal: %s", name, env.Data)
		}
	}
}

func TestAProposalIsRefusedWhereExecuteWouldRefuse(t *testing.T) {
	requireFreshGuest(t)
	b := execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "tenancy/user/fp"}
	upd := b
	upd.ResourceID = "ocid1.vcn.oc1.eu-frankfurt-1.aaaaaaaaaaaa"
	for name, build := range map[string]func() executeRequest{
		// each of these is a request the execute checks accept: only the proposal's own rules refuse it
		"a valid create of another kind": func() executeRequest {
			return m4aForOp(t, "cic:network:subnet", providerOperation{Operation: "CreateSubnet", Method: "POST", Path: "/subnets"},
				`{"compartmentId":"ocid1.compartment.oc1..c","vcnId":"ocid1.vcn.oc1..v","cidrBlock":"10.0.1.0/24"}`, b)
		},
		"a valid update of a VCN": func() executeRequest {
			return m4aForOp(t, kindVcn, providerOperation{Operation: "UpdateVcn", Method: "PUT", Path: "/vcns/{vcnId}"}, `{"displayName":"prod-vcn"}`, upd)
		},
		"no binding host": func() executeRequest { r := vcnCreate(t); r.Binding.Host = ""; return r },
		"tampered plan":   func() executeRequest { r := vcnCreate(t); r.Plan.ProviderOperations[0].Path = "/subnets"; return r },
	} {
		mock := &cicFlowMock{Capture: true}
		env, _ := proposeOverWasm(t, mock, build())
		if mock.sendCount() != 0 || strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("%s: sends=%d data=%s", name, mock.sendCount(), env.Data)
		}
	}
	// the one-operation rule: a plan of two operations is no proposal, whatever the checks before it say
	two := vcnCreate(t)
	two.Plan.ProviderOperations = append(two.Plan.ProviderOperations, two.Plan.ProviderOperations[0])
	if _, _, _, pe := checkExecuteRequest(two); pe == nil {
		mock := &cicFlowMock{Capture: true}
		if env, _ := proposeOverWasm(t, mock, two); mock.sendCount() != 0 || strings.Contains(string(env.Data), `"proposed"`) {
			t.Errorf("two operations: sends=%d data=%s", mock.sendCount(), env.Data)
		}
	}
}
