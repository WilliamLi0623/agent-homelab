"""Offline specification tests, not a backup/restore/resume implementation.

Only the runbook is read. Blob inventories and filesystem metadata are synthetic;
no path from a manifest is opened. Native record compatibility is tested in Go.
"""
import copy
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import unittest

RUNBOOK = Path(__file__).resolve().parents[2] / "docs/runbooks/noncontroller-recovery.md"
ROLES = {
    "kanban", "ops-journal", "ops-lock", "ops-audit", "pinned-run",
    "worker-record", "worker-lock", "worker-lease", "worker-events",
    "worker-proof", "artifact", "prerequisite-manifest",
}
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
    for key in ("snapshot_id", "source_sha", "versions", "identity"):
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
    for f in m["files"]:
        p = f["path"]
        if not canonical_path(p) or f["snapshot_id"] != m["snapshot_id"] or f["run_id"] != m["identity"]["run_id"]:
            raise ValueError("file identity/path")
        if len(blobs[p]) != f["size"] or hashlib.sha256(blobs[p]).hexdigest() != f["sha256"]:
            raise ValueError("content disagreement")
        # Reject symlinks/special files/world-readable parents in the modeled tree.
        for parent in [PurePosixPath("."), *list(PurePosixPath(p).parents)[:-1]]:
            if metadata.get(str(parent)) != ("directory", "0700", "service-account"):
                raise ValueError("private parent")
        if metadata.get(p) != ("file", "0600", "service-account"):
            raise ValueError("private file")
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
            "manifest_revision": 1, "snapshot_id": "synthetic-1", "source_sha": "a" * 40,
            "private_root": "/srv/private/recovery", "directory_mode": "0700", "file_mode": "0600",
            "versions": {"journal": 1, "hermes_sha": "b" * 40, "ops_sha": "a" * 40,
                         "runner_sha": "a" * 40, "runner_public": "unversioned", "worker_record": "private-write-counter"},
            "identity": {"card_id": "c1", "idempotency_key": "c1:start", "run_id": "r-" + "c" * 48,
                         "vmid": 3000, "host": "example.invalid", "harness": "codex",
                         "repo": "/work/example", "base_ref": "d" * 40, "objective_file": "objective.md"},
            "issuers": [{"name": n, "stopped": True} for n in sorted(ISSUERS)],
            "files": [{"role": p.split("/")[0], "path": p, "size": len(b),
                       "sha256": hashlib.sha256(b).hexdigest(), "snapshot_id": "synthetic-1",
                       "run_id": "r-" + "c" * 48} for p, b in self.blobs.items()],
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
        for section in ("versions", "identity"):
            for field, original in self.manifest[section].copy().items():
                with self.subTest(section=section, field=field), self.assertRaises(ValueError):
                    if type(original) is int:
                        changed = 3001 if field == "vmid" else 2
                    elif re.fullmatch(r"[a-f0-9]{40}", original):
                        changed = "e" * 40
                    elif field == "run_id":
                        changed = "r-" + "e" * 48
                    else:
                        changed = original + "-other"
                    self.manifest[section][field] = changed
                    self.validate()
                self.manifest[section][field] = original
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
        for value in (True, 2, "1"):
            self.manifest["manifest_revision"] = value
            with self.assertRaises(ValueError):
                self.validate()
        self.manifest["manifest_revision"] = 1
        self.manifest["credential_value"] = ""
        with self.assertRaises(ValueError):
            self.validate()
        with self.assertRaises(ValueError):
            strict_json('{"manifest_revision":1,"manifest_revision":1}')

    def test_nested_schema_inventory_and_missing_metadata(self):
        for obj in (self.manifest["identity"], self.manifest["versions"],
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


class RecoveryRunbookContract(unittest.TestCase):
    def assert_runbook_safety(self, text):
        # Deliberately pin bounded safety statements, not the entire document.
        # This is a source wording guard, not a natural-language authority engine.
        self.assertIn("**Activation remains blocked.**", text)
        plain = " ".join(text.replace("**", "").split())
        self.assertEqual(re.findall(r"\bactivation\b[^.!?]*[.!?]?", plain, re.I),
                         ["Activation remains blocked."])
        restrictions = {
            "Stop, preserve, verify": (
                "Obtain exact owner authorization for the target and operation.",
                "This document grants no live authority.",
            ),
            "Restore and read back before any scheduling": (
                "Restore is a separately authorized operation, only into an owner-designated "
                "disposable environment with isolated identities, network and disabled issuers.",
                "Templates, VM101, LXC210 and persistent Sessions 4000-4999 "
                "are not disposable recovery targets.",
                "Resume needs a separate exact-target owner authorization and sanitized read-back "
                "receipt after all disagreements are resolved and platform blockers below are closed.",
                "A valid manifest never authorizes resume.",
                "No automatic bootstrap rerun, uncertain replay, worker reclaim, generic destroy "
                "or account substitution occurs.",
            ),
            "Upgrade, rollback and restore receipts": (
                "Upgrade, rollback, restore and subsequent resume are distinct, separately "
                "owner-authorized operations.",
            ),
        }
        for heading, statements in restrictions.items():
            marker = "## " + heading + "\n"
            self.assertEqual(text.count(marker), 1, heading)
            section = text.split(marker, 1)[1].split("\n## ", 1)[0]
            section = " ".join(section.replace("**", "").split())
            for statement in statements:
                self.assertIn(statement, section)

        marker = "## Open live cells and assigned owners\n"
        self.assertEqual(text.count(marker), 1)
        section = text.split(marker, 1)[1].split("\n## ", 1)[0]
        self.assertIn("All cells below are **OPEN**. Offline passes do not close them.", section)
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
