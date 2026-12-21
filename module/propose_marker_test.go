//go:build !wasip1

package main

// propose_marker_test.go: a create proposed with a correlation marker. The marker is an ordinary member of the desired state (a free-form
// tag): the module renders it into the body like any other field and has no special handling of it. Whether it is the RIGHT value, the
// digest of the Approval, is for the host to decide when it compares the body with its own derivation.

import (
	"encoding/json"
	"os"
	"testing"
)

const markerDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func vcnCreateMarked(t *testing.T) executeRequest {
	t.Helper()
	return m4aForOp(t, kindVcn, providerOperation{Operation: "CreateVcn", Method: "POST", Path: "/vcns"},
		`{"compartmentId":"ocid1.compartment.oc1..c","displayName":"prod-vcn","cidrBlocks":["10.0.0.0/16"],"freeformTags":{"cic_approval":"`+markerDigest+`"}}`,
		execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "tenancy/user/fp"})
}

func TestTheProposalCarriesTheMarkerTheDesiredStateNames(t *testing.T) {
	requireFreshGuest(t)
	mock := &cicFlowMock{Capture: true}
	req := vcnCreateMarked(t)
	env, raw := proposeOverWasm(t, mock, req)
	if string(env.Error) != "null" {
		t.Fatalf("transport error %s", env.Error)
	}
	var body struct {
		Tags map[string]string `json:"freeformTags"`
		Name string            `json:"displayName"`
	}
	if err := json.Unmarshal(mock.lastSend(t).Body, &body); err != nil || body.Tags["cic_approval"] != markerDigest || body.Name != "prod-vcn" {
		t.Fatalf("the proposed body is %s", mock.lastSend(t).Body)
	}
	if p := os.Getenv("CIC_WRITE_MARKED_FIXTURE"); p != "" {
		if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
