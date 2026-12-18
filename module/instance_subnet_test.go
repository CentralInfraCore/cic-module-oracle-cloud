//go:build !wasip1

package main

// instance_subnet_test.go covers the observation of the instance-subnet relation. Everything here is SYNTHETIC: the
// attachment lists are written by the test and answered by the mock host. No result below was measured against OCI.

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

const (
	tInstance = "ocid1.instance.oc1.eu-frankfurt-1.aaaainstance"
	tSubnet   = "ocid1.subnet.oc1.eu-frankfurt-1.aaaasubnet"
	tComp     = "ocid1.compartment.oc1..aaaacomp"
)

func att(instance, subnet, state string, nic int) map[string]any {
	return map[string]any{"instanceId": instance, "subnetId": subnet, "lifecycleState": state, "nicIndex": nic, "vnicId": "ocid1.vnic.oc1.eu-frankfurt-1.aaaavnic"}
}

func list(t *testing.T, v ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestDeriveInstanceSubnet is the pure verdict table: the relation is reported only when the list proves it.
func TestDeriveInstanceSubnet(t *testing.T) {
	ok200 := func(b []byte) getOutcome { return getOutcome{Status: 200, Body: b} }
	cases := []struct {
		name     string
		o        getOutcome
		next     string
		want     coverageState
		wantSnet string
	}{
		{"one attached primary vnic", ok200(list(t, att(tInstance, tSubnet, "ATTACHED", 0))), "", covObserved, tSubnet},
		{"a detached leftover beside the live one", ok200(list(t, att(tInstance, "ocid1.subnet.oc1..old", "DETACHED", 0), att(tInstance, tSubnet, "ATTACHED", 0))), "", covObserved, tSubnet},
		{"no answer", getOutcome{Transport: "timeout"}, "", covUnobserved, ""},
		{"http 404", getOutcome{Status: 404, Body: []byte(`{}`)}, "", covUnknown, ""},
		{"http 500", getOutcome{Status: 500}, "", covUnknown, ""},
		{"paged answer", ok200(list(t, att(tInstance, tSubnet, "ATTACHED", 0))), "page2", covUnknown, ""},
		{"not a list", ok200([]byte(`{"a":1}`)), "", covUnknown, ""},
		{"null body", ok200([]byte(`null`)), "", covUnknown, ""},
		{"empty list", ok200([]byte(`[]`)), "", covUnknown, ""},
		{"only detached", ok200(list(t, att(tInstance, tSubnet, "DETACHED", 0))), "", covUnknown, ""},
		{"attaching", ok200(list(t, att(tInstance, tSubnet, "ATTACHING", 0))), "", covUnknown, ""},
		// a changing attachment is not live: it no longer blocks the live primary one (the rule is the profile's: the unique ATTACHED one)
		{"detaching beside an attached one", ok200(list(t, att(tInstance, tSubnet, "ATTACHED", 0), att(tInstance, "ocid1.subnet.oc1..gone", "DETACHING", 1))), "", covObserved, tSubnet},
		{"attaching beside an attached one", ok200(list(t, att(tInstance, tSubnet, "ATTACHED", 0), att(tInstance, "ocid1.subnet.oc1..new", "ATTACHING", 1))), "", covObserved, tSubnet},
		{"only a detaching one", ok200(list(t, att(tInstance, tSubnet, "DETACHING", 0))), "", covUnknown, ""},
		{"another instance's live attachment alone", ok200(list(t, att("ocid1.instance.oc1..other", tSubnet, "ATTACHED", 0))), "", covUnknown, ""},
		{"another instance's attachment beside this one's", ok200(list(t, att("ocid1.instance.oc1..other", "ocid1.subnet.oc1..o", "ATTACHED", 0), att(tInstance, tSubnet, "ATTACHED", 0))), "", covObserved, tSubnet},
		{"unknown state", ok200(list(t, att(tInstance, tSubnet, "WEIRD", 0))), "", covUnknown, ""},
		{"two live primary-looking vnics", ok200(list(t, att(tInstance, "ocid1.subnet.oc1..a", "ATTACHED", 0), att(tInstance, tSubnet, "ATTACHED", 0))), "", covUnknown, ""},
		{"the form the profile asks of a subnet id", ok200(list(t, att(tInstance, "subnet-1", "ATTACHED", 0))), "", covUnknown, ""},
		{"two live vnics", ok200(list(t, att(tInstance, tSubnet, "ATTACHED", 0), att(tInstance, "ocid1.subnet.oc1..b", "ATTACHED", 1))), "", covUnknown, ""},
		{"the live one is not primary", ok200(list(t, att(tInstance, tSubnet, "ATTACHED", 1))), "", covUnknown, ""},
		{"no nicIndex", ok200([]byte(`[{"instanceId":"` + tInstance + `","subnetId":"` + tSubnet + `","lifecycleState":"ATTACHED"}]`)), "", covUnknown, ""},
		{"another instance", ok200(list(t, att("ocid1.instance.oc1..other", tSubnet, "ATTACHED", 0))), "", covUnknown, ""},
		{"subnetId is not a subnet ocid", ok200(list(t, att(tInstance, "ocid1.vcn.oc1..x", "ATTACHED", 0))), "", covUnknown, ""},
		{"subnetId empty", ok200(list(t, att(tInstance, "", "ATTACHED", 0))), "", covUnknown, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := deriveInstanceSubnet(tInstance, c.o, c.next)
			if got.State != c.want || got.SubnetID != c.wantSnet {
				t.Fatalf("got %+v, want state %s subnet %q", got, c.want, c.wantSnet)
			}
			if got.State != covObserved && got.Why == "" {
				t.Fatal("a relation that is not observed must say why")
			}
		})
	}
}

