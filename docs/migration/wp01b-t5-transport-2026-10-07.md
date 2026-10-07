# T5 mutation transport boundary, 2026-10-07

TASK: prevent hidden redirect/reused-connection submission of PVE mutations.
ROLE: bounded implementer; no live PVE action.
BASE: `fbf7ead398090804b10131731ffc7c0739c093e8`.
BRANCH: `agent/wp01b-t5-transport-20261007`.

This is a prerequisite to the accepted T5 coherent cutover, not a completed
cutover. Migration 17 registration and Manager issuance/settlement remain pending.
The other writer's uncommitted T5 files have not been changed.

Every non-GET request uses a copy of the caller client and a cloned standard
transport with fresh HTTP/1 connections, no redirects and no replayable body.
Unsupported custom transports fail before submission. TLS verification, proxy,
dial and timeout configuration remain inherited; reads keep their original
connection/redirect policy. Explicit Go 1.24+ Protocols is constrained too;
build-tagged compatibility retains the repository's Go 1.22 minimum.
Mutation 3xx is UNKNOWN, never definite rejection or synchronous success.

RED before implementation: 15 method/status redirect cases produced two arrivals
and returned success; successive mutations reused their connection. An immutable
baseline overlay also reproduces explicit HTTP/2 use. GREEN: focused tests pass,
including dropped-response arrival count, caller redirect policy preservation and
TLS HTTP/1 mutation versus HTTP/2 read. Full Windows build, vet, tests, diff check
and public hygiene pass. Windows race cannot run without CGO/a C compiler; no
Windows race pass is claimed. Hosted Linux/race and independent review are pending.

Arrival guarantees concern the controlled Go transport, not retries by an external
proxy or a caller deliberately issuing a second operation. Manager must still
durably open each issuance before send, persist UPID before polling and settle
only exact S0/S1 evidence. No status-based replay is authorized.
