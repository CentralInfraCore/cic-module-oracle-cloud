//go:build !wasip1

package main

// instance_boot_volume_test.go covers the observation of the boot volume of a compute instance. Everything here is SYNTHETIC: the
// attachment lists and the volume are written by the test and answered by the mock host. No result below was measured against OCI.

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

const (
	tBoot  = "ocid1.bootvolume.oc1.eu-frankfurt-1.aaaaboot"
	tBoot2 = "ocid1.bootvolume.oc1.eu-frankfurt-1.bbbbboot"
	tAD    = "AD-1"
)

func bootAtt(instance, volume, state string) map[string]any {
	return map[string]any{"instanceId": instance, "bootVolumeId": volume, "lifecycleState": state, "availabilityDomain": tAD}
}

func volumeBody(id string, size any) []byte {
	m := map[string]any{"id": id, "lifecycleState": "AVAILABLE"}
	if size != nil {
		m["sizeInGBs"] = size
	}
	b, _ := json.Marshal(m)
	return b
}

func bootDerivation(t *testing.T) derivation {
	t.Helper()
	d, ok := bootVolumeDerivation()
	if !ok {
		t.Fatal("the instance profile has no boot volume rule")
	}
	return d
}

// TestDeriveBootVolume is the pure verdict table: the volume is reported only when the list proves the one attached volume and the volume's own
// answer names it and holds a size.
func TestDeriveBootVolume(t *testing.T) {
	d := bootDerivation(t)
	ok200 := func(b []byte) getOutcome { return getOutcome{Status: 200, Body: b} }
	good := ok200(list(t, bootAtt(tInstance, tBoot, "ATTACHED"), bootAtt(tInstance, tBoot2, "DETACHED"), bootAtt("ocid1.instance.oc1..other", tBoot2, "ATTACHED")))
	cases := []struct {
		name   string
		attach getOutcome
		next   string
		vol    getOutcome
		want   string
		asked  string
	}{
		{"the attached volume and its size", good, "", ok200(volumeBody(tBoot, 50)), `{"id":"` + tBoot + `","sizeInGBs":50}`, tBoot},
		{"a size of a fraction is kept as written", good, "", ok200(volumeBody(tBoot, 50.5)), `{"id":"` + tBoot + `","sizeInGBs":50.5}`, tBoot},
		{"no answer to the list", getOutcome{Transport: "timeout"}, "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"a redirected list", getOutcome{Status: 302, Body: list(t, bootAtt(tInstance, tBoot, "ATTACHED"))}, "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"a redirected volume read", good, "", getOutcome{Status: 302, Body: volumeBody(tBoot, 50)}, "", tBoot},
		{"a refused list", getOutcome{Status: 404, Body: []byte(`{}`)}, "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"a paged list", good, "p2", ok200(volumeBody(tBoot, 50)), "", ""},
		{"a list that is no list", ok200([]byte(`{"a":1}`)), "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"no attached attachment", ok200(list(t, bootAtt(tInstance, tBoot, "DETACHED"))), "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"two attached attachments", ok200(list(t, bootAtt(tInstance, tBoot, "ATTACHED"), bootAtt(tInstance, tBoot2, "ATTACHED"))), "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"only another instance's attachment", ok200(list(t, bootAtt("ocid1.instance.oc1..other", tBoot, "ATTACHED"))), "", ok200(volumeBody(tBoot, 50)), "", ""},
		{"an identifier that is no boot volume's", ok200(list(t, bootAtt(tInstance, "ocid1.volume.oc1..x", "ATTACHED"))), "", ok200(volumeBody("ocid1.volume.oc1..x", 50)), "", ""},
		{"a refused volume read", good, "", getOutcome{Status: 404, Body: []byte(`{}`)}, "", tBoot},
		{"no answer to the volume read", good, "", getOutcome{Transport: "timeout"}, "", tBoot},
		{"a volume that names another identifier", good, "", ok200(volumeBody(tBoot2, 50)), "", tBoot},
		{"a volume with no size", good, "", ok200(volumeBody(tBoot, nil)), "", tBoot},
		{"a size that is a string", good, "", ok200(volumeBody(tBoot, "50")), "", tBoot},
		{"a size that is negative", good, "", ok200(volumeBody(tBoot, -50)), "", tBoot},
		{"a size that is null", good, "", ok200([]byte(`{"id":"` + tBoot + `","sizeInGBs":null}`)), "", tBoot},
		{"a volume answer that is no object", good, "", ok200([]byte(`[1]`)), "", tBoot},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var asked string
			got, found := deriveBootVolume(d, tInstance, c.attach, c.next, func(id string) getOutcome { asked = id; return c.vol })
			if asked != c.asked {
				t.Fatalf("the volume asked for is %q, want %q", asked, c.asked)
			}
			if (c.want != "") != found {
				t.Fatalf("found = %v, want %v", found, c.want != "")
			}
			if found {
				var a, b any
				_ = json.Unmarshal(got, &a)
				_ = json.Unmarshal([]byte(c.want), &b)
				ga, _ := json.Marshal(a)
				gb, _ := json.Marshal(b)
				if string(ga) != string(gb) {
					t.Fatalf("value %s, want %s", got, c.want)
				}
			}
		})
	}
}

func bootState() string {
	var m map[string]any
	_ = json.Unmarshal([]byte(instanceState(tComp)), &m)
	m["availabilityDomain"] = tAD
	b, _ := json.Marshal(m)
	return string(b)
}

