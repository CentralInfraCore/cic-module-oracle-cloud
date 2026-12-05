# cic-module-oracle-cloud

CIC provisioner-modul **Oracle Cloud Infrastructure (OCI)** célra — az első repo
a `cic-module-<provider>` névtérben. A testvér-modulok (`cic-module-aws`,
`cic-module-azure`, …) ugyanezt a formát követnék.

A [base-repo](https://github.com/CentralInfraCore/base-repo) `wasm/main`
template-jéből származtatva: CIC iSDK guest modul — egy kicsi WASM bináris,
amelyet a relay host (`CIC-Relay/core/cabinet`) [wazero](https://wazero.io)-n át
tölt be, és a `Call` ABI-n keresztül vezérel, kriptográfiailag aláírt release
pipeline-nal.

## Mit csinál

Egy deklarált kívánt OCI-állapotból (szándék) kiindulva a modul célja az OCI REST API-t a kívánt állapot felé hajtani. A
WASM guest sandboxolt és nincs socketje, ezért **nem** hívja közvetlenül az OCI-t. Egyetlen CIC host importja a
`cic-flow.send`: a guest strukturáltan leírja a kérést, a host pedig ellenőrzi a célt az operátori szabályzat szerint, a
guest által meg nem nevezhető kulccsal aláírja és elküldi. A commitolt bináris a TinyGo futtatókörnyezet WASI preview1
függvényeit is importálja (`fd_write`, `proc_exit`, `clock_time_get`, `args_sizes_get`, `args_get`, `random_get`).

```
[cic-module-oracle-cloud]              [CIC-Relay]
  WASM guest (ez a repo)                 host (capability-határ)
    Call(op, auth, data) ──ABI──►
    import: cic-flow.send       ──►      szabályzat → egress → aláírás → HTTP → interakciós rekord
```

## Állapot

**Nem production-kész.** A modul egyetlen író művelete sincs igazolva élő OCI ellen a jelenlegi host-szerződésen át. Ne
irányítsd olyan tenancyre, amely számít.

Ez a szakasz a `devel` ágat írja le az `a59e0fc` commiton (2026-12-04). A `main` (`5d0a327`, 2026-09-28) 79 committal
lemaradt, róla ez a szakasz nem állít semmit. Release nincs: a `project.yaml` `0.1.0` verziójú, az aláírásmezői
kitöltetlenek, GitHub release nincs (a `baseline-01-2026-11-30` tag egy régebbi demonstrációs állapotot jelöl).

A nyolc `cic:provider` művelet Go-ban (TinyGo guest) implementált, a diszpécser a `module/abi.go`:

| Művelet | Handler | Host-hívás | Tesztek (példák) | Valódi modul a Relayen át, integráltan |
|---|---|---|---|---|
| `describe` | `module/provider.go:178` | nincs | `TestDescribeManifest` | nem |
| `validate` | `module/provider.go:237` | nincs | `TestValidateSubnet` | nem |
| `plan` | `module/provider.go:464` | nincs | `TestPlanLifecycleDecidesWhatTheTargetMustCarry` | nem |
| `observe` | `module/provider.go:1090` | `cic-flow.send` | `TestObserve`, `TestObservationOperationsOnlyIssueReads` | **igen**, csak GET, csonk szolgáltató |
| `execute` | `module/provider.go:1269` | `cic-flow.send` | `TestACreateRunsWithoutAResourceIDAndIsRefusedWithOne`, `TestRelayIntegrationExecuteSigned` | nem |
| `poll` | `module/provider.go:855` | `cic-flow.send` | `TestPoll` | nem |
| `invoke` | `module/provider.go:771` | `cic-flow.send` | `TestInvoke`, `TestInvokeAsync` | nem |
| `destroy` | `module/provider.go:704` | `cic-flow.send` | `TestDestroy` | nem |

Mi futott az `a59e0fc` commiton:

- CI: a `lint_and_test` és a `docgate` sikeres; az előbbi friss guestet épít, és megköveteli a valódi WASM create tesztek
  sikerét.
- Fejlesztői futás 2026-12-05-én, `go test ./...` a `module/` alatt, Go 1.26.9: 698 sikeres (147 teszt és 551 alteszt), 0 hibás, `CIC_MODULE_WASM_PATH`
  nélkül 4 kihagyva; ez a négy sikeres, ha a változó a commitolt `module.wasm`-ra mutat
  (`sha256:88ff6b03befeb87630b7e34611ec34455b7f82cda83828757836301f96f408eb`).
- A `TestHostLoadProviderOps` a commitolt bináris mind a nyolc műveletét üres bemenettel hívja: diszpécsert és jól formált
  választ mutat, viselkedést nem. A többi teszt mock hostot vagy a Vault helyett helyi kulcsot, és hamis szolgáltatót használ.

Az integrált evidencia szűkebb: a Relay `c823610` commitjával a commitolt bináris **csak az `observe`** műveletre van
kipróbálva, szintetikus bizalommal és csonk szolgáltatóval:

- [`e2e_oracle_module_test.go`](https://github.com/CentralInfraCore/CIC_Relay/blob/c823610fde198107c350ee094e94859bb29671c7/cmd/relay/e2e_oracle_module_test.go), olvasás a küldési határon át:
  [repóközi futás](https://github.com/CentralInfraCore/CIC_Relay/actions/runs/47512320326), amely ezt a modult az `a59e0fc` commiton pineli;
- [`e2e_acceptance_test.go`](https://github.com/CentralInfraCore/CIC_Relay/blob/c823610fde198107c350ee094e94859bb29671c7/cmd/relay/e2e_acceptance_test.go), teljes acceptance négy leképezett mezőre:
  [acceptance-futás](https://github.com/CentralInfraCore/CIC_Relay/actions/runs/47512320321).

Ezek fejlesztői mérések; a fejlesztőkön kívül még senki nem reprodukálta őket. Production acceptance nincs igazolva.

**Valódi OCI.** A [`docs/design/manual-verification.md`](docs/design/manual-verification.md) 2026-08-04-i és 08-05-i kézi
futásokat rögzít valódi tenancyken. Ezek közvetlenül a Go handlereket hívták helyi kulccsal, még a `cic-flow.send`-re való
átállás (2026-11-28) előtt. Történeti adatok: a mai binárist, a mai host-szerződést és a Relay-utat nem igazolják.

## Nyelv

A `devel` ágon a modul Go-ban íródott. A fájl korábbi változata nyitottnak írta a Go–Rust választást; további döntést ez a
fájl nem rögzít.


---

Fejlesztéshez és a make-parancsokhoz lásd az angol [README.md](README.md)-t és a
[docs/](docs/) alatti szerződéseket.
