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

// kindSubnet is the resource kind opCreateSubnet proposes for.
const kindSubnet = "cic:network:subnet"

// The ABI operations that propose the writes of a subnet; each is also the operation token of the write in the operator's send policy and
// in the Decision. They are the same mechanism as the VCN's, bound to the other kind.
const (
	// opCreateSubnet is the operation token of the proposed create of a subnet.
	opCreateSubnet = "create_subnet"
	// opUpdateSubnet is the operation token of the proposed update of a subnet.
	opUpdateSubnet = "update_subnet"
	// opDeleteSubnet is the operation token of the proposed delete of a subnet.
	opDeleteSubnet = "delete_subnet"
)

// kindInstance is the resource kind the proposals of a compute instance are for.
const kindInstance = "cic:compute:instance"

// The ABI operations that propose the writes of a compute instance (LaunchInstance, UpdateInstance, TerminateInstance); each is also the
// operation token of the write in the operator's send policy and in the Decision. The same mechanism as the VCN's and the subnet's: an
// instance only differs in that the provider answers a launch before the instance exists in its final state.
const (
	// opCreateInstance is the operation token of the proposed launch of an instance.
	opCreateInstance = "create_instance"
	// opUpdateInstance is the operation token of the proposed update of an instance.
	opUpdateInstance = "update_instance"
	// opDeleteInstance is the operation token of the proposed termination of an instance.
	opDeleteInstance = "delete_instance"
)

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

// opUpdateVcn is the ABI operation that proposes the update of a VCN; it is also the operation token of the update in the operator's
// send policy and in the Decision.
const opUpdateVcn = "update_vcn"

// ProposeCreateVcn builds the request of the create of a VCN from the approved plan, desired state and target (the checks of
// execute apply unchanged), hands it to the host as a proposal and reports it. It never sends and never acts on the answer other
// than to require that the host took the proposal.
func ProposeCreateVcn(auth, data []byte) ([]byte, error) {
	return proposeWrite(data, opCreateVcn, kindVcn, roleCreate)
}

// ProposeCreateSubnet is ProposeCreateVcn for a subnet.
func ProposeCreateSubnet(auth, data []byte) ([]byte, error) {
	return proposeWrite(data, opCreateSubnet, kindSubnet, roleCreate)
}

// ProposeUpdateSubnet is ProposeUpdateVcn for a subnet.
func ProposeUpdateSubnet(auth, data []byte) ([]byte, error) {
	return proposeWrite(data, opUpdateSubnet, kindSubnet, roleUpdate)
}

// ProposeUpdateVcn is ProposeCreateVcn for the update of an existing VCN: the plan is exactly one update of the bound resource, the
// request names the resource and carries the observed revision as If-Match, and the body holds only the fields the registry lets an
// update change (a create-only or reserved field is never rendered into it).
func ProposeUpdateVcn(auth, data []byte) ([]byte, error) {
	return proposeWrite(data, opUpdateVcn, kindVcn, roleUpdate)
}

// ProposeCreateInstance is ProposeCreateVcn for a compute instance.
func ProposeCreateInstance(auth, data []byte) ([]byte, error) {
	return proposeWrite(data, opCreateInstance, kindInstance, roleCreate)
}

// ProposeUpdateInstance is ProposeUpdateVcn for a compute instance.
func ProposeUpdateInstance(auth, data []byte) ([]byte, error) {
	return proposeWrite(data, opUpdateInstance, kindInstance, roleUpdate)
}

// ProposeDeleteInstance is ProposeDeleteVcn for a compute instance: the terminate request of the bound instance.
func ProposeDeleteInstance(auth, data []byte) ([]byte, error) {
	return proposeDelete(data, opDeleteInstance, kindInstance)
}