// observeInstance drives the production Observe for an instance against the mock host. get is the instance answer; the
// attachment answer is attStatus/attBody/attNext, or attErr for a transport failure. It returns the observation and the
// requests the host saw, in order.
func observeInstance(t *testing.T, state string, attStatus int, attBody []byte, attNext string, attErr bool) (observation, []map[string]any) {
	t.Helper()
	var seen []map[string]any
	testCallHostActuate = func(req []byte) ([]byte, error) {
		var r map[string]any
		_ = json.Unmarshal(req, &r)
		seen = append(seen, r)
		u := r["url"].(string)
		if strings.Contains(u, "/vnicAttachments") {
			if attErr {
				return nil, errTransport
			}
			h := map[string]string{"opc-request-id": "req-att"}
			if attNext != "" {
				h["opc-next-page"] = attNext
			}
			out, _ := json.Marshal(map[string]any{"status": attStatus, "headers": h, "body_base64": base64.StdEncoding.EncodeToString(attBody)})
			return out, nil
		}
		out, _ := json.Marshal(map[string]any{"status": 200, "headers": map[string]string{"etag": "etag-i", "opc-request-id": "req-i"},
			"body_base64": base64.StdEncoding.EncodeToString([]byte(state))})
		return out, nil
	}
	testCallHostSign = func([]byte) ([]byte, error) { return []byte(`{"signature":"S"}`), nil }
	defer func() { testCallHostSign = nil; testCallHostActuate = nil }()
	req, _ := json.Marshal(observeRequest{Kind: computeInstanceKind,
		Binding: execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "t/u/f", ResourceID: tInstance}})
	out, err := Observe(nil, req)
	if err != nil {
		t.Fatal(err)
	}
	res := decodeResult(t, out)
	if res.Status != "ok" {
		t.Fatalf("observe status %q (%s)", res.Status, out)
	}
	var o observation
	if err := json.Unmarshal(res.Result, &o); err != nil {
		t.Fatal(err)
	}
	return o, seen
}

var errTransport = &transportErr{}

type transportErr struct{}

func (*transportErr) Error() string { return "connection reset" }

