# cic-module-oracle-cloud

A CIC provisioner module targeting **Oracle Cloud Infrastructure (OCI)** — the
first repository in the `cic-module-<provider>` namespace. Sibling modules
(`cic-module-aws`, `cic-module-azure`, …) would follow the same shape.

Derived from the [base-repo](https://github.com/CentralInfraCore/base-repo)
`wasm/main` template: a CIC iSDK guest module — a small WASM binary that the
relay host (`CIC-Relay/core/cabinet`) loads via [wazero](https://wazero.io) and
drives through the `Call` ABI, with a cryptographically signed release pipeline.

## What it does

Given a declared desired OCI state (an intent), this module is designed to drive the OCI REST API to reconcile it. A
WASM guest is sandboxed and has no sockets, so it does **not** call OCI directly. Its only CIC host import is
`cic-flow.send`: the guest describes the request structurally, and the host validates the target against the operator
policy, signs it with a key the guest cannot name, and sends it. The committed binary also imports WASI preview1
functions of the TinyGo runtime (`fd_write`, `proc_exit`, `clock_time_get`, `args_sizes_get`, `args_get`, `random_get`).

```
[cic-module-oracle-cloud]              [CIC-Relay]
  WASM guest (this repo)                 host (capability boundary)
    Call(op, auth, data) ──ABI──►
    import: cic-flow.send       ──►      policy → egress → signature → HTTP → interaction record
```

## Status

**Not production ready.** No write operation of this module has been established against live OCI through the current
host contract. Do not point it at a tenancy you care about.

This section describes the `devel` branch at `a59e0fc` (2026-12-04). `main` (`5d0a327`, 2026-09-28) is 79 commits behind and
this section makes no claim about it. There is no release: `project.yaml` is version `0.1.0` with the signature fields not
filled in, and the repository has no GitHub release (the tag `baseline-01-2026-11-30` marks an older demonstration state).

The eight `cic:provider` operations are implemented in Go (TinyGo guest) and dispatched by `module/abi.go`:

| Operation | Handler | Host call | Tests (examples) | Real module through the Relay, integrated |
|---|---|---|---|---|
| `describe` | `module/provider.go:178` | none | `TestDescribeManifest` | no |
| `validate` | `module/provider.go:237` | none | `TestValidateSubnet` | no |
| `plan` | `module/provider.go:464` | none | `TestPlanLifecycleDecidesWhatTheTargetMustCarry` | no |
| `observe` | `module/provider.go:1090` | `cic-flow.send` | `TestObserve`, `TestObservationOperationsOnlyIssueReads` | **yes**, GET only, stub provider |
| `execute` | `module/provider.go:1269` | `cic-flow.send` | `TestACreateRunsWithoutAResourceIDAndIsRefusedWithOne`, `TestRelayIntegrationExecuteSigned` | no |
| `poll` | `module/provider.go:855` | `cic-flow.send` | `TestPoll` | no |
| `invoke` | `module/provider.go:771` | `cic-flow.send` | `TestInvoke`, `TestInvokeAsync` | no |
| `destroy` | `module/provider.go:704` | `cic-flow.send` | `TestDestroy` | no |

What was run at `a59e0fc`:

- CI on the commit: `lint_and_test` and `docgate` succeeded; the former builds a fresh guest and requires the real-WASM create
  tests to pass.
- A developer run on 2026-12-05, `go test ./...` in `module/` with Go 1.26.9: 698 passed (147 tests and 551 subtests), 0 failed, 4 skipped without
  `CIC_MODULE_WASM_PATH`; those four pass when it names the committed `module.wasm`
  (`sha256:88ff6b03befeb87630b7e34611ec34455b7f82cda83828757836301f96f408eb`).
- `TestHostLoadProviderOps` calls all eight operations of the committed binary with empty input; it shows dispatch and a
  well-formed answer, not behaviour. The other tests use a mock host or a local key in place of Vault, and a fake provider.

Integrated evidence is narrower: with the Relay at `c823610` the committed binary is exercised for **`observe` only**, with
synthetic trust and a stub provider:

- [`e2e_oracle_module_test.go`](https://github.com/CentralInfraCore/CIC_Relay/blob/c823610fde198107c350ee094e94859bb29671c7/cmd/relay/e2e_oracle_module_test.go), the read through the send boundary:
  [cross-repository run](https://github.com/CentralInfraCore/CIC_Relay/actions/runs/47512320326), which pins this module at `a59e0fc`;
- [`e2e_acceptance_test.go`](https://github.com/CentralInfraCore/CIC_Relay/blob/c823610fde198107c350ee094e94859bb29671c7/cmd/relay/e2e_acceptance_test.go), the full acceptance on four mapped fields:
  [acceptance run](https://github.com/CentralInfraCore/CIC_Relay/actions/runs/47512320321).

These are developer measurements; nobody outside the developers has reproduced them. Production acceptance is not established.

**Real OCI.** [`docs/design/manual-verification.md`](docs/design/manual-verification.md) records manual runs against real
tenancies on 2026-08-04 and 2026-08-05. They called the Go handlers directly with a local key, before the module moved to
`cic-flow.send` (2026-11-28). They are history: they do not establish the current binary, the current host contract or the
Relay path.

## Language

The module on `devel` is written in Go. An earlier version of this file listed the choice between Go and Rust as open; this
file records no further decision.


---

## Getting Started

### Prerequisites

- `docker`
- `docker-compose`
- `make`
- `git`

### Quick Start

1. **Start the Vault Signing Agent** (separate terminal):
   ```sh
   ./tools/vault-sign-agent.sh -k <key.pem> -c <cert.crt> --root-ca-file <root.pem>
   ```
2. **Initialize the environment:**
   ```sh
   make infra.deps
   make build
   make up
   make repo.init
   ```
3. **Build and test the WASM module:**
   ```sh
   make wasm.build
   make wasm.test
   ```

See the [Developer Workflow](docs/en/workflow.md) for day-to-day development.

---

## Makefile Commands

- `make wasm.build` — build `module/module.wasm` with TinyGo and compute its `buildHash`.
- `make wasm.integrity-verify` — verify the committed `module.wasm`'s sha256 matches `project.yaml`'s `metadata.buildHash` (integrity gate, no rebuild).
- `make wasm.repro-probe` — rebuild to a scratch path and *report* bit-reproducibility (non-fatal supply-chain signal, issue #2).
- `make wasm.test` — host-load `module.wasm` against the relay cabinet ABI (wazero).
- `make check` — all code-quality checks (lint, format, typecheck).
- `make golang.quality` — Go quality gate (fmt/vet/lint/vuln) for `module/`.
- `make test` — Python test suite.
- `make manifest-verify` / `make manifest-update` — verify/regenerate `MANIFEST.sha256`.
- `make verify-release` — offline release-readiness check (schema, buildHash, ABI exports, manifest, provenance).
- `make release VERSION=v1.2.3` — create a signed release.

See the [Makefile Cheatsheet](docs/en/makefile-cheatsheet.md) for the full list.

---

## Inherited: Schema Compiler & Signing Infrastructure

The release/signing pipeline (`tools/`, `mk/infra.mk`, `project.yaml` +
`project.schema.yaml`) is inherited from the CIC schema-compiler ecosystem.
Vault handles signing (private keys never leave Vault); the environment is
containerized for reproducibility. Most work on this module will not touch it
beyond `make release`.
