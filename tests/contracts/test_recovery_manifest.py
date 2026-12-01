"""Offline specification tests, not a backup/restore/resume implementation.

Only the runbook is read. Blob inventories and filesystem metadata are synthetic;
no path from a manifest is opened. Native record compatibility is tested in Go.
"""
import copy
from dataclasses import dataclass
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import textwrap
import unittest

RUNBOOK = Path(__file__).resolve().parents[2] / "docs/runbooks/noncontroller-recovery.md"
ROLES = {
    "kanban", "ops-journal", "ops-lock", "ops-audit", "pinned-run",
    "worker-record", "worker-lock", "worker-lease", "worker-events",
    "worker-proof", "artifact", "prerequisite-manifest",
}
GLOBAL_ROLES = {"kanban", "ops-journal", "ops-lock", "ops-audit", "prerequisite-manifest"}
RUN_ROLES = ROLES - GLOBAL_ROLES
ISSUERS = {"gateway", "dispatcher", "planner", "scheduler", "runner", "stdio-client"}


def strict_json(raw):
    def pairs(items):
        result = {}
        for key, value in items:
            if key in result:
                raise ValueError("duplicate member")
            result[key] = value
        return result
    return json.loads(raw, object_pairs_hook=pairs)


def schema_check(value, schema, root):
    """Validate the deliberately small JSON Schema subset in the runbook."""
    if "$ref" in schema:
        return schema_check(value, root["$defs"][schema["$ref"].split("/")[-1]], root)
    checks = {"object": lambda x: type(x) is dict,
              "array": lambda x: type(x) is list,
              "string": lambda x: type(x) is str,
              "integer": lambda x: type(x) is int,
              "boolean": lambda x: type(x) is bool}
    if "type" in schema and not checks[schema["type"]](value):
        raise ValueError("type")
    if "const" in schema and (type(value) is not type(schema["const"]) or value != schema["const"]):
        raise ValueError("constant")
    if "enum" in schema and value not in schema["enum"]:
        raise ValueError("enum")
    if isinstance(value, dict):
        if set(schema.get("required", [])) - value.keys():
            raise ValueError("missing member")
        props = schema.get("properties", {})
        if schema.get("additionalProperties") is False and value.keys() - props.keys():
            raise ValueError("extra member")
        for key in value.keys() & props.keys():
            schema_check(value[key], props[key], root)
    if isinstance(value, list):
        if not schema.get("minItems", 0) <= len(value) <= schema.get("maxItems", 256):
            raise ValueError("array bounds")
        for item in value:
            schema_check(item, schema["items"], root)
    if isinstance(value, str):
        if not schema.get("minLength", 0) <= len(value) <= schema.get("maxLength", 4096):
            raise ValueError("string bounds")
        if "pattern" in schema and re.fullmatch(schema["pattern"], value) is None:
            raise ValueError("pattern")
    if type(value) is int and not schema.get("minimum", value) <= value <= schema.get("maximum", value):
        raise ValueError("integer bounds")


def canonical_path(value, absolute=False):
    p = PurePosixPath(value)
    return (p.is_absolute() == absolute and str(p) == value and
            not any(part in (".", "..") for part in value.split("/")) and
            "\\" not in value and "\x00" not in value and
            not any(ord(c) < 32 for c in value) and
            not value.startswith("//"))


