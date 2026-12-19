//go:build !wasip1

package main

// propose_subnet_test.go: the create, the update and the delete of a subnet are proposed by the same mechanism as those of a VCN, bound to
// the other kind. Over the real guest each makes exactly one proposal under the proposal intent and sends and signs nothing; an operation
// of one kind offered a request of the other is refused, in every pairing.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

const updSubnetID = "ocid1.subnet.oc1.eu-frankfurt-1.aaaaaaaaaaaa"

func subnetBinding() execBinding {
	b := updBinding()
	b.ResourceID = updSubnetID
	return b
}

func subnetCreate(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindSubnet, providerOperation{Operation: "CreateSubnet", Method: "POST", Path: "/subnets"},
		`{"compartmentId":"ocid1.compartment.oc1..c","vcnId":"ocid1.vcn.oc1.eu-frankfurt-1.aaaaaaaaaaaa","displayName":"prod-subnet","cidrBlock":"10.0.1.0/24"}`,
		execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "tenancy/user/fp"})
}

func subnetUpdate(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindSubnet, providerOperation{Operation: "UpdateSubnet", Method: "PUT", Path: "/subnets/{subnetId}"}, `{"displayName":"renamed-subnet"}`, subnetBinding())
}

func TestTheModuleProposesTheWritesOfASubnetOverTheRealGuest(t *testing.T) {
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

	res, sent, _ := run(opCreateSubnet, subnetCreate(t))
	if sent.Operation != proposalIntent || sent.Method != "POST" || sent.Path != "/20160918/subnets" || sent.ResourceID != "" || len(sent.Headers) != 0 {
		t.Errorf("create proposal = %s %s intent %q/%q headers %v", sent.Method, sent.Path, sent.Operation, sent.ResourceID, sent.Headers)
	}
	sum := sha256.Sum256(sent.Body)
	if res.Result.BodySHA256 != "sha256:"+hex.EncodeToString(sum[:]) || res.Result.Operation != "CreateSubnet" {
		t.Errorf("the module's report %+v is not what it handed to the host", res.Result)
	}
	var body map[string]any
	if json.Unmarshal(sent.Body, &body) != nil || body["displayName"] != "prod-subnet" || body["cidrBlock"] != "10.0.1.0/24" {
		t.Errorf("the proposed body is %s", sent.Body)
	}

	res, sent, _ = run(opUpdateSubnet, subnetUpdate(t))
	if sent.Method != "PUT" || sent.Path != "/20160918/subnets/"+updSubnetID || sent.ResourceID != updSubnetID || sent.Headers["if-match"] != updRevision {
		t.Errorf("update proposal = %s %s %q headers %v", sent.Method, sent.Path, sent.ResourceID, sent.Headers)
	}
	body = map[string]any{}
	if json.Unmarshal(sent.Body, &body) != nil || body["displayName"] != "renamed-subnet" || len(body) != 1 {
		t.Errorf("an update carries the fields it changes: %s", sent.Body)
	}
	if res.Result.Operation != "UpdateSubnet" {
		t.Errorf("report %+v", res.Result)
	}

	res, sent, _ = run(opDeleteSubnet, deleteReq{Kind: kindSubnet, Binding: subnetBinding()})
	if sent.Method != "DELETE" || sent.Path != "/20160918/subnets/"+updSubnetID || sent.Headers["if-match"] != updRevision || len(sent.Body) != 0 {
		t.Errorf("delete proposal = %s %s headers %v body %q", sent.Method, sent.Path, sent.Headers, sent.Body)
	}
	if res.Result.Operation != "DeleteSubnet" || res.Result.ExecutionDigest == "" {
		t.Errorf("report %+v", res.Result)
	}
}

// Each operation proposes for its own kind only: a request of the other kind is refused by every operation, and a delete of a subnet whose
// resource id is a VCN's is refused too.
func TestAnOperationOfOneKindIsRefusedARequestOfTheOther(t *testing.T) {
	requireFreshGuest(t)
	writes := map[string]executeRequest{opCreateVcn: vcnCreate(t), opUpdateVcn: vcnUpdate(t), opCreateSubnet: subnetCreate(t), opUpdateSubnet: subnetUpdate(t)}
	vcnDel, subDel := deleteReq{Kind: kindVcn, Binding: updBinding()}, deleteReq{Kind: kindSubnet, Binding: subnetBinding()}
	for op := range writes {
		for other, req := range writes {
			mock := &cicFlowMock{Capture: true}
			ctx, instance, callFn, allocateFn, deallocateFn := loadGuestWithCicFlow(t, mock)
			raw, _ := json.Marshal(req)
			env := callOp(t, ctx, instance, callFn, allocateFn, deallocateFn, op, "{}", string(raw))
			accepted := mock.sendCount() == 1 && strings.Contains(string(env.Data), `"proposed"`)
			if (other == op) != accepted {
				t.Errorf("%s offered the request of %s: accepted=%v data=%s", op, other, accepted, env.Data)
			}
		}
	}
	// a delete: the right kind with the resource id of the other kind, and the other kind with its own id, are refused; the matching pair is taken
	for _, c := range []struct {
		op   string
		req  deleteReq
		want bool
	}{
		{opDeleteVcn, vcnDel, true}, {opDeleteSubnet, subDel, true},
		{opDeleteVcn, subDel, false}, {opDeleteSubnet, vcnDel, false},
		{opDeleteVcn, deleteReq{Kind: kindVcn, Binding: subnetBinding()}, false}, {opDeleteSubnet, deleteReq{Kind: kindSubnet, Binding: updBinding()}, false},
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
