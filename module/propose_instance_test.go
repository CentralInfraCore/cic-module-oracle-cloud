//go:build !wasip1

package main

// propose_instance_test.go: the create, the update and the delete of a compute instance are proposed by the same mechanism as those of a VCN, bound to
// the other kind. Over the real guest each makes exactly one proposal under the proposal intent and sends and signs nothing; an operation
// of one kind offered a request of the other is refused, in every pairing.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

const updInstanceID = "ocid1.instance.oc1.eu-frankfurt-1.aaaaaaaaaaaa"

func instanceBinding() execBinding {
	b := updBinding()
	b.ResourceID = updInstanceID
	return b
}

func instanceCreate(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindInstance, providerOperation{Operation: "LaunchInstance", Method: "POST", Path: "/instances"},
		`{"availabilityDomain":"AD-1","compartmentId":"ocid1.compartment.oc1..c","displayName":"prod-instance","shape":"VM.Standard.E4.Flex","createVnicDetails":{"subnetId":"ocid1.subnet.oc1.eu-frankfurt-1.aaaaaaaaaaaa"}}`,
		execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "tenancy/user/fp"})
}

func instanceUpdate(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindInstance, providerOperation{Operation: "UpdateInstance", Method: "PUT", Path: "/instances/{instanceId}"}, `{"displayName":"renamed-instance"}`, instanceBinding())
}

func TestTheModuleProposesTheWritesOfAInstanceOverTheRealGuest(t *testing.T) {
	requireFreshGuest(t)
	type result struct {
		Status string         `json:"status"`
		Result proposalResult `json:"result"`
	}
	run := func(op string, req any) (result, cicFlowSend, *cicFlowMock) {
		mock := &cicFlowMock{Capture: true}
		ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
		raw, _ := json.Marshal(req)
		env := callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, op, "{}", string(raw))
		if string(env.Error) != "null" {
			t.Fatalf("%s: transport error %s", op, env.Error)
		}
		var res result
		if err := json.Unmarshal(env.Data, &res); err != nil || res.Status != "ok" {
			t.Fatalf("%s: not an ok result: %v %s", op, err, env.Data)
		}
		if mock.sendCount() != 1 || mock.signCount() != 0 || mock.actuateCount() != 0 {
			t.Fatalf("%s: sends=%d signs=%d actuates=%d, want 1/0/0", op, mock.sendCount(), mock.signCount(), mock.actuateCount())
		}
		return res, mock.lastSend(t), mock
	}

	res, sent, _ := run(opCreateInstance, instanceCreate(t))
	if sent.Operation != proposalIntent || sent.Method != "POST" || sent.Path != "/20160918/instances" || sent.ResourceID != "" || len(sent.Headers) != 0 {
		t.Errorf("create proposal = %s %s intent %q/%q headers %v", sent.Method, sent.Path, sent.Operation, sent.ResourceID, sent.Headers)
	}
	sum := sha256.Sum256(sent.Body)
	if res.Result.BodySHA256 != "sha256:"+hex.EncodeToString(sum[:]) || res.Result.Operation != "LaunchInstance" {
		t.Errorf("the module's report %+v is not what it handed to the host", res.Result)
	}
	var body map[string]any
	if json.Unmarshal(sent.Body, &body) != nil || body["displayName"] != "prod-instance" || body["shape"] != "VM.Standard.E4.Flex" || body["createVnicDetails"] == nil {
		t.Errorf("the proposed body is %s", sent.Body)
	}

	res, sent, _ = run(opUpdateInstance, instanceUpdate(t))
	if sent.Method != "PUT" || sent.Path != "/20160918/instances/"+updInstanceID || sent.ResourceID != updInstanceID || sent.Headers["if-match"] != updRevision {
		t.Errorf("update proposal = %s %s %q headers %v", sent.Method, sent.Path, sent.ResourceID, sent.Headers)
	}
	body = map[string]any{}
	if json.Unmarshal(sent.Body, &body) != nil || body["displayName"] != "renamed-instance" || len(body) != 1 {
		t.Errorf("an update carries the fields it changes: %s", sent.Body)
	}
	if res.Result.Operation != "UpdateInstance" {
		t.Errorf("report %+v", res.Result)
	}

	res, sent, _ = run(opDeleteInstance, deleteReq{Kind: kindInstance, Binding: instanceBinding()})
	if sent.Method != "DELETE" || sent.Path != "/20160918/instances/"+updInstanceID || sent.Headers["if-match"] != updRevision || len(sent.Body) != 0 {
		t.Errorf("delete proposal = %s %s headers %v body %q", sent.Method, sent.Path, sent.Headers, sent.Body)
	}
	if res.Result.Operation != "TerminateInstance" || res.Result.ExecutionDigest == "" {
		t.Errorf("report %+v", res.Result)
	}
}

// The proposals of the compute instance are refused a request of the VCN or the subnet and the other way round, and a terminate of an
// instance whose resource id is another kind's is refused.
func TestAnInstanceOperationIsRefusedARequestOfAnotherKind(t *testing.T) {
	requireFreshGuest(t)
	writes := map[string]executeRequest{opCreateVcn: vcnCreate(t), opCreateSubnet: subnetCreate(t), opCreateInstance: instanceCreate(t), opUpdateInstance: instanceUpdate(t)}
	for op := range writes {
		for other, req := range writes {
			mock := &cicFlowMock{Capture: true}
			ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
			raw, _ := json.Marshal(req)
			env := callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, op, "{}", string(raw))
			accepted := mock.sendCount() == 1 && strings.Contains(string(env.Data), `"proposed"`)
			// update_instance is the only operation that accepts an update request; the creates accept their own kind's create
			want := other == op
			if accepted != want {
				t.Errorf("%s offered the request of %s: accepted=%v data=%s", op, other, accepted, env.Data)
			}
		}
	}
	for _, c := range []struct {
		op   string
		req  deleteReq
		want bool
	}{
		{opDeleteInstance, deleteReq{Kind: kindInstance, Binding: instanceBinding()}, true},
		{opDeleteInstance, deleteReq{Kind: kindInstance, Binding: updBinding()}, false},
		{opDeleteInstance, deleteReq{Kind: kindInstance, Binding: subnetBinding()}, false},
		{opDeleteVcn, deleteReq{Kind: kindVcn, Binding: instanceBinding()}, false},
		{opDeleteSubnet, deleteReq{Kind: kindSubnet, Binding: instanceBinding()}, false},
		{opDeleteInstance, deleteReq{Kind: kindSubnet, Binding: subnetBinding()}, false},
	} {
		mock := &cicFlowMock{Capture: true}
		ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
		raw, _ := json.Marshal(c.req)
		env := callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, c.op, "{}", string(raw))
		if accepted := mock.sendCount() == 1 && strings.Contains(string(env.Data), `"proposed"`); accepted != c.want {
			t.Errorf("%s offered %+v: accepted=%v data=%s", c.op, c.req, accepted, env.Data)
		}
	}
}