// observeBoot runs Observe of an instance against a mock host that answers the instance, the boot volume attachments and the volume.
func observeBoot(t *testing.T, state string, attBody []byte, vol []byte, volStatus int) (observation, []map[string]any) {
	t.Helper()
	var seen []map[string]any
	testCallHostActuate = func(req []byte) ([]byte, error) {
		var r map[string]any
		_ = json.Unmarshal(req, &r)
		seen = append(seen, r)
		u, _ := r["url"].(string)
		body, status := []byte(state), 200
		switch {
		case strings.Contains(u, "/vnicAttachments"):
			body = []byte(`[]`)
		case strings.Contains(u, "/bootVolumeAttachments"):
			body = attBody
		case strings.Contains(u, "/bootVolumes/"):
			body, status = vol, volStatus
		}
		out, _ := json.Marshal(map[string]any{"status": status, "headers": map[string]string{}, "body_base64": base64.StdEncoding.EncodeToString(body)})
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

func TestObserveInstanceReportsTheBootVolumeOnlyWhenProven(t *testing.T) {
	o, seen := observeBoot(t, bootState(), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), volumeBody(tBoot, 50), 200)
	if got := string(o.EffectiveConfig["bootVolume"]); !strings.Contains(got, tBoot) || !strings.Contains(got, `"sizeInGBs":50`) {
		t.Fatalf("bootVolume = %s", got)
	}
	var paths []string
	for _, r := range seen {
		if r["method"] != "GET" {
			t.Fatalf("a non-read request was made: %v", r["method"])
		}
		u, _ := url.Parse(r["url"].(string))
		paths = append(paths, u.Path)
		if u.Path == "/20160918/bootVolumeAttachments" && (u.Query().Get("instanceId") != tInstance || u.Query().Get("compartmentId") != tComp || u.Query().Get("availabilityDomain") != tAD) {
			t.Fatalf("the attachment list query is %v", u.RawQuery)
		}
	}
	if strings.Join(paths, " ") != "/20160918/instances/"+tInstance+" /20160918/vnicAttachments /20160918/bootVolumeAttachments /20160918/bootVolumes/"+tBoot {
		t.Fatalf("the reads are %v", paths)
	}
	if _, in := o.State["bootVolume"]; in {
		t.Fatal("the derived volume must not appear in the raw provider state")
	}
	for name, c := range map[string]struct {
		state  string
		att    []byte
		vol    []byte
		status int
	}{
		"two attached":                 {bootState(), list(t, bootAtt(tInstance, tBoot, "ATTACHED"), bootAtt(tInstance, tBoot2, "ATTACHED")), volumeBody(tBoot, 50), 200},
		"a refused volume":             {bootState(), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), []byte(`{}`), 404},
		"another volume":               {bootState(), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), volumeBody(tBoot2, 50), 200},
		"no size":                      {bootState(), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), volumeBody(tBoot, nil), 200},
		"an empty availability domain": {strings.Replace(bootState(), `"availabilityDomain":"AD-1"`, `"availabilityDomain":""`, 1), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), volumeBody(tBoot, 50), 200},
		"no availability domain":       {instanceState(tComp), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), volumeBody(tBoot, 50), 200},
	} {
		t.Run(name, func(t *testing.T) {
			o, _ := observeBoot(t, c.state, c.att, c.vol, c.status)
			if _, has := o.EffectiveConfig["bootVolume"]; has {
				t.Fatalf("bootVolume was fabricated: %s", o.EffectiveConfig["bootVolume"])
			}
			if o.ProviderMetadata.ResourceID != tInstance || o.State["id"] == nil {
				t.Fatal("the instance observation itself must survive a failed volume read")
			}
		})
	}
	t.Run("no availability domain: no list read", func(t *testing.T) {
		_, seen := observeBoot(t, instanceState(tComp), list(t, bootAtt(tInstance, tBoot, "ATTACHED")), volumeBody(tBoot, 50), 200)
		for _, r := range seen {
			if strings.Contains(r["url"].(string), "bootVolume") {
				t.Fatalf("a boot volume read without an availability domain: %v", r["url"])
			}
		}
	})
}

// TestOtherKindsMakeNoBootVolumeRead: the extra reads are for an instance and nothing else.
func TestOtherKindsMakeNoBootVolumeRead(t *testing.T) {
	testCallHostActuate = func(req []byte) ([]byte, error) {
		if strings.Contains(string(req), "bootVolume") {
			t.Fatal("a VCN observe read a boot volume")
		}
		out, _ := json.Marshal(map[string]any{"status": 200, "headers": map[string]string{}, "body_base64": base64.StdEncoding.EncodeToString([]byte(`{"id":"x","availabilityDomain":"AD-1"}`))})
		return out, nil
	}
	testCallHostSign = func([]byte) ([]byte, error) { return []byte(`{"signature":"S"}`), nil }
	defer func() { testCallHostSign = nil; testCallHostActuate = nil }()
	req, _ := json.Marshal(observeRequest{Kind: "cic:network:vcn", Binding: execBinding{Host: "iaas.eu-frankfurt-1.oraclecloud.com", BasePath: "/20160918", KeyID: "t/u/f", ResourceID: "ocid1.vcn.oc1.eu-frankfurt-1.aaaa"}})
	if _, err := Observe(nil, req); err != nil {
		t.Fatal(err)
	}
}

func TestANonNegativeNumberIsAJSONNumberWithoutASign(t *testing.T) {
	for _, in := range []string{"0", "50", "50.5", "0.5", "1e3", "1E+3", "2.5e-2", "100"} {
		if !isNonNegativeNumber(in) {
			t.Errorf("%q is a non-negative JSON number", in)
		}
	}
	for _, in := range []string{"", "-1", "+1", "01", ".5", "5.", "1e", "1e+", "0x10", "1/2", `"5"`, "null", "true", "5 ", " 5", "1.2.3", "e5", "NaN", "Infinity", "--1"} {
		if isNonNegativeNumber(in) {
			t.Errorf("%q is not a non-negative JSON number", in)
		}
	}
}