// proposeWrite is the one proposal mechanism of the create and the update of every kind it serves: the checks of execute, exactly one provider operation of the wanted role,
// the body rendered by the same code as execute, and the request handed to the host under the proposal intent.
func proposeWrite(data []byte, abiOp, kind, role string) ([]byte, error) {
	var req executeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: "propose-request is not valid JSON: " + err.Error()})
	}
	if req.Kind != kind {
		return errResult(&providerError{Class: classValidation, FieldPath: "kind", Message: abiOp + " proposes for " + kind + " only"})
	}
	c, derived, config, pe := checkExecuteRequest(req)
	if pe != nil {
		return errResult(pe)
	}
	if len(req.Plan.ProviderOperations) != 1 {
		return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "a proposal is for exactly one " + role + " operation"})
	}
	po := req.Plan.ProviderOperations[0]
	if c.operations[po.Operation].role != role {
		return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "the operation of " + abiOp + " is a " + role})
	}
	ifMatch := ""
	if role == roleCreate {
		if pathSplicesID(po.Path) {
			return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "the operation of a proposal is a create with no resource id in its path"})
		}
	} else {
		if !pathSplicesID(po.Path) {
			return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "the operation of an update proposal names the resource in its path"})
		}
		if req.Binding.Revision == "" {
			return errResult(&providerError{Class: classValidation, FieldPath: "binding.revision", Message: "an update proposal carries the observed revision it is made against"})
		}
		ifMatch = req.Binding.Revision
	}
	body := renderBody(c, po, config)
	path := opPath(req.Binding, po.Path)
	raw, err := callHostSend(marshalSend(proposalIntent, req.Binding, buildSendHTTP(req.Binding, po.Method, path, body, ifMatch)))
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

// opDeleteVcn is the ABI operation that proposes the delete of a VCN; it is also the operation token of the delete in the operator's
// send policy and in the Decision.
const opDeleteVcn = "delete_vcn"

// ProposeDeleteVcn builds the request of the delete of an existing VCN, hands it to the host as a proposal and reports it. A delete
// has no plan and no body: the request is the registry's delete operation of the kind on the bound resource, conditional on the
// observed revision. It never sends; whether the host sends anything is the host's decision, from its own derivation.
func ProposeDeleteVcn(auth, data []byte) ([]byte, error) {
	return proposeDelete(data, opDeleteVcn, kindVcn)
}

// ProposeDeleteSubnet is ProposeDeleteVcn for a subnet.
func ProposeDeleteSubnet(auth, data []byte) ([]byte, error) {
	return proposeDelete(data, opDeleteSubnet, kindSubnet)
}

// proposeDelete is the one proposal mechanism of the delete of every kind it serves.
func proposeDelete(data []byte, abiOp, kind string) ([]byte, error) {
	var req destroyRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errResult(&providerError{Class: classValidation, Message: abiOp + " request is not valid JSON: " + err.Error()})
	}
	if req.Kind != kind {
		return errResult(&providerError{Class: classValidation, FieldPath: "kind", Message: abiOp + " proposes for " + kind + " only"})
	}
	opName, op, perr := resolveOp(req.Kind, roleDelete, req.Binding)
	if perr != nil {
		return errResult(perr)
	}
	if !pathSplicesID(op.path) {
		return errResult(&providerError{Class: classValidation, FieldPath: "plan.provider_operations", Message: "the delete operation names the resource in its path"})
	}
	if req.Binding.Revision == "" {
		return errResult(&providerError{Class: classValidation, FieldPath: "binding.revision", Message: "a delete proposal carries the observed revision it is made against"})
	}
	path := opPath(req.Binding, op.path)
	raw, err := callHostSend(marshalSend(proposalIntent, req.Binding, buildSendHTTP(req.Binding, op.method, path, nil, req.Binding.Revision)))
	if err != nil {
		return errResult(&providerError{Class: classTransport, Message: "proposal: " + err.Error()})
	}
	var resp sendResponse
	if json.Unmarshal(raw, &resp) != nil || resp.Outcome != proposalOutcome {
		return errResult(&providerError{Class: classProvider, Message: "the host did not take the proposal"})
	}
	empty := sha256.Sum256(nil)
	exec := sha256.Sum256([]byte("cic-delete-execution-v1\n" + req.Kind + "\n" + opName + "\n" + req.Binding.ResourceID + "\n" + req.Binding.Revision + "\n" + req.Binding.BindingDigest))
	return okResult(proposalResult{Status: "proposed", Operation: opName, Method: op.method, Path: path, BodySHA256: "sha256:" + hex.EncodeToString(empty[:]), ExecutionDigest: "sha256:" + hex.EncodeToString(exec[:])})
}
