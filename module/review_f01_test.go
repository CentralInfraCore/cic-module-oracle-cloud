package main

import (
	"encoding/json"
	"testing"
)

// F-01 (independent review): a raw subnetId in the provider's instance state is not the proven relation. The module's contract names subnetId
// as an effective-config member, so the structural projection copies it; the effective configuration may carry the proven value or nothing.
func TestARawSubnetIdInTheInstanceStateIsNotTheRelation(t *testing.T) {
	const rawA = "ocid1.subnet.oc1..rawA"
	withRaw := func() string {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(instanceState(tComp)), &m); err != nil {
			t.Fatal(err)
		}
		m["subnetId"] = json.RawMessage(`"` + rawA + `"`)
		b, _ := json.Marshal(m)
		return string(b)
	}
	subnet := func(t *testing.T, o observation) string {
		t.Helper()
		raw, has := o.EffectiveConfig["subnetId"]
		if !has {
			return ""
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	const provenB = "ocid1.subnet.oc1..provenB"
	cases := map[string]struct {
		status int
		body   []byte
		next   string
		err    bool
		want   string
	}{
		"raw A, verified attachment B -> B":       {status: 200, body: list(t, att(tInstance, provenB, "ATTACHED", 0)), want: provenB},
		"raw A, no attachment -> nothing":         {status: 200, body: list(t, att("ocid1.instance.oc1..zz", provenB, "ATTACHED", 0)), want: ""},
		"raw A, ambiguous attachments -> nothing": {status: 200, body: list(t, att(tInstance, provenB, "ATTACHED", 0), att(tInstance, provenB, "ATTACHED", 1)), want: ""},
		"raw A, paged evidence -> nothing":        {status: 200, body: list(t, att(tInstance, provenB, "ATTACHED", 0)), next: "p2", want: ""},
		"raw A, evidence missing -> nothing":      {err: true, want: ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			o, _ := observeInstance(t, withRaw(), c.status, c.body, c.next, c.err)
			if got := subnet(t, o); got != c.want {
				t.Fatalf("effective subnetId = %q, want %q", got, c.want)
			}
		})
	}
}
