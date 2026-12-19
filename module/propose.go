package main

// propose.go is the write proposal: the one place where the module itself builds the request of a create. The host owns the
// decision to send it. A proposal is handed to the host's cic-flow.send like any request, but under the intent operation
// proposalIntent, which no operator send policy names: the host's send engine refuses it, and only a host that is collecting
// proposals (the controlled write) answers "captured" instead. The guest cannot tell the two apart and cannot make a request
// leave: it learns only that the request was taken. What is then sent, if anything, is what the host derives itself from the
// approved desired state; the module's proposal is compared with that and is never the thing sent.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// proposalIntent is the intent operation of a proposal. It is a constant of the module, not an input.
const proposalIntent = "cic.propose"

// proposalOutcome is the answer of a host that took the proposal.
const proposalOutcome = "captured"

// opCreateVcn is the ABI operation that proposes the create of a VCN; it is also the operation token of the create in the
// operator's send policy and in the Decision.
const opCreateVcn = "create_vcn"

// kindVcn is the resource kind opCreateVcn proposes for.
const kindVcn = "cic:network:vcn"

// proposalResult is what the module reports of its own proposal: the request it handed to the host, by its digests. The request
// itself is held by the host.
type proposalResult struct {
	Status string `json:"status"` // proposed
	// Operation is the provider operation, Method and Path the request line, BodySHA256 the digest of the body proposed.
	Operation  string `json:"operation"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	BodySHA256 string `json:"body_sha256"`
	// ExecutionDigest echoes the digest of the plan and target the proposal follows from.
	ExecutionDigest string `json:"execution_digest"`
}

// ProposeCreateVcn builds the request of the create of a VCN from the approved plan, desired state and target (the checks of
// execute apply unchanged), hands it to the host as a proposal and reports it. It never sends and never acts on the answer other
// than to require that the host took the proposal.
func ProposeCreateVcn(auth, data []byte) ([]byte, error) {
	var req executeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "propose-request is not valid JSON: " + err.Error()})
	}
	if req.Kind != kindVcn {
		return errResult(&providerError{Class: classValidation, FieldPath: "kind", Message: opCreateVcn + " proposes for " + kindVcn + " only"})
	}
	c, derived, config, pe := checkExecuteRequest(req)
	if pe != nil {
		return errResult(pe)
	}
	if len(req.Plan.ProviderOperations) != 1 {
		return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "a proposal is for exactly one create operation"})
	}
	po := req.Plan.ProviderOperations[0]
	if c.operations[po.Operation].role != roleCreate || pathSplicesID(po.Path) {
		return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "the operation of a proposal is a create with no resource id in its path"})
	}
	body := renderBody(c, po, config)
	path := opPath(req.Binding, po.Path)
	raw, err := callHostSend(marshalSend(proposalIntent, req.Binding, buildSendHTTP(req.Binding, po.Method, path, body, "")))
	if err != nil {
		return errResult(&providerError{Class: classTransport, Message: "proposal: " + err.Error()})
	}
	var resp sendResponse
	if json.Unmarshal(raw, &resp) != nil || resp.Outcome != proposalOutcome {
		return errResult(&providerError{Class: classProvider, Message: "the host did not take the proposal"})
	}
	sum := sha256.Sum256(body)
	return okResult(proposalResult{Status: "proposed", Operation: po.Operation, Method: po.Method, Path: path, BodySHA256: "sha256:" + hex.EncodeToString(sum[:]), ExecutionDigest: derived.ExecutionDigest})
}