func instanceState(comp string) string {
	m := map[string]any{"id": tInstance, "lifecycleState": "RUNNING", "shape": "VM.Standard.E4.Flex", "displayName": "i1"}
	if comp != "" {
		m["compartmentId"] = comp
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestObserveInstanceReportsTheSubnetOnlyWhenProven(t *testing.T) {
	o, seen := observeInstance(t, instanceState(tComp), 200, list(t, att(tInstance, tSubnet, "ATTACHED", 0)), "", false)
	var got string
	if err := json.Unmarshal(o.EffectiveConfig["subnetId"], &got); err != nil || got != tSubnet {
		t.Fatalf("subnetId = %s (%v), want %s", o.EffectiveConfig["subnetId"], err, tSubnet)
	}
	if len(seen) != 2 {
		t.Fatalf("want the instance read and one attachment read, saw %d requests", len(seen))
	}
	for _, r := range seen {
		if r["method"] != "GET" {
			t.Fatalf("a non-read request was made: %v", r["method"])
		}
	}
	u, err := url.Parse(seen[1]["url"].(string))
	if err != nil || u.Path != "/20160918/vnicAttachments" || u.Query().Get("instanceId") != tInstance || u.Query().Get("compartmentId") != tComp {
		t.Fatalf("the attachment read is %v", seen[1]["url"])
	}
	if _, in := o.State["subnetId"]; in {
		t.Fatal("the derived relation must not appear in the raw provider state")
	}

	// the same instance, but the attachment read is not proof: subnetId is absent, Observe stays ok
	for name, c := range map[string]struct {
		status int
		body   []byte
		next   string
		err    bool
	}{
		"transport failure": {err: true},
		"http 500":          {status: 500, body: []byte(`{}`)},
		"paged":             {status: 200, body: list(t, att(tInstance, tSubnet, "ATTACHED", 0)), next: "p2"},
		"two vnics":         {status: 200, body: list(t, att(tInstance, tSubnet, "ATTACHED", 0), att(tInstance, tSubnet, "ATTACHED", 1))},
		"other instance":    {status: 200, body: list(t, att("ocid1.instance.oc1..zz", tSubnet, "ATTACHED", 0))},
	} {
		t.Run(name, func(t *testing.T) {
			o, _ := observeInstance(t, instanceState(tComp), c.status, c.body, c.next, c.err)
			if _, has := o.EffectiveConfig["subnetId"]; has {
				t.Fatalf("subnetId was fabricated: %s", o.EffectiveConfig["subnetId"])
			}
			if o.ProviderMetadata.ResourceID != tInstance || o.State["id"] == nil {
				t.Fatal("the instance observation itself must survive a failed relation read")
			}
		})
	}
	t.Run("no compartmentId in the state: no second read, no relation", func(t *testing.T) {
		o, seen := observeInstance(t, instanceState(""), 200, list(t, att(tInstance, tSubnet, "ATTACHED", 0)), "", false)
		if len(seen) != 1 {
			t.Fatalf("want only the instance read, saw %d", len(seen))
		}
		if _, has := o.EffectiveConfig["subnetId"]; has {
			t.Fatal("subnetId without a compartment")
		}
	})
}

// TestOtherKindsMakeNoAttachmentRead: the extra read is for an instance and nothing else.
func TestOtherKindsMakeNoAttachmentRead(t *testing.T) {
	var seen int
	testCallHostActuate = func(req []byte) ([]byte, error) {
		seen++
		if strings.Contains(string(req), "vnicAttachments") {
			t.Fatal("a VCN observe read the attachments")
		}
		out, _ := json.Marshal(map[string]any{"status": 200, "headers": map[string]string{}, "body_base64": base64.StdEncoding.EncodeToString([]byte(`{"id":"x"}`))})
		return out, nil
	}
	testCallHostSign = func([]byte) ([]byte, error) { return []byte(`{"signature":"S"}`), nil }
	defer func() { testCallHostSign = nil; testCallHostActuate = nil }()
	req, _ := json.Marshal(observeRequest{Kind: "cic:network:vcn", Binding: execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "t/u/f", ResourceID: "ocid1.vcn.oc1..x"}})
	if _, err := Observe(nil, req); err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("a VCN observe made %d reads", seen)
	}
}
