# Dependents reads of a delete (F-04)

The host decides whether a delete may be signed only on its own read of what depends on the object. The module declares the read operations so the gate can grant them; the module never runs them (like the other `list_*` operations, they take no payload: request and response schema `cic:provider:not-admitted`).

| operation | host read | element id / parent member | kind |
|---|---|---|---|
| `list_vcn_subnets` | `GET /20160918/subnets?compartmentId=<scope>&vcnId=<vcn>` | `id` / `vcnId` | VCN |
| `list_subnet_private_ips` | `GET /20160918/privateIps?subnetId=<subnet>` | `id` / `subnetId` | Subnet |
| `list_instance_volume_attachments` | `GET /20160918/volumeAttachments?compartmentId=<scope>&instanceId=<instance>` | `id` / `instanceId` | Instance |

The relay's operator policy binds each read to exactly these query keys; the read must be a whole, un-paged listing the provider filtered by the parent, and every element must name the parent. The Relay judges the evidence and refuses the delete, before any provider write, when a dependent is shown, when the read is incomplete or not the host's own, or when the evidence is missing.

## What each kind observes, and what it does not

- **VCN** — observes the subnets of the VCN. Does **not** observe the other things that can keep a VCN from being deleted at the provider (gateways, non-default route tables and security lists, DHCP options, network security groups, DRG attachments, peering). A VCN delete is therefore proven free of *subnets* only.
- **Subnet** — observes the private IPs allocated in the subnet, which is how the provider records anything attached in it (an instance's VNIC, a secondary VNIC, a service endpoint). Dependents are reported as private-IP identifiers, not as the owning object: the list shows *that* something is attached, and the ledger, not this read, says which CIC-managed object it is. The read carries no compartment, so the scope is not part of the query; the evidence document still names the scope the Decision is for.
- **Instance** — observes the block-volume attachments of the instance. The instance's own primary VNIC and boot-volume attachments are parts of the instance, not dependents, and are not observed. Secondary VNIC attachments are not observed (the attachment listing does not distinguish them from the primary one).

## Proof boundary (all kinds)

The proof holds at the moment of the host's read. A dependent created after the read and before the provider's DELETE is not excluded; a dependent of a kind the read does not cover is not excluded; the provider's own filter semantics are the provider's claim. The relay reports the evidence; it takes no decision on the provider's behalf.
