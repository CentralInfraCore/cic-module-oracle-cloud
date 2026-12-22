// SPDX-License-Identifier: AGPL-3.0-or-later
// SPDX-FileCopyrightText: 2025-2026 Sinkó Gábor Zoltán / CentralInfraCore

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type profileRef struct{ ID, Digest string }

type pinnedProfile struct {
	ProfileID  string `json:"profile_id"`
	Operations []struct {
		Name     string     `json:"name"`
		Effect   string     `json:"effect"`
		Request  profileRef `json:"request_schema"`
		Response profileRef `json:"response_schema"`
	} `json:"operations"`
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// The manifest pins the profile bytes, the profile covers every declared operation and pins schema bodies that exist,
// and only describe, observe, plan and the proposals of the VCN and the subnet can accept a payload.
func TestABIProfilePinMatchesTheProfileAndItsSchemas(t *testing.T) {
	manifest, err := os.ReadFile(projectYAMLPath)
	if err != nil {
		t.Fatal(err)
	}
	pin := regexp.MustCompile(`(?m)^  profile:\n    id: "([^"]+)"\n    digest: "([^"]+)"`).FindStringSubmatch(string(manifest))
	if pin == nil {
		t.Fatal("project.yaml has no abi.profile pin")
	}
	path := filepath.Join("abi-profile", "profile.json")
	if got := fileDigest(t, path); got != pin[2] {
		t.Fatalf("profile digest %s, project.yaml pins %s", got, pin[2])
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p pinnedProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.ProfileID != pin[1] {
		t.Fatalf("profile id %s, project.yaml pins %s", p.ProfileID, pin[1])
	}
	var names, admitted []string
	for _, op := range p.Operations {
		names = append(names, op.Name)
		for _, ref := range []profileRef{op.Request, op.Response} {
			file := filepath.Join("abi-profile", "schemas", strings.TrimPrefix(ref.ID, "cic:provider:")+".json")
			if got := fileDigest(t, file); got != ref.Digest {
				t.Fatalf("%s: %s is %s, the profile pins %s", op.Name, file, got, ref.Digest)
			}
		}
		if op.Request.ID != "cic:provider:not-admitted" {
			admitted = append(admitted, op.Name)
		}
	}
	declared := regexp.MustCompile(`(?m)^  operations:\n((?:    - \S+\n)+)`).FindStringSubmatch(string(manifest))
	if declared == nil {
		t.Fatal("project.yaml has no abi.operations")
	}
	for _, line := range strings.Split(strings.TrimSpace(declared[1]), "\n") {
		if name := strings.TrimPrefix(strings.TrimSpace(line), "- "); !slices.Contains(names, name) {
			t.Fatalf("declared operation %q is not in the profile", name)
		}
	}
	// the host's own list reads are declared by both sides as reads that take no payload, so the gate can grant them and nothing else
	for _, name := range []string{"list_vcns", "list_subnets", "list_instances", "list_vnic_attachments", "list_vcn_subnets", "list_subnet_private_ips", "list_instance_volume_attachments", "list_boot_volume_attachments", "get_boot_volume"} {
		if !slices.Contains(names, name) || !strings.Contains(string(manifest), "    - "+name+"\n") {
			t.Fatalf("%s is not declared by both the profile and project.yaml", name)
		}
		for _, op := range p.Operations {
			if op.Name == name && (op.Effect != "external-read" || op.Request.ID != "cic:provider:not-admitted") {
				t.Fatalf("%s is declared as %s with request %s, want an external read that takes no payload", name, op.Effect, op.Request.ID)
			}
		}
	}
	if !slices.Equal(admitted, []string{"describe", "observe", "plan", "create_vcn", "update_vcn", "delete_vcn", "create_subnet", "update_subnet", "delete_subnet", "create_instance", "update_instance", "delete_instance"}) {
		t.Fatalf("admitted operations %v, want describe, observe, plan and the VCN, subnet and instance proposals only", admitted)
	}
}