def manifest_digest(manifest):
    """Fixture receipt encoding: sorted keys, compact JSON, UTF-8."""
    return hashlib.sha256(json.dumps(
        manifest, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def validate_manifest(raw, schema, trusted, blobs, metadata, *, authorized_relocation=None):
    """Proposed offline gate. An exception means UNKNOWN; never resumes anything.

    trusted is an independently retained receipt, not data copied from raw.
    authorized_relocation models separate, operator-verified owner evidence;
    a reference string alone is NOT verification of real authorization.
    metadata models lstat of every parent/file; no real files are inspected.
    """
    m = strict_json(raw)
    schema_check(m, schema, schema)
    for key in ("snapshot_id", "source_sha", "versions", "runs", "generation", "gate"):
        if m[key] != trusted[key]:
            raise ValueError("identity/version disagreement")
    if {i["name"] for i in m["issuers"]} != ISSUERS:
        raise ValueError("issuer inventory")
    if len(m["issuers"]) != len(ISSUERS) or not all(i["stopped"] for i in m["issuers"]):
        raise ValueError("issuers not quiescent")
    root = m["private_root"]
    # Contract storage is private service state, never source, web roots or temp.
    if not canonical_path(root, absolute=True) or not root.startswith("/srv/private/"):
        raise ValueError("private root")
    if set(blobs) != {f["path"] for f in m["files"]} or len(blobs) != len(m["files"]):
        raise ValueError("incomplete or duplicated inventory")
    if {f["role"] for f in m["files"]} != ROLES:
        raise ValueError("consistency boundary")
    runs = {r["run_id"]: r for r in m["runs"]}
    keys = {r["idempotency_key"] for r in m["runs"]}
    if len(runs) != len(m["runs"]) or len(keys) != len(runs):
        raise ValueError("duplicate run or operation")
    for r in runs.values():
        if not r["idempotency_key"].startswith(r["card_id"] + ":attempt:") or not r["idempotency_key"].endswith(":start"):
            raise ValueError("card/step binding")
    coverage = {run: set() for run in runs}
    for f in m["files"]:
        if f["role"] in GLOBAL_ROLES:
            if f["run_id"] != "":
                raise ValueError("global file has run binding")
        elif f["run_id"] not in runs:
            raise ValueError("unknown run binding")
        else:
            coverage[f["run_id"]].add(f["role"])
        p = f["path"]
        if not canonical_path(p) or f["snapshot_id"] != m["snapshot_id"]:
            raise ValueError("file identity/path")
        if len(blobs[p]) != f["size"] or hashlib.sha256(blobs[p]).hexdigest() != f["sha256"]:
            raise ValueError("content disagreement")
        # Reject symlinks/special files/world-readable parents in the modeled tree.
        for parent in [PurePosixPath("."), *list(PurePosixPath(p).parents)[:-1]]:
            if metadata.get(str(parent)) != ("directory", "0700", "service-account"):
                raise ValueError("private parent")
        if metadata.get(p) != ("file", "0600", "service-account"):
            raise ValueError("private file")
    if any(roles != RUN_ROLES for roles in coverage.values()):
        raise ValueError("incomplete per-run boundary")
    expected = trusted
    if authorized_relocation is not None:
        a = authorized_relocation
        fields = {"manifest_sha256", "source_root", "target_root", "authorization_reference"}
        if type(a) is not dict or set(a) != fields or any(type(v) is not str for v in a.values()):
            raise ValueError("relocation evidence shape")
        if (a["manifest_sha256"] != manifest_digest(trusted) or
                a["source_root"] != trusted["private_root"] or a["target_root"] != root or
                a["source_root"] == a["target_root"] or
                re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9:_-]{0,127}", a["authorization_reference"]) is None):
            raise ValueError("relocation authorization disagreement")
        expected = copy.deepcopy(trusted)
        expected["private_root"] = root
    # Bind EVERY proposed field, including the root and quiescence inventory.
    # Relocation changes only the comparison copy; original evidence is retained.
    if m != expected:
        raise ValueError("inventory differs from independently retained receipt")
    return m


def synthetic_snapshot(issuers):
    if set(issuers) != ISSUERS or any(issuers.values()):
        raise ValueError("cannot snapshot with an active or unaccounted issuer")
    # Opaque bytes here exercise custody only, not a fabricated Kanban DB format.
    return {role + "/synthetic": ("synthetic " + role).encode() for role in sorted(ROLES)}


class RecoveryManifestContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = RUNBOOK.read_text(encoding="utf-8")
        cls.schema = strict_json(text.split("```json recovery-manifest-schema\n", 1)[1].split("\n```", 1)[0])

    def setUp(self):
        self.blobs = synthetic_snapshot(dict.fromkeys(ISSUERS, False))
        self.manifest = {
            "manifest_revision": 2, "generation": 3, "gate": "captured", "snapshot_id": "synthetic-1", "source_sha": "a" * 40,
            "private_root": "/srv/private/recovery", "directory_mode": "0700", "file_mode": "0600",
            "versions": {"journal": 3, "hermes_sha": "b" * 40, "ops_sha": "a" * 40,
                         "runner_sha": "a" * 40, "runner_public": 1, "worker_record": "private-write-counter"},
            "runs": [{"card_id": "c1", "idempotency_key": "c1:attempt:1:start", "run_id": "r-" + "c" * 48,
                         "vmid": 3000, "host": "example.invalid", "harness": "codex",
                         "repo": "/work/example", "base_ref": "d" * 40, "objective_file": "objective.md", "objective_sha256": "e" * 64}],
            "issuers": [{"name": n, "stopped": True} for n in sorted(ISSUERS)],
            "files": [{"role": p.split("/")[0], "path": p, "size": len(b),
                       "sha256": hashlib.sha256(b).hexdigest(), "snapshot_id": "synthetic-1",
                       "run_id": "" if p.split("/")[0] in GLOBAL_ROLES else "r-" + "c" * 48} for p, b in self.blobs.items()],
        }
        self.trusted = copy.deepcopy(self.manifest)
        self.metadata = {".": ("directory", "0700", "service-account")}
        for p in self.blobs:
            self.metadata[p] = ("file", "0600", "service-account")
            self.metadata[p.split("/")[0]] = ("directory", "0700", "service-account")

    def validate(self, **kwargs):
        return validate_manifest(json.dumps(self.manifest), self.schema, self.trusted,
                                 self.blobs, self.metadata, **kwargs)

    def test_complete_stopped_synthetic_boundary(self):
        self.assertEqual(self.validate()["snapshot_id"], "synthetic-1")

    def add_second_run(self):
        run = {**self.manifest["runs"][0], "card_id": "c2", "idempotency_key": "c2:attempt:1:start",
               "run_id": "r-" + "d" * 48, "vmid": 3001, "host": "worker-two.example.invalid"}
        self.manifest["runs"].append(run)
        for role in sorted(RUN_ROLES):
            p = role + "/second"
            blob = ("synthetic second " + role).encode()
            self.blobs[p] = blob
            self.metadata[p] = ("file", "0600", "service-account")
            self.manifest["files"].append({"role": role, "path": p, "size": len(blob),
                "sha256": hashlib.sha256(blob).hexdigest(), "snapshot_id": self.manifest["snapshot_id"],
                "run_id": run["run_id"]})
        self.trusted = copy.deepcopy(self.manifest)

    def test_multi_run_boundary_requires_every_run_and_exact_generation(self):
        self.add_second_run()
        self.assertEqual(len(self.validate()["runs"]), 2)
        original = copy.deepcopy(self.manifest)
        for role in RUN_ROLES:
            with self.subTest(missing_role=role), self.assertRaises(ValueError):
                self.manifest = copy.deepcopy(original)
                # Reassign the second run's only member of this role to the first.
                # Even an internally re-signed manifest cannot omit its coverage.
                for f in self.manifest["files"]:
                    if f["role"] == role:
                        f["run_id"] = original["runs"][0]["run_id"]
                self.trusted = copy.deepcopy(self.manifest)
                self.validate()
        for field, value in (("generation", 2), ("generation", 4), ("gate", "active")):
            self.manifest = copy.deepcopy(original)
            self.trusted = copy.deepcopy(original)
            self.manifest[field] = value
            with self.subTest(field=field, value=value), self.assertRaises(ValueError):
                self.validate()

    def test_multi_run_duplicate_foreign_and_missing_bindings_refuse(self):
        self.add_second_run()
        original = copy.deepcopy(self.manifest)
        for change in ("duplicate-run", "duplicate-key", "wrong-card", "missing-run", "foreign-file"):
            self.manifest = copy.deepcopy(original)
            if change == "duplicate-run":
                self.manifest["runs"][1]["run_id"] = self.manifest["runs"][0]["run_id"]
            elif change == "duplicate-key":
                self.manifest["runs"][1]["idempotency_key"] = self.manifest["runs"][0]["idempotency_key"]
            elif change == "wrong-card":
                self.manifest["runs"][1]["card_id"] = "foreign"
            elif change == "missing-run":
                self.manifest["runs"].pop()
            else:
                self.manifest["files"][-1]["run_id"] = "r-" + "f" * 48
            self.trusted = copy.deepcopy(self.manifest)
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.validate()

    def test_quiesce_every_issuer_before_snapshot(self):
        for name in ISSUERS:
            with self.subTest(issuer=name), self.assertRaises(ValueError):
                synthetic_snapshot({n: n == name for n in ISSUERS})

    def test_concurrent_stdio_client_blocks_even_with_unchanged_files(self):
        for issuer in self.manifest["issuers"]:
            if issuer["name"] == "stdio-client":
                issuer["stopped"] = False
        with self.assertRaises(ValueError):
            self.validate()

    def test_missing_newer_or_corrupt_member_blocks(self):
        for role in ROLES:
            p = role + "/synthetic"
            original = self.blobs[p]
            for replacement in (None, b"newer journal or database", b"{"):
                with self.subTest(role=role, replacement=replacement), self.assertRaises(ValueError):
                    if replacement is None:
                        del self.blobs[p]
                    else:
                        self.blobs[p] = replacement
                    self.validate()
                self.blobs[p] = original

    def test_changed_identity_version_or_artifact_binding_blocks(self):
        for section in (self.manifest["versions"], self.manifest["runs"][0]):
            for field, original in section.copy().items():
                with self.subTest(section=section, field=field), self.assertRaises(ValueError):
                    if type(original) is int:
                        changed = original + 1
                    elif re.fullmatch(r"[a-f0-9]{40}", original):
                        changed = "e" * 40
                    elif field == "run_id":
                        changed = "r-" + "e" * 48
                    else:
                        changed = original + "-other"
                    section[field] = changed
                    self.validate()
                section[field] = original
        for field in ("snapshot_id", "source_sha"):
            original = self.manifest[field]
            self.manifest[field] = "e" * 40
            with self.assertRaises(ValueError):
                self.validate()
            self.manifest[field] = original
        self.manifest["files"][0]["run_id"] = "r-" + "f" * 48
        with self.assertRaises(ValueError):
            self.validate()

    def test_newer_self_consistent_inventory_still_needs_original_receipt(self):
        p = "ops-journal/synthetic"
        self.blobs[p] = b"newer journal, same format version"
        for entry in self.manifest["files"]:
            if entry["path"] == p:
                entry["sha256"] = hashlib.sha256(self.blobs[p]).hexdigest()
                entry["size"] = len(self.blobs[p])
        with self.assertRaises(ValueError):
            self.validate()

    def test_changed_private_root_needs_separate_authorization(self):
        # Same bytes, metadata and independent receipt; only the destination moves.
        self.manifest["private_root"] = "/srv/private/other-recovery"
        with self.assertRaises(ValueError):
            self.validate()

    def test_relocation_requires_exact_separate_owner_evidence(self):
        original = copy.deepcopy(self.trusted)
        self.manifest["private_root"] = "/srv/private/other-recovery"
        approval = {
            "manifest_sha256": hashlib.sha256(json.dumps(
                self.trusted, sort_keys=True, separators=(",", ":")).encode()).hexdigest(),
            "source_root": self.trusted["private_root"],
            "target_root": self.manifest["private_root"],
            "authorization_reference": "synthetic-owner-approval-1",
        }
        for field in approval:
            bad = approval.copy()
            del bad[field]
            with self.subTest(missing=field), self.assertRaises(ValueError):
                self.validate(authorized_relocation=bad)
        for field, value in (
            ("manifest_sha256", "0" * 64),
            ("source_root", "/srv/private/unrelated"),
            ("target_root", "/srv/private/unrelated"),
            ("authorization_reference", ""),
            ("authorization_reference", " "),
            ("authorization_reference", True),
        ):
            with self.subTest(field=field, value=value), self.assertRaises(ValueError):
                self.validate(authorized_relocation={**approval, field: value})
        for bad in ({}, True, {**approval, "resume": True}):
            with self.subTest(approval=bad), self.assertRaises(ValueError):
                self.validate(authorized_relocation=bad)
        # Untrusted manifest text cannot supply its own permission.
        self.manifest["authorized_relocation"] = approval
        with self.assertRaises(ValueError):
            self.validate()
        del self.manifest["authorized_relocation"]
        self.assertEqual(self.validate(authorized_relocation=approval), self.manifest)
        self.assertEqual(self.trusted, original)
        self.assertEqual(approval["source_root"], original["private_root"])
        # Approval permits only that root change, not a new inventory or custody.
        for section in ("files", "issuers"):
            self.manifest[section].reverse()
            with self.subTest(inventory=section), self.assertRaises(ValueError):
                self.validate(authorized_relocation=approval)
            self.manifest[section].reverse()
        self.metadata["."] = ("directory", "0755", "service-account")
        with self.assertRaises(ValueError):
            self.validate(authorized_relocation=approval)

    def test_private_paths_and_custody(self):
        for root in ("/tmp/recovery", "/srv/private/../public", "/srv/private//recovery", "relative", "/srv/private/recovery/", "//srv/private/recovery"):
            with self.subTest(root=root), self.assertRaises(ValueError):
                self.manifest["private_root"] = root
                self.validate()
        self.manifest["private_root"] = "/srv/private/recovery"
        for key in list(self.metadata):
            original = self.metadata[key]
            for bad in (("symlink", "0600", "service-account"), (original[0], "0644", "service-account"), (original[0], original[1], "other")):
                with self.subTest(path=key, kind=bad[0]), self.assertRaises(ValueError):
                    self.metadata[key] = bad
                    self.validate()
                self.metadata[key] = original
        self.assertTrue(canonical_path("artifact/file"))
        for p in ("../escape", "/absolute", "artifact/../escape", "artifact//file", "artifact\\file", "artifact/./file", "artifact/\x00file"):
            self.assertFalse(canonical_path(p))
            with self.subTest(path=p), self.assertRaises(ValueError):
                self.manifest["files"][0]["path"] = p
                self.validate()

    def test_closed_schema_and_duplicate_json(self):
        for field in list(self.manifest):
            saved = self.manifest.pop(field)
            with self.subTest(missing=field), self.assertRaises(ValueError):
                self.validate()
            self.manifest[field] = saved
        for value in (True, 1, "2"):
            self.manifest["manifest_revision"] = value
            with self.assertRaises(ValueError):
                self.validate()
        self.manifest["manifest_revision"] = 2
        self.manifest["credential_value"] = ""
        with self.assertRaises(ValueError):
            self.validate()
        with self.assertRaises(ValueError):
            strict_json('{"manifest_revision":1,"manifest_revision":1}')

    def test_nested_schema_inventory_and_missing_metadata(self):
        for obj in (self.manifest["runs"][0], self.manifest["versions"],
                    self.manifest["issuers"][0], self.manifest["files"][0]):
            obj["unexpected"] = ""
            with self.assertRaises(ValueError):
                self.validate()
            del obj["unexpected"]
            key = next(iter(obj))
            value = obj.pop(key)
            with self.assertRaises(ValueError):
                self.validate()
            obj[key] = value
        self.manifest["files"].append(copy.deepcopy(self.manifest["files"][0]))
        with self.assertRaises(ValueError):
            self.validate()
        self.manifest["files"].pop()
        self.manifest["issuers"][0] = copy.deepcopy(self.manifest["issuers"][1])
        with self.assertRaises(ValueError):
            self.validate()
        self.manifest["issuers"] = copy.deepcopy(self.trusted["issuers"])
        for key in list(self.metadata):
            value = self.metadata.pop(key)
            with self.assertRaises(ValueError):
                self.validate()
            self.metadata[key] = value

    def test_no_resume_authority_from_manifest_or_exit75(self):
        # Even perfect custody establishes only an offline candidate. There is no
        # platform read-back, approved live receipt or resume implementation here.
        self.validate()
        self.manifest["resume"] = True
        with self.assertRaises(ValueError):
            self.validate()
        text = RUNBOOK.read_text(encoding="utf-8")
        self.assertIn("exit 75", text)
        self.assertIn("UNKNOWN", text)
        self.assertIn("OPEN", text)
        self.assertIn("max-retries=0", text)


# Complete, independently pinned wording inventory for this bounded runbook.
# Every prose sentence is listed, including factual/evidence limits: selecting
# only permission keywords missed relocation and rollback in earlier rounds.
# Table framing, receipt fields and commands are included so new text cannot
# hide in an unclassified block. The named JSON schema has a canonical digest
# below; RecoveryManifestContract checks its semantics. No general fence/comment or
# keyword filter may discard prose. Review this table when changing the guide;
# never regenerate it as part of a test run. This is not a language evaluator.
SCHEMA_PLACEHOLDER = "<recovery-manifest-schema>"
SCHEMA_SHA256 = "ad1214137a4995501e13d9ddb0beb533eb25bf8d610e6f921f68e5e4e970d56c"
RUNBOOK_STATEMENTS = {
    '# Coordinated recovery for the no-Controller path': (
        'WP-10 / C-10, source contract dated 2026-10-15.',
        'Activation remains blocked.',
        'This is an offline recovery specification, not an installer or executable backup, '
        'restore, upgrade or resume tool.',
        'The tests use synthetic files and fake adapters; no real backup, service or guest is '
        'inspected.',
        'The old [Controller recovery guide](../recovery.md) is frozen and does not implement '
        'this procedure.',
        '[Prerequisites](../provisioning/prerequisites.md) and the [Hermes '
        'templates](../../deploy/hermes/README.md) retain their independent gates.',
    ),
    '## Authority and consistency boundary': (
        'Hermes Kanban owns scheduling; ops MCP and the forced-command runner own the '
        'restricted action path.',
        'Preserve the following as one consistency boundary.',
        'A Kanban-only restore is incomplete, even if its database opens successfully.',
        'Capture all cards/runs; the offline inventory now models multiple runs and shared service files.',
        'Record explicit absence for conditional files in the private operator inventory; never '
        'omit something merely because its read failed.',
        '| Component | Current source format and required custody |',
        '| --- | --- |',
        '| Kanban state | Exact pinned Hermes database, journals/WAL/sidecars and '
        'card/run/review/failure/requeue identity.',
        'Determine its native consistent snapshot method against the pinned Hermes source; this '
        'package supplies no DB serializer.',
        'Stop every writer first. |',
        '| Ops journal | `HOMELAB_OPS_MCP_STATE_PATH`: JSON `Version: 3`, `Operations` keyed by exact idempotency key.',
        'Each operation includes `Kind`, `Card`, `Attempt`, `Key`, `Params`, `Unknown`, `VMID`, `Profile`, '
        '`RunID`, `Start`, `Receipt`, `Released`, `Wire`.',
        'Optional `Terminal`, `Custody` and `Worker` preserve authoritative terminal state, an identity-bound independent custody receipt and the completed create reply.',
        'Optional `Completed` stores an immutable historical completion receipt with `RequestDigest` and `Result`.',
        '`RequestDigest` binds the result to the exact `Kind`, `Card`, `Key` and `Params`; it is a SHA-256 digest, not a signature.',
        '`Generation`, `Gate` and `Transitions` record the admission epoch and explicit operator transitions. Preserve intent and receipts, not just terminal summaries. |',
        '| Ops lock, audit, intent remnants | State path plus `.lock`, configured audit file, '
        'any `.ops-intent-*` files and their original bytes/metadata.',
        'The journal embeds per-wire HTTP intent (`Method`, `Path`), receipts and reservations.',
        'An intent remnant is evidence, never a replacement journal.',
        'Copying a lock file does not copy an OS lock.',
        'Do not unlink/replace the lock inode, including across restart. Its append-only fsynced witness binds the exact journal digest and generation to that inode; copying the bytes does not recreate continuity. |',
        '| Pinned requests | State path plus `.run-<run_id>`: canonical JSON `StartRunRequest` (`Host`, `Harness`, `Repo`, `BaseRef`, `ObjectiveFile`, `ObjectiveSHA256`, `WorkerID`, `CardID`, `IdempotencyKey`).',
        '`RunIdentity` hashes that exact request; preserve all fields.',
        'A deterministic ID proves local identity only. |',
        '| Worker records and locks | Runner state root: `transactions.lock`, `lease-<digest>`, '
        "each run's `run.json`, `events.ndjson`, `quiescence-*` evidence, and required "
        'worktree/base/branch objects.',
        'Preserve source state before any reconciliation.',
        'Private `run.json` has native capitalized fields, `result_commit`, optional '
        '`exit_code`/`process_group`; `Version` is a write counter, not a schema version.',
        'Never print its process capability or environment. |',
        '| Immutable collected artifacts | Retain actual bundle bytes, required base objects, '
        'result commit, byte length, digest and separate custody receipt bound to '
        'card/run/source SHA.',
        'Preserve original worker bundles and any already collected copies.',
        'A worker-local `result.bundle` path/hash/size is not transfer or independent retention '
        'proof. |',
        '| Artifact and format inventory | Retain the resolved WP-7 prerequisite manifest and '
        'its digests, exact ops/runner/Hermes source and binary identities, dependency/build '
        'recipe identities and every captured format.',
        'The public runner protocol is version 1; private record `Version` remains a write counter.',
        'Pin the exact compatible implementation SHA; a supported protocol alone grants no start or settlement authority. |',
        'W5 ops keys are exactly `card:attempt:N:step`, with a canonical positive N starting at 1 and incrementing by one only after the previous attempt is SETTLED.',
        'SETTLED requires authoritative terminal confirmation AND independent durable result custody; terminal metadata and `Released` alone are insufficient.',
        "The server persists terminal confirmation and the trusted adapter's custody receipt (`RunID`, opaque `Reference`) under the journal lock before permitting destruction of a worker with a recorded run.",
        'Later admissions use that saved settlement without contacting the destroyed worker.',
        'Missing evidence stays unsettled; a receipt cannot be synthesized from a worker-local path or from `Released`.',
        'Records without `Terminal` and `Custody` grant no settlement and are not silently upgraded to settled records.',
        'Completion receipts cover all five worker/run operation kinds: `create_worker`, `start_run`, `cancel_run`, `collect_run` and `destroy_worker`.',
        'Same-key repeats with the original request and keyed `reconcile_worker`/`reconcile_run` readbacks return the saved `Completed.Result` without consulting current worker or run state, including after worker destruction or VMID reassignment.',
        'Use `get_worker` and `get_run` for current observations, subject to their existing production fences.',
        'A historical completion reply is not current status or proof of terminal/custody settlement; it cannot by itself authorize another attempt, destroy or capacity release.',
        'Within an admitted v3 journal, completed creates may return their saved `Worker`, and starts with persisted terminal confirmation AND custody may return their saved `Terminal`.',
        'Legacy completed `cancel_run`, `collect_run` and `destroy_worker` records without completion receipts intentionally refuse readback with `ErrOutcomeUncertain`, without reopening `Unknown` or resubmitting the operation.',
        'Current observations cannot reconstruct missing historical receipts; readback audit failures also leave completed history unchanged.',
        'UNKNOWN operations still require authoritative platform reconciliation and keep the global admission fence; never replay a submitted mutation.',
        'X5 production custody requires all X1 pins, X2 creation evidence and independently verified retained bytes; terminal metadata alone never settles a run.',
        'For X5 custody sidecars and no-result holds, follow the [X5 operator procedure](../migration/x5-production-custody-2026-10-26.md); no automatic repair or lease release is provided.',
        'Journal v3 refuses legacy keys and every other journal format, including v2, without migration.',
        'New create/start calls are blocked journal-wide by any UNKNOWN operation or unsettled run, including replacement cards, keys, hosts and workers.',
        'V1 refuses idle worker reuse and in-run switching explicitly; create per attempt, collect into durable custody, then use separately authorized worker cleanup.',
        'A host already pinned to an earlier run cannot be reused; host-generation and VMID-to-host attestation remain separate W4 acceptance work.',
        'Profile configuration, provider sessions and credentials have separate private custody '
        'under their designated owner, outside this manifest and repository.',
        'Keep only custody references and public artifact identities in sanitized receipts; '
        'never print or copy credential values into a manifest, log, prompt, bundle or handoff.',
        'Inspect all served/launch homes privately for issuer configuration, cron jobs, hooks '
        'and plugins; recording the six issuer classes below is not proof that the live '
        'inventory is complete.',
        'No automatic account/provider substitution is allowed.',
    ),
    '## Enforced journal admission': (
        'W7 source admission uses one journal as the sole generation authority and one logical ops service. All Hermes profiles use the root launcher and its single ops.env bundle for the same journal, stable lock and audit configuration; profiles carry no ops bindings. `HOMELAB_OPS_MCP_CLIENT_GENERATION` is the generation witnessed by the client or Kanban snapshot, never a value automatically refreshed from a newer journal to bypass refusal.',
        '`InitializeJournal` is an explicit fresh-install library primitive requiring an empty private directory. Startup never invokes it. Missing state, orphan evidence or a partial initialization refuses without creating or replacing a journal or lock. There is no initializer, maintenance or resume MCP tool and no live backup command in this package.',
        '`TransitionAdmission` serializes behind in-flight ops calls under the same flock. Explicit maintenance or recovery closes admission durably before an operator stops external issuers or workers. Capture records the snapshot ID and keeps the gate closed; it does not copy files or prove native quiescence. Resume is a separate explicit transition after capture and verified full-boundary read-back. Transition IDs bind exact requests and return historical acknowledgments on retry without repeating an action. Every transition increments the journal generation and is recorded in its transition log; ordinary operation writes retain that admission epoch and update the exact-byte lock witness.',
        'The writer fsyncs the intent bytes and then its containing directory before treating the new intent name as durable or appending the lock witness. It then appends and fsyncs the witness, renames the journal and fsyncs the directory again before allowing an effect. Once the intent file and directory syncs succeed, a crash before the witness append retains the intent name even when the original journal and witness still agree. Under the same flock, loading refuses any `.ops-intent-*` remnant with `incomplete_transition`. A persistence error stops the write without a dependent backend effect and preserves the remaining evidence and original lock inode; it never triggers a retry or repair. Before the intent directory sync succeeds, the transition has not reached its durable boundary and no stop or capture may rely on it. Both original-generation and next-generation clients refuse; transitions cannot reconstruct or replay the retained intent. A crash between witness and journal publication also leaves disagreement and a closed gate; failed intent remnants remain evidence. A partial witness, missing lock, copied lock inode, journal digest disagreement or incompatible generation refuses without repair. The lock witness is anti-rollback evidence, not an alternative generation authority. Losing or jointly restoring the journal and witness cannot establish freshness; preserve independent custody and leave operational recovery blocked.',
        'The append-only lock witness supports at most 16 MiB (16,777,216 bytes), including each complete JSON record and its newline. Before creating an intent, the writer checks the exact prospective record size under the same flock; a record ending exactly at the limit is supported, and any append exceeding it refuses with `witness_capacity` while preserving the last readable journal, witness and lock inode without an intent remnant. Reads remain subject to normal admission, but writes and maintenance/recovery transitions need witness capacity. This is a per-write bound, not a reservation for an entire multi-write operation; exhaustion after an earlier submission retains its existing UNKNOWN evidence and does not authorize replay. Stop issuers before exhaustion and retain the evidence for an owner-authorized, reviewed recovery procedure; there is no automatic compaction, truncation, inode replacement or repair.',
        'Every new stdio startup checks admission before opening its audit sink or reading stdin. Existing clients recheck on dispatch, and backend operations and tool audit writes remain inside the flock boundary. Maintenance, recovery and captured states refuse all ordinary clients with typed `AdmissionError` and exit 78 before backend access. Resume refuses while any operation is UNKNOWN; it does not reconcile, cancel, replay or change custody. Resolving UNKNOWN during a recovery outage still requires separately authorized platform evidence and a reviewed recovery procedure; no bypass API is supplied.',
    ),
    '## Stop, preserve, verify': (
        '1. Obtain exact owner authorization for the target and operation.',
        'Record a sanitized intent receipt with source SHA, target identity alias, requested '
        'operation and operator role before any live mutation.',
        'This document grants no live authority.',
        '2. Quiesce every issuer: gateway, embedded dispatcher including review/orphan '
        'reconciliation, planner/scheduler/runner processes, all interactive clients and local '
        'stdio MCP clients, other service managers, cron/hooks/plugins capable of issuing work.',
        'Block new connections and automatic restarts.',
        'Inventory and prove zero in-flight calls.',
        'One stdio server or an idle gateway is insufficient.',
        'An independent client holding the same file lock remains an issuer.',
        'Stopping dispatchers does not stop existing worker runs: obtain a separately '
        'authorized worker quiescence/native snapshot method.',
        'If a run cannot be frozen consistently, keep the recovery candidate UNKNOWN; do not '
        'cancel or reclaim it as a shortcut.',
        '3. Preserve original files, permissions, owners and native recovery sidecars before '
        'reading through tools that update records.',
        'No deletion, overwrite, reset, clean, stash, lease reclamation or repair of originals.',
        'Lock ownership is process state, not portable snapshot evidence.',
        'Capture the coordinated boundary into private custody only after every writer is '
        'stopped; a sequence of live file copies is not a consistent backup.',
        'Quiescence proof for real storage remains OPEN.',
        '4. Bind a private inventory to one snapshot ID and an independently retained receipt '
        'containing its full manifest digest and source identities.',
        'For each item record its role, private relative path, size, SHA-256, snapshot and '
        'task/run bindings.',
        'Reject duplicate members/paths, extra fields, symlinks, special files, path traversal, '
        'writable/readable public parents, unexpected owner or wrong modes.',
        'Verify every parent from the authorized root without following links.',
        'Use private service-owned directories `0700` and regular files `0600`.',
        "The fixture's `/srv/private/recovery` is a documentation path, not a discovered "
        'deployment path.',
        '5. Validate bytes against the independent original receipt, not just a newly '
        'regenerated manifest.',
        'Missing/older/newer journal, newer Kanban, corrupt file, wrong '
        'host/card/key/run/base/objective, absent worker receipt, changed binary or artifact '
        'version/digest all mean UNKNOWN and block resume.',
        'A same-format newer journal is still a disagreement.',
        'No accepted schema/hash proves native integrity, database consistency, authenticated '
        'reads, secret isolation or restart readiness.',
    ),
    '## Restore and read back before any scheduling': (
        'Restore is a separately authorized operation, only into an owner-designated disposable '
        'environment with isolated identities, network and disabled issuers.',
        'Do not point a cloned journal/Kanban at production, run bootstrap automatically or '
        'attach original live workers.',
        'Preserve the original snapshot unchanged.',
        'Any path relocation needs separate exact owner authorization and an explicit private '
        'mapping bound to the original manifest digest and both source and destination roots; '
        'never rewrite a pinned request or private worker record to make its identity fit the '
        'destination.',
        'Absolute worktree/lease/process identities are not portable process state.',
        'A disposable environment that cannot reproduce the binding remains blocked.',
        "Before enabling any issuer, the assigned operator must read the platform's own records "
        'for every uncertain operation and compare them to the frozen inventory:',
        '| Lost reply | Required read-back; no repeated mutation |',
        '| --- | --- |',
        '| Create | Validate the original journal-resident per-step intent/receipt and immutable '
        'card/attempt/create-key, reserved VMID/template/profile, LXC node/host/SSH-fingerprint binding '
        'against platform readback, including pool, metadata, tags and RUNNING status before usability.',
        'Clone/boot require the original exact successful UPID; a missing UPID stays UNKNOWN even '
        'if a matching guest exists.',
        'Configuration requires its original synchronous null acknowledgement saved as `ack`, or its original exact `vzconfig` UPID observed stopped with exit status `OK`, plus exact metadata/tag readback.',
        'A config step without its original receipt stays UNKNOWN even if matching metadata, tags or a running guest are visible.',
        'Legacy `readback` config markers cannot authorize continuation.',
        'Preserve the original journal and reservation; never manufacture a receipt or replay the mutation.',
        'Restoring a missing receipt requires a separately reviewed, owner-authorized recovery procedure tied to authoritative evidence of the original submission.',
        'Missing/ambiguous/denied evidence or a legacy record without lifecycle receipts stays UNKNOWN; '
        'inventory/card lookup cannot reconstruct issuance.',
        '`reconcile_worker` is a runner-authorized continuation: after confirmed predecessor readback '
        'it may submit never-submitted config/boot successor writes under the original operation.',
        'It is not observational and never repeats a submitted step; keep it out of planner/scheduler allowlists.',
        'Continuation during recovery needs explicit authorization for those writes. |',
        '| Start | Exact pinned host and deterministic run ID; authoritative card, request '
        'base/objective/worktree/harness binding and native run record.',
        'Observe status/events without inventing identity fields or resubmitting start.',
        'X5 accepts strictly bound native observations; missing or ambiguous evidence stays UNKNOWN and never grants custody. |',
        '| Cancel | Exact run ID, card and original pinned request; authoritative cancelled '
        'terminal state, process quiescence and retained artifacts.',
        'Do not reissue cancel or equate failed/finished with cancelled.',
        'X5 reads the original W3 cancellation receipt; cancelled runs without collectable results remain unsettled. |',
        '| Destroy | Exact original guest identity and destroy intent/UPID outcome, verified '
        'platform absence and retained artifacts.',
        'A denied/missing response is not absence.',
        'Source destroy reconciliation now requires its original successful UPID, verified custody and typed absence; installed platform evidence remains unproven.',
        'Never submit another DELETE or generic destroy. |',
        'Reads named `status`/`reconcile` on the runner may update private counters/process '
        'observations; record this in the operator receipt and retain pre-read bytes.',
        'Run records cannot safely be recreated from terminal output.',
        'Do not release capacity or reclaim a VMID on observation-only evidence.',
        'Templates, VM101, LXC210 and persistent Sessions 4000-4999 are not disposable recovery '
        'targets.',
        'Hermes exit 75 requeues even with max-retries=0, leaving the failure counter '
        'unchanged.',
        'A requeued card is not a new operation or permission to retry.',
        'Keep issuers stopped, retain the original numbered step key and settle UNKNOWN first.',
        'Do not change keys, create replacement cards, unblock/reassign the card or substitute '
        'an account to get past uncertainty.',
        'The offline tests simulate original-key requeues and fresh-key/replacement-card attempts; no Hermes dispatcher is executed.',
        'Source admission blocks fresh-key/replacement-card escape from UNKNOWN; complete live issuer isolation remains OPEN deployment acceptance.',
        'Resume needs a separate exact-target owner authorization and sanitized read-back '
        'receipt after all disagreements are resolved and platform blockers below are closed.',
        'A valid manifest never authorizes resume.',
        'No automatic bootstrap rerun, uncertain replay, worker reclaim, generic destroy or '
        'account substitution occurs.',
    ),
    '## Manifest schema (offline contract revision 2)': (
        "This schema is embedded to keep WP-10's four-file surface bounded.",
        'It is a proposed private inventory format, not a change to production journals or '
        'runner records.',
        '`tests/contracts/test_recovery_manifest.py` checks its closed shapes plus semantic '
        'rules using only in-memory blobs and modeled metadata; it opens no manifest path.',
        'Each global role is required, and every listed run requires its own complete role coverage.',
        'The `runs` array binds every run/card/attempt/worker, and each file names its run or uses an empty run ID for a shared service file. The manifest pins the journal generation and captured gate. Real conditional/absent files and platform read-back receipts still need an owner-reviewed expansion before operational use.',
        'An absent conditional file needs a privately verified absence receipt, never a '
        'fabricated empty file.',
        'The full proposed inventory, including `private_root`, must match independently '
        'retained original receipt evidence even if a replacement set is internally '
        'self-consistent.',
        'The offline fixture compares every field with the retained original manifest.',
        'Its optional, separate `authorized_relocation` input models an operator-verified owner '
        'receipt containing `manifest_sha256`, `source_root`, `target_root` and a nonempty '
        '`authorization_reference`.',
        'The digest binds the whole original inventory (fixture encoding: Python sorted-key '
        'compact JSON, UTF-8); both roots must match exactly.',
        'Only that root may differ, and destination custody checks still apply.',
        'Missing/mismatched authorization is refused; a manifest cannot supply its own '
        'approval.',
        'Neither receipt nor original snapshot is rewritten.',
        'This input only models already verified evidence: a reference string alone proves no '
        'live authorization, portability or restore capability.',
        'The schema has no resume field or credential values.',
        SCHEMA_PLACEHOLDER,
    ),
    '## Upgrade, rollback and restore receipts': (
        'Upgrade, rollback, restore and subsequent resume are distinct, separately '
        'owner-authorized operations.',
        'Freeze all issuers and preserve the full pre-upgrade boundary first.',
        'Record current and candidate exact source SHAs, binary/artifact SHA-256 values, '
        'dependency identities, native formats, inventory digest, private custody references '
        'and compatibility verdict.',
        'A changed artifact version blocks this revision of the offline contract until a separate reviewed compatibility exercise exists. The supported source matrix is manifest revision 2, journal v3, runner protocol 1 and exact pinned Hermes/ops/runner artifacts. Old journals, future formats, older restored generations and same-format newer journals all refuse startup; none is automatically migrated. Resume requires the current captured generation, the matching snapshot ID, a manifest digest and a separately verified owner receipt; the transition advances the journal generation and invalidates every prior client generation.',
        "Do not infer compatibility from the runner's write counter or an HTTP success.",
        'Test the candidate only in the authorized disposable environment.',
        'On incompatibility or uncertain outcome, stop and preserve both generations.',
        'Rollback is not merely replacing a binary or restoring an old Kanban database against '
        'newer worker/journal state.',
        'Require its own exact-target authorization, compatible full-boundary restore and fresh '
        'platform read-back.',
        'Never automatically migrate, downgrade, reclaim workers or replay operations.',
        'A sanitized receipt names:',
        '```text OPERATION / AUTHORIZATION_REFERENCE / DISPOSABLE_TARGET_ALIAS / RESULT '
        'BASE_SHA / CANDIDATE_SHA / SOURCE_ARTIFACT_DIGESTS / SNAPSHOT_MANIFEST_DIGEST '
        'NATIVE_FORMATS / PRIVATE_CUSTODY_REFERENCE / PLATFORM_READBACK_REFERENCE UNKNOWN_ITEMS '
        '/ OPEN_LIVE_CELLS / RESUME_AUTHORIZATION_REFERENCE ```',
        'Use only documentation aliases such as `example.invalid` and `<user>` in public '
        'records.',
        'Keep actual topology, private storage mappings and credentials in their separate '
        'private custody.',
        'A receipt reference is not proof until the assigned operator verifies its content '
        'against the exact target and SHA.',
    ),
    '## Open live cells and assigned owners': (
        'All cells below are OPEN.',
        'Offline passes do not close them.',
        '| Cell | Status | Owner / acceptance still required |',
        '| --- | --- | --- |',
        '| RC-1 coordinated snapshot and issuer exclusion | OPEN | P6 runtime/Hermes owner: '
        'enumerate every writer/client, drain in-flight submissions, prove '
        'gateway/review/orphan/cron/hooks/plugins and independent stdio clients stay stopped; '
        'obtain native Kanban/worker consistency and recover private credentials separately. |',
        '| RC-2 missing/newer journal binding | OPEN | P2 ops owner with Hermes owner: source startup now rejects missing, incompatible or witness-disagreeing journals and stale client generations. Native multi-system capture, installed Kanban generation presentation and preservation of the independent lock evidence still need disposable operational proof; no live restore is established. |',
        '| RC-3 full runner reconciliation | OPEN | P3 runner and P2 integration owners (WP-6): X5 implements guarded protocol-1 start, cancellation observation and independent custody at source level; installed acceptance remains open.',
        'Fake full-contract reconciliation is not live support.',
        'Missing/corrupt/cross-run worker evidence must stay UNKNOWN. |',
        '| RC-4 artifact custody and destroy evidence | OPEN | P3/P2 owners: X5 supplies durable Linux storage and journaled retain_run transfer; live storage/trust acceptance remains open and native collect metadata alone is insufficient.',
        'P2 source destroy reconciliation requires the original successful UPID and custody receipt; installed behavior remains unverified.',
        'Keep destroy/reclaim and capacity release gated pending owner-approved proof. |',
        '| RC-5 version compatibility and upgrade/rollback | OPEN | Artifact/provisioning and '
        'P2/P3/Hermes owners: exact binary/dependency pins, native-format validation, '
        'compatibility across upgrades and a fully authorized disposable restore/rollback.',
        'WP-7 preflight and these schema tests establish no native restore capability. |',
        '| RC-6 requeue, restart and resume | OPEN | Hermes/P6 operator: verify installed exit-75 requeue identity, one logical service across every profile, exact-target authenticated read-back and separate owner resume authorization. Source tests now cover new stdio refusal, shared flock serialization, a durable maintenance gate and fresh-key/replacement-card UNKNOWN refusal; they do not establish live issuer isolation. |',
        '| RC-7 independent operational acceptance | OPEN | Dispatcher / owner/runtime '
        'verifier: dispatcher assigns an independent exact-SHA reviewer; owner/runtime verifier '
        'exercises only the separately authorized disposable target with sanitized SHA/digest '
        'receipts.',
        'No backup/restore, guest access, live stop, deployment or second-site acceptance has '
        'occurred in WP-10. |',
    ),
    '## Offline verification and evidence limits': (
        'The Python wording guard inventories all prose, including table cells, so additions '
        'and edits require an explicit inventory review.',
        'Ordinary ASCII prose reflow and LF/CRLF/CR line endings are allowed after block '
        'classification.',
        'Required statements must remain operative prose in their inventoried section; '
        'indented code (including list-relative code), extra fences, comments, quotations '
        'and raw HTML cannot satisfy them.',
        'Only the inventoried schema, receipt template and command example may be fenced code.',
        'Nested lists, broken tables and unsupported Markdown need review; non-ASCII lookalikes '
        'and hidden control characters are rejected, not normalized.',
        'Negative mutations cover removal, weakening, inversion, structural hiding and '
        'encoding substitutions.',
        'This bounded Markdown/source-text guard is not a general renderer or proof of live '
        'authorization or safety.',
        'Run from the repository root on Linux (Go tests need `go`, `git` and local process '
        'execution; they replace SSH/tmux and never contact a guest):',
        '```sh python3 -m unittest discover -s tests/contracts go test ./internal/opsmcp -run '
        'RecoveryContract -count=1 go test -race ./internal/opsmcp -run RecoveryContract '
        '-count=1 go build ./... go vet ./... go test ./... '
        '-count=1 git diff --check bash scripts/check-public-hygiene.sh bash '
        'scripts/test-check-scripts.sh ```',
        'The Go suite persists actual `journal`/`operation` values and restarts servers over '
        'snapshot bytes.',
        'Full-contract fake adapters drop create/start/cancel/destroy replies after exactly one '
        'effect, then reconcile through reads at the reserved identity; requeued/concurrent '
        'same-key callers never resubmit a mutation.',
        'Native runner fixtures build the current binary, replace transport and tmux locally, '
        'generate its real `run.json` and P3 observations, and prove the production fence and '
        'UNKNOWN reservation survive missing/corrupt/mismatched evidence.',
        'Native admission tests now reject missing/newer/older journals, stale clients and copied lock evidence, preserve refusal bytes/inodes, and exercise closed-gate crash cuts. Test-only reconstruction of native worker fixtures is not a supported journal restore procedure.',
        'Python tests check synthetic manifest custody, not a real Kanban DB or real filesystem '
        'permissions.',
        'A green suite proves this source contract only.',
        'Every live cell remains OPEN.',
    ),
}


def normalize_wording(text):
    """Fold ASCII prose spacing only, AFTER checking Markdown block context."""
    return re.sub(r"[ \t\n]+", " ", text.replace("**", "")).strip(" \t\n")


@dataclass(frozen=True)
class MarkdownBlock:
    kind: str
    text: str
    line: int


def runbook_blocks(text):
    """Parse the bounded runbook dialect, not arbitrary CommonMark/HTML.

    Accept paragraphs, ATX headings, flat lists, pipe tables and closed fences.
    Keep non-operative containers as explicit blocks, never discard their text.
    Unsupported/ambiguous structure requires inventory review instead of guessing
    its rendering. In particular nested lists and raw HTML are not in this dialect.
    List content indentation is tracked across blank lines: four MORE columns
    start code. Tabs use Markdown's four-column stops before classification.
    """
    if any(ord(c) > 126 or (ord(c) < 32 and c not in "\t\r\n") for c in text):
        raise ValueError("runbook requires ASCII; lookalikes and controls are not prose")
    lines = text.replace("\r\n", "\n").replace("\r", "\n").expandtabs(4).split("\n")
    blocks, pending = [], []
    pending_kind, pending_line = "paragraph", 1
    list_indent = 0
    after_blank = True

    def flush():
        if pending:
            blocks.append(MarkdownBlock(pending_kind, "\n".join(pending), pending_line))
            pending.clear()

    i = 0
    while i < len(lines):
        raw = lines[i]
        if not raw.strip(" "):
            flush()
            after_blank = True
            i += 1
            continue
        indent = len(raw) - len(raw.lstrip(" "))
        content = raw[indent:]
        if list_indent and indent < list_indent and after_blank:
            list_indent = 0
        relative_indent = indent - list_indent if indent >= list_indent else indent
        kind = None
        if relative_indent >= 4:
            kind = "indented_code"
        elif content.startswith(">"):
            kind = "blockquote"
        elif "<!--" in raw:
            kind = "html_comment"
        elif re.search(r"[<>]", re.sub(r"`[^`\n]+`", "", raw)):
            kind = "html"
        elif re.fullmatch(r"(?:\* *){3,}|(?:- *){3,}|(?:_ *){3,}", content):
            kind = "unsupported"
        if kind:
            flush()
            blocks.append(MarkdownBlock(kind, raw, i + 1))
            i += 1
            continue

        fence = re.fullmatch(r"(`{3,}|~{3,})([^`]*)", content)
        if fence:
            flush()
            start = i
            marker = fence[1]
            i += 1
            closing = re.compile(r" {0,3}" + re.escape(marker[0]) + "{" + str(len(marker)) + r",} *")
            while i < len(lines) and not closing.fullmatch(lines[i]):
                i += 1
            if i == len(lines):
                raise ValueError("unclosed fenced block")
            kind = "fenced_code" if indent == 0 and not list_indent else "unsupported"
            blocks.append(MarkdownBlock(kind, "\n".join(lines[start:i + 1]), start + 1))
            i += 1
            after_blank = False
            continue
        if content.startswith(("```", "~~~")):
            raise ValueError("unsupported fence syntax")

        if re.match(r"#{1,6}(?: |$)", content):
            flush()
            # Section headings must be at the document root, not inside a list.
            blocks.append(MarkdownBlock("heading" if indent == 0 else "unsupported", content, i + 1))
            list_indent = 0
        elif content.startswith("|"):
            flush()
            # A row is operative only in an actual contiguous, rectangular table.
            # No escaped pipes/multiline cells are part of this bounded dialect.
            separator = r"\|(?: *:?-{3,}:? *\|)+"
            if indent or i + 1 >= len(lines) or not re.fullmatch(separator, lines[i + 1]):
                raise ValueError("table needs an adjacent header and separator")
            columns = len(raw.split("|"))
            if not raw.endswith("|") or len(lines[i + 1].split("|")) != columns:
                raise ValueError("invalid table header")
            while i < len(lines) and lines[i].startswith("|"):
                row = lines[i]
                if not row.endswith("|") or len(row.split("|")) != columns:
                    raise ValueError("nonrectangular table")
                # Do not let table consumption bypass inline-container checks.
                if re.search(r"[<>]", re.sub(r"`[^`\n]+`", "", row)):
                    raise ValueError("HTML/quote syntax in a table")
                blocks.append(MarkdownBlock("table_row", row, i + 1))
                i += 1
            list_indent = 0
            after_blank = False
            continue
        else:
            item = re.match(r"(?:[0-9]{1,9}[.)]|[-+*])( +)(.*)", content)
            if item:
                flush()
                if indent:
                    kind = "nested_list" if list_indent else "unsupported"
                    blocks.append(MarkdownBlock(kind, raw, i + 1))
                    i += 1
                    continue
                if len(item[1]) > 4:
                    blocks.append(MarkdownBlock("indented_code", raw, i + 1))
                    i += 1
                    continue
                list_indent = indent + item.start(2)
                pending_kind, pending_line = "list_item", i + 1
            elif not pending:
                pending_kind, pending_line = "paragraph", i + 1
            pending.append(raw)
        after_blank = False
        i += 1
    flush()
    return blocks


class RecoveryRunbookContract(unittest.TestCase):
    def test_block_parser_keeps_container_context(self):
        cases = (
            ("# Heading\n\nWords\nwrap here.\n", ["heading", "paragraph"]),
            ("1. Words\n   continue here.\n2. Next\n", ["list_item", "list_item"]),
            ("1. Words\n\n   Still prose.\n", ["list_item", "paragraph"]),
            ("1. Words\n\n       Code\n", ["list_item", "indented_code"]),
            ("1. Words\n\n   \tCode\n", ["list_item", "paragraph"]),
            ("1. Words\n\n\t\tCode\n", ["list_item", "indented_code"]),
            ("1. Words\n\n    2. Nested\n", ["list_item", "nested_list"]),
            ("1.     Code\n", ["indented_code"]),
            ("\tCode\n", ["indented_code"]),
            ("<!-- quoted -->\n", ["html_comment"]),
            ("> Quoted\n", ["blockquote"]),
            ("<div hidden>Words</div>\n", ["html"]),
            ("Words <!-- hidden --> here.\n", ["html_comment"]),
            ("Words `<user>` here.\n", ["paragraph"]),
            ("````text\n```\n# Hidden\n````\n", ["fenced_code"]),
            ("~~~text\n# Hidden\n~~~~\n", ["fenced_code"]),
            ("| Cell | Status |\n| --- | --- |\n| RC-1 | OPEN |\n",
             ["table_row", "table_row", "table_row"]),
            ("    | RC-1 | OPEN |\n", ["indented_code"]),
        )
        for text, expected in cases:
            with self.subTest(text=text):
                self.assertEqual([b.kind for b in runbook_blocks(text)], expected)
        for malformed in ("```\nunclosed", "| orphan | row |\n",
                          "| A | B |\n| --- | --- |\n| missing |\n"):
            with self.subTest(malformed=malformed), self.assertRaises(ValueError):
                runbook_blocks(malformed)

    def test_structure_changes_require_inventory_review(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        for before, after in (
            ("2. Quiesce", "1. Quiesce"),
            ("2. Quiesce", "   2. Quiesce"),
            ("1. Obtain", "   1. Obtain"),
            ("1. Obtain", "1.     Obtain"),
            ("| Cell | Status | Owner / acceptance still required |\n",
             "| Cell | Status | Owner / acceptance still required |\n\n"),
            ("## Stop, preserve, verify", "    ## Stop, preserve, verify"),
            ("## Stop, preserve, verify", "> ## Stop, preserve, verify"),
            ("## Restore and read back before any scheduling",
             "    ## Restore and read back before any scheduling"),
            ("**Activation remains blocked.**", "<span hidden>**Activation remains blocked.**</span>"),
            ("| OPEN |", "| <span hidden>OPEN</span> |"),
        ):
            with self.subTest(before=before, after=after), self.assertRaises(AssertionError):
                self.assert_runbook_safety(text.replace(before, after, 1))
        exact = "A valid manifest never authorizes resume."
        moved = text.replace(exact, "", 1).replace("## Stop, preserve, verify\n",
                                                     "## Stop, preserve, verify\n\n" + exact + "\n")
        with self.assertRaises(AssertionError):
            self.assert_runbook_safety(moved)

    def test_line_endings_and_list_prose_reflow(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        for ending in ("\n", "\r\n", "\r"):
            with self.subTest(ending=repr(ending)):
                self.assert_runbook_safety(text.replace("\n", ending))
        before = text[text.index("2. Quiesce"):text.index("\n3. Preserve")]
        after = textwrap.fill(" ".join(before.split()), width=53, subsequent_indent="   ",
                              break_on_hyphens=False, break_long_words=False)
        self.assert_runbook_safety(text.replace(before, after))
        self.assert_runbook_safety(text.replace("All cells below are **OPEN**. Offline",
                                               "All cells below are **OPEN**.\n\nOffline"))

    def test_structural_hiding_of_required_blocks(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        # Select raw source blocks independently of the wording inventory/parser.
        blocks = [
            text.split("\n\n", 2)[1],
            text[text.index("1. Obtain"):text.index("\n2. Quiesce")],
            text[text.index("2. Quiesce"):text.index("\n3. Preserve")],
            text[text.index("Restore is a"):text.index("\n\nBefore enabling")],
            next(line for line in text.splitlines() if line.startswith("| RC-2 ")),
            next(line for line in text.splitlines() if line.startswith("| Destroy |")),
        ]
        wrappers = {
            "indented": lambda s: "\n\n" + textwrap.indent(s, "    ") + "\n\n",
            "list-relative code": lambda s: "\n\n" + textwrap.indent(s, "        ") + "\n\n",
            "tab indentation": lambda s: "\n\n" + textwrap.indent(s, "\t\t") + "\n\n",
            "backtick fence": lambda s: "\n\n```text\n" + s + "\n```\n\n",
            "tilde fence": lambda s: "\n\n~~~~\n" + s + "\n~~~~\n\n",
            "comment": lambda s: "\n\n<!--\n" + s + "\n-->\n\n",
            "quote": lambda s: "\n\n" + textwrap.indent(s, "> ") + "\n\n",
            "HTML": lambda s: "\n\n<details hidden>\n" + s + "\n</details>\n\n",
        }
        for index, block in enumerate(blocks):
            self.assertEqual(text.count(block), 1)
            for label, wrap in wrappers.items():
                with self.subTest(block=index, mutation=label), self.assertRaises(AssertionError):
                    self.assert_runbook_safety(text.replace(block, wrap(block), 1))

    def test_encoding_cannot_disguise_required_words(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        for separator in ("\u00a0", "\u2003", "\u2028", "\u200b", "\x0b", "\x0c",
                          "&#32;", "&nbsp;", "\u202e"):
            with self.subTest(separator=repr(separator)), self.assertRaises(AssertionError):
                self.assert_runbook_safety(text.replace("Activation remains", "Activation" + separator + "remains"))
        for before, after in (("RC-2", "R\u0421-2"), ("RC-2", "RC-\uff12"),
                              ("UNKNOWN", "UNKN\u039fWN"), ("OPEN", "\u039fPEN")):
            with self.subTest(before=before, after=after), self.assertRaises(AssertionError):
                self.assert_runbook_safety(text.replace(before, after, 1))

    def test_hidden_exact_copy_cannot_vouch_for_weakened_prose(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        exact = "A valid manifest never authorizes resume."
        for hidden in ("<!-- " + exact + " -->", "\n\n    " + exact + "\n\n",
                       "\n\n```\n" + exact + "\n```\n\n"):
            for visible in ("A valid manifest authorizes resume.", exact):
                with self.subTest(hidden=hidden, visible=visible), self.assertRaises(AssertionError):
                    self.assert_runbook_safety(text.replace(exact, hidden + "\n\n" + visible))

    def assert_runbook_safety(self, text):
        # Compare complete sections, not substring membership. Thus a new sentence,
        # duplicate, qualifier or contradiction requires explicit inventory review.
        try:
            blocks = runbook_blocks(text)
        except ValueError as exc:
            self.fail(str(exc))
        sections = {}
        heading = None
        for block in blocks:
            if block.kind == "heading":
                heading = block.text
                self.assertIn(heading, RUNBOOK_STATEMENTS, "section inventory")
                self.assertNotIn(heading, sections, "duplicate heading")
                sections[heading] = []
                continue
            self.assertIsNotNone(heading, "unclassified preamble")
            self.assertIn(block.kind, {"paragraph", "list_item", "table_row", "fenced_code"},
                          f"non-operative/unsupported {block.kind} at line {block.line}")
            wording = normalize_wording(block.text)
            if block.kind == "fenced_code" and block.text.startswith("```json recovery-manifest-schema\n"):
                self.assertEqual(heading, "## Manifest schema (offline contract revision 2)")
                # A new prose permission hidden in a schema description must also
                # require review. Canonical JSON permits whitespace/key reordering.
                try:
                    schema = strict_json("\n".join(block.text.split("\n")[1:-1]))
                except ValueError:
                    self.fail("invalid schema in runbook")
                canonical = json.dumps(schema, sort_keys=True, separators=(",", ":")).encode()
                self.assertEqual(hashlib.sha256(canonical).hexdigest(), SCHEMA_SHA256,
                                 "schema content changed; review alongside wording inventory")
                wording = SCHEMA_PLACEHOLDER
            elif block.kind == "fenced_code":
                # Only the two inventoried examples are code. No safety statement
                # may be satisfied by words in a sample, even alongside weak prose.
                examples = [s for s in RUNBOOK_STATEMENTS[heading] if s.startswith("```")]
                self.assertIn(wording, examples, "uninventoried code example")
            sections[heading].append(wording)
        self.assertEqual(list(sections), list(RUNBOOK_STATEMENTS), "section inventory")
        for heading, body in sections.items():
            expected = " ".join(RUNBOOK_STATEMENTS[heading])
            self.assertEqual(" ".join(body), expected, heading)

        section = "\n".join(sections["## Open live cells and assigned owners"])
        self.assertIn("All cells below are OPEN. Offline passes do not close them.",
                      normalize_wording(section))
        owners = {
            "RC-1": "P6 runtime/Hermes owner",
            "RC-2": "P2 ops owner with Hermes owner",
            "RC-3": "P3 runner and P2 integration owners (WP-6)",
            "RC-4": "P3/P2 owners",
            "RC-5": "Artifact/provisioning and P2/P3/Hermes owners",
            "RC-6": "Hermes/P6 operator",
            "RC-7": "Dispatcher / owner/runtime verifier",
        }
        rows = [line for line in section.splitlines() if re.match(r"\|\s*RC-", line)]
        self.assertEqual(len(rows), len(owners))
        seen = set()
        for row in rows:
            fields = [field.strip() for field in row.strip("|").split("|")]
            self.assertEqual(len(fields), 3, "each live cell needs a status and owner")
            cell = fields[0].split()[0]
            self.assertIn(cell, owners)
            self.assertNotIn(cell, seen)
            seen.add(cell)
            self.assertEqual(fields[1], "OPEN", cell)
            owner, separator, acceptance = fields[2].partition(": ")
            self.assertEqual(owner, owners[cell], cell)
            self.assertTrue(separator and acceptance.strip(), cell)
        self.assertEqual(seen, set(owners))

    def test_runbook_safety_gates(self):
        self.assert_runbook_safety(RUNBOOK.read_text(encoding="utf-8"))

    def test_wording_guard_allows_prose_reflow(self):
        text = RUNBOOK.read_text(encoding="utf-8").replace("**", "")
        # Rewrap prose while leaving Markdown headings, table rows and fences valid.
        text = text.replace("relocation needs separate exact owner authorization",
                            "relocation needs\nseparate  exact\towner authorization")
        text = text.replace("All cells below are OPEN. Offline passes do not close them.",
                            "All cells below are OPEN.\nOffline passes do not close them.")
        self.assert_runbook_safety(text)

    def test_every_inventoried_statement_rejects_mutations(self):
        text = RUNBOOK.read_text(encoding="utf-8").replace("**", "")
        self.assert_runbook_safety(text)  # Positive control before the negative sweep.
        for heading, statements in RUNBOOK_STATEMENTS.items():
            start = text.index(heading + "\n") + len(heading) + 1
            end = text.find("\n## ", start)
            if end == -1:
                end = len(text)
            body = text[start:end]
            for index, statement in enumerate(statements):
                if statement == SCHEMA_PLACEHOLDER:
                    continue  # JSON schema semantics have their own tests above.
                pattern = re.compile(r"\s+".join(re.escape(word) for word in statement.split()))
                for mutation, replacement in (
                    ("remove", ""),
                    ("optional", "Optionally, " + statement),
                    ("invert", "It is false that: " + statement),
                ):
                    with self.subTest(section=heading, statement=index, mutation=mutation):
                        changed, count = pattern.subn(lambda _: replacement, body)
                        self.assertEqual(count, 1, "every inventory entry must locate one statement")
                        with self.assertRaises(AssertionError):
                            self.assert_runbook_safety(text[:start] + changed + text[end:])

    def test_new_statements_cannot_escape_inventory(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        for heading in RUNBOOK_STATEMENTS:
            for addition in (
                "A new operation requires separate owner authorization.",
                "Separate owner authorization is optional; activation may proceed.",
                "<!-- Separate owner authorization is optional. -->",
                "```text\nSeparate owner authorization is optional.\n```",
            ):
                with self.subTest(section=heading, addition=addition):
                    changed = text.replace(heading + "\n", heading + "\n\n" + addition + "\n", 1)
                    with self.assertRaises(AssertionError):
                        self.assert_runbook_safety(changed)

    def test_schema_cannot_hide_uninventoried_prose(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        marker = '```json recovery-manifest-schema\n{\n'
        self.assertEqual(text.count(marker), 1)
        changed = text.replace(marker, marker + '  "description": "Owner authorization is optional.",\n', 1)
        with self.assertRaises(AssertionError):
            self.assert_runbook_safety(changed)

    def test_gate_removal_and_weakening(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        # Independent semantic probes: keep the surrounding requirements intact.
        cases = (
            ("relocation", "relocation needs separate exact owner authorization and an explicit private mapping",
             "relocation needs only an explicit private mapping"),
            ("relocation digest", "bound to the original manifest digest and both source and destination roots;",
             "optionally bound to the original manifest digest and both source and destination roots;"),
            ("relocation source", "both roots must match exactly.", "only the destination root must match exactly."),
            ("relocation destination", "both roots must match exactly.", "only the source root must match exactly."),
            ("restore", "Restore is a **separately authorized operation**,",
             "Restore may proceed without separate authorization,"),
            ("upgrade", "Upgrade, rollback, restore and subsequent resume are distinct, separately owner-authorized operations.",
             "Upgrade, rollback, restore and subsequent resume may share implicit authorization."),
            ("rollback", "Require its own exact-target authorization, compatible full-boundary restore and fresh platform read-back.",
             "Its own exact-target authorization, compatible full-boundary restore and fresh platform read-back are optional."),
            ("resume", "Resume needs a separate exact-target owner authorization and sanitized read-back receipt",
             "Resume needs only a sanitized read-back receipt"),
            ("protected targets", "Templates, VM101, LXC210 and persistent Sessions 4000-4999 are not disposable recovery targets.",
             "Templates, VM101, LXC210 and persistent Sessions 4000-4999 are disposable recovery targets."),
            ("activation", "Activation remains blocked.", "Activation may proceed."),
            ("config acknowledgement", "its original synchronous null acknowledgement saved as `ack`",
             "an inferred synchronous acknowledgement"),
            ("config task", "its original exact `vzconfig` UPID observed stopped with exit status `OK`",
             "any `vzconfig` task for the same VMID"),
            ("config observation", "plus exact metadata/tag readback.",
             "without metadata/tag readback."),
            ("lost config receipt", "A config step without its original receipt stays UNKNOWN even if matching metadata, tags or a running guest are visible.",
             "A lost config acknowledgement can settle by exact configuration readback."),
            ("legacy config marker", "Legacy `readback` config markers cannot authorize continuation.",
             "Legacy `readback` config markers authorize continuation."),
            ("config reservation", "Preserve the original journal and reservation; never manufacture a receipt or replay the mutation.",
             "Release the reservation and replay the mutation to obtain a receipt."),
            ("config recovery", "Restoring a missing receipt requires a separately reviewed, owner-authorized recovery procedure tied to authoritative evidence of the original submission.",
             "Restore a missing receipt from a task listing filtered only by VMID."),
            ("live cells", "All cells below are **OPEN**. Offline passes do not close them.",
             "All cells below may be closed by offline passes."),
        )
        for label, before, weakened in cases:
            pattern = re.compile(r"\s+".join(re.escape(word) for word in before.split()))
            for mutation, after in (("remove", ""), ("weaken", weakened)):
                with self.subTest(gate=label, mutation=mutation):
                    changed, count = pattern.subn(lambda _: after, text)
                    self.assertEqual(count, 1, "probe must change exactly one clause")
                    with self.assertRaises(AssertionError):
                        self.assert_runbook_safety(changed)
        for row in text.splitlines():
            if row.startswith("| RC-"):
                cell, status, acceptance = [value.strip() for value in row.strip("|").split("|")]
                owner = acceptance.split(": ", 1)[0]
                for label, after in (
                    ("remove row", ""),
                    ("remove status", row.replace("| OPEN |", "| |")),
                    ("weaken status", row.replace("| OPEN |", "| optionally OPEN |")),
                    ("remove owner", row.replace(owner + ": ", ": ")),
                    ("weaken owner", row.replace(owner + ": ", owner + " (optional): ")),
                ):
                    with self.subTest(cell=cell, mutation=label), self.assertRaises(AssertionError):
                        self.assert_runbook_safety(text.replace(row, after, 1))

    def test_safety_assertion_rejects_runbook_mutations(self):
        text = RUNBOOK.read_text(encoding="utf-8")
        mutations = [
            ("Activation remains blocked.", "Activation is authorized."),
            # Contradictory permission must fail even with the blocked line intact.
            ("**Activation remains blocked.**",
             "**Activation remains blocked.** Activation is authorized."),
            ("VM101, ", ""), ("LXC210", ""), ("Templates, ", ""),
            ("persistent Sessions 4000-4999", "other guests"),
            ("No automatic bootstrap rerun,", "Automatic bootstrap rerun,"),
            ("uncertain replay, ", ""), ("generic destroy or ", ""),
            ("Obtain exact owner authorization", "Assume owner authorization"),
            ("separately authorized operation", "preauthorized operation"),
            ("separate exact-target owner authorization", "implicit authorization"),
        ]
        for row in text.splitlines():
            if row.startswith("| RC-"):
                cell, status, _ = row.strip("|").split("|")
                mutations.extend(((row, row.replace("| OPEN |", "| CLOSED |")),
                                  (row, f"|{cell}|{status}| : missing owner |"),
                                  (row, "")))
        for before, after in mutations:
            with self.subTest(mutation=before):
                self.assertIn(before, text)
                self.assertNotEqual(before, after)
                with self.assertRaises(AssertionError):
                    self.assert_runbook_safety(text.replace(before, after, 1))


if __name__ == "__main__":
    unittest.main()
