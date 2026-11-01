"""W10B receipt fidelity and offline refusal; artifact bytes are synthetic only."""
import copy
import hashlib
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from test_preflight import preflight, ROOT, FIXTURES


MANIFEST = ROOT / "artifacts/manifest.hermes-v0.22.4.json"
SIZES = ROOT / "artifacts/hermes-v0.22.4.sizes.json"
DOC = ROOT / "docs/provisioning/hermes-artifacts.md"
# Transcribed from the supplied SHA256SUMS.txt and sizes.txt, not measured here.
RECORDED = {
    "hermes-agent-v0.22.4.bundle": (
        "ffc56b6fafb7d0f28e8abfe7be1f2e2405c9b875ddc74f210a186e7da2f87879", 1123906027),
    "hermes-tools-v0.22.4-linux-amd64.tar.gz": (
        "9dc9c7c0c7b8397ad818c510153129adc321b258a4110ca7388621d24d32ebe0", 387907782),
    "hermes-cache-v0.22.4-linux-amd64.tar.gz": (
        "9817012b144ab43e99d6682aeff4c0e9a0964cb2afd43ee836320b234bf97040", 102948788),
    "uv.lock": (
        "97367c6bf21aa3711bae5aa0d0662d9a68585a03a2a9d11cd9b17393435c4f91", 1216306),
    "package-lock.json": (
        "df1b7642914e63e11c87cd22a7e48e6d99d84bff5642e07bf8bb9b08e86dc803", 725770),
    "pm-lock.json": (
        "172dbe11404b0305e81c2cea4597cb8d680e642ea7f0591a79d7a305af5a0661", 33804),
    "LICENSE.hermes": (
        "821556e6336796450ab852d375117b48a4887e71d255794fd6318d99982a5ab6", 1070),
    "build.log": (
        "f8d7069a2b55f54a354e3be0abd5c7c5238d0822274bb96fdfe16a9cc9e369da", 71),
}


class HermesArtifactTests(unittest.TestCase):
    def manifest(self):
        return json.loads(MANIFEST.read_text())

    def test_manifest_matches_closed_schema_and_blocks_without_artifacts(self):
        manifest = self.manifest()
        diagnostics = []
        preflight._validate(manifest, preflight.SCHEMA, "", diagnostics)
        self.assertEqual(diagnostics, [])
        with tempfile.TemporaryDirectory() as tmp:
            result = preflight.evaluate(manifest, tmp)
        self.assertEqual(result["status"], "blocked", result)
        categories = {d["category"] for d in result["diagnostics"]}
        self.assertIn("hermes_environment_unresolved", categories)
        self.assertIn("hermes_launcher_unresolved", categories)
        self.assertTrue(all(p["status"] == "unresolved" for p in result["plan"]))
        self.assertIn("homelab-ops-launch", [p["consumer"] for p in result["plan"]])

    def test_exact_recorded_digests_and_positive_sizes(self):
        records = [a for a in self.manifest()["artifacts"] if a["file"] is not None]
        self.assertEqual(len(records), len(RECORDED))
        self.assertEqual({a["file"]: a["sha256"] for a in records},
                         {name: pair[0] for name, pair in RECORDED.items()})
        sizes = json.loads(SIZES.read_text())
        self.assertEqual(sizes, {name: pair[1] for name, pair in RECORDED.items()})
        for record in records:
            self.assertRegex(record["sha256"], r"^[a-f0-9]{64}$")
            self.assertIs(type(sizes[record["file"]]), int)
            self.assertGreater(sizes[record["file"]], 0)
            self.assertEqual(record["status"], "unresolved")
            for field in ("revision", "build_recipe", "provenance"):
                self.assertIsNone(record[field])

    def test_environment_reaches_every_record_and_launcher_has_no_invented_bytes(self):
        artifacts = self.manifest()["artifacts"]
        by_id = {a["id"]: a for a in artifacts}
        environment = next(a for a in artifacts if a["consumer"] == "hermes-environment")
        self.assertEqual(environment["file"], "hermes-tools-v0.22.4-linux-amd64.tar.gz")
        self.assertEqual(environment["version"], "0.22.4")
        reached = set()
        todo = [environment["id"]]
        while todo:
            identity = todo.pop()
            if identity in reached:
                continue
            reached.add(identity)
            todo.extend(by_id[identity]["requires"])
        self.assertEqual({by_id[i]["file"] for i in reached}, set(RECORDED))
        launcher = next(a for a in artifacts if a["consumer"] == "hermes-launcher")
        self.assertEqual(launcher["status"], "unresolved")
        self.assertEqual(launcher["requires"], [environment["id"]])
        for field in ("version", "revision", "file", "sha256", "build_recipe", "provenance"):
            self.assertIsNone(launcher[field])

    def test_status_flip_cannot_turn_incomplete_receipts_into_verified_artifacts(self):
        manifest = self.manifest()
        for record in manifest["artifacts"]:
            record["status"] = "resolved"
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(
                preflight, "_verify_file", side_effect=AssertionError("incomplete receipt read")):
            result = preflight.evaluate(manifest, tmp)
        self.assertEqual(result["status"], "blocked")
        self.assertTrue(all(p["status"] == "unresolved" for p in result["plan"]))

    def test_example_stays_synthetic_and_unresolved(self):
        example = json.loads((ROOT / "artifacts/manifest.example.json").read_text())
        self.assertEqual(len(example["artifacts"]), 7)
        self.assertIn("homelab-ops-launch", [a["consumer"] for a in example["artifacts"]])
        for record in example["artifacts"]:
            self.assertEqual(record["status"], "unresolved")
            self.assertIsNone(record["file"])
            self.assertIsNone(record["sha256"])

    def test_preflight_blocks_each_changed_record_and_its_consumers(self):
        # Complete metadata exists ONLY in this synthetic copy. Exercise the
        # shipped graph with a ready control, so an unresolved launcher cannot
        # conceal a failure to hash the environment or its dependencies.
        manifest = json.loads((FIXTURES / "site-a.json").read_text())
        fixture = copy.deepcopy(manifest["artifacts"][0])
        hermes = [a for a in self.manifest()["artifacts"] if a["file"] is not None]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "artifacts"
            shutil.copytree(FIXTURES / "artifacts-a", root)
            for record in hermes:
                payload = ("synthetic receipt fixture " + record["id"]).encode()
                (root / record["file"]).write_bytes(payload)
                record.update(status="resolved", version=fixture["version"],
                              revision=fixture["revision"],
                              build_recipe=fixture["build_recipe"],
                              provenance=fixture["provenance"],
                              sha256=hashlib.sha256(payload).hexdigest())
            manifest["artifacts"][0] = hermes[0]
            manifest["artifacts"].extend(hermes[1:])
            self.assertEqual(preflight.evaluate(manifest, root)["status"], "ready")
            for record in hermes:
                path = root / record["file"]
                original = path.read_bytes()
                for payload in (bytes([original[0] ^ 1]) + original[1:],
                                original[:-1], original + b"x"):
                    with self.subTest(file=record["file"], size=len(payload)):
                        path.write_bytes(payload)
                        result = preflight.evaluate(manifest, root)
                        self.assertEqual(result["status"], "blocked")
                        location = "/artifacts/" + str(manifest["artifacts"].index(record))
                        self.assertIn({"location": location, "category": "digest_mismatch"},
                                      result["diagnostics"])
                        for entry in result["plan"]:
                            if entry["consumer"] in ("hermes-environment", "hermes-launcher"):
                                self.assertEqual(entry["status"], "blocked")
                path.write_bytes(original)
            self.assertEqual(preflight.evaluate(manifest, root)["status"], "ready")

    def test_documented_hash_check_with_synthetic_bytes(self):
        script = DOC.read_text().split("<<'PY'\n", 1)[1].split("\nPY\n", 1)[0]
        manifest = self.manifest()
        sizes = {}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for record in manifest["artifacts"]:
                if record["file"] is not None:
                    payload = ("synthetic " + record["id"]).encode()
                    (root / record["file"]).write_bytes(payload)
                    record["sha256"] = hashlib.sha256(payload).hexdigest()
                    sizes[record["file"]] = len(payload)
            local_manifest, local_sizes = root / "manifest.json", root / "sizes.json"
            local_manifest.write_text(json.dumps(manifest))
            local_sizes.write_text(json.dumps(sizes))
            def check():
                return subprocess.run([sys.executable, "-", str(root), str(local_manifest),
                                       str(local_sizes)], input=script, text=True,
                                      capture_output=True, cwd=ROOT, timeout=20)
            self.assertEqual(check().returncode, 0)
            path = root / "hermes-tools-v0.22.4-linux-amd64.tar.gz"
            original = path.read_bytes()
            for payload in (bytes([original[0] ^ 1]) + original[1:], original + b"x"):
                path.write_bytes(payload)
                self.assertEqual(check().returncode, 1)
            path.write_bytes(original)
            sizes[path.name] += 1
            local_sizes.write_text(json.dumps(sizes))
            self.assertEqual(check().returncode, 1)
            path.unlink()
            self.assertEqual(check().returncode, 1)

    def test_documentation_preserves_evidence_limits(self):
        text = " ".join(DOC.read_text().split())
        for statement in ("recorded digests of locally built files",
                          "error: need a repository to verify a bundle",
                          "97 bytes", "71 bytes", "upstream signature",
                          "offline re-install", "fake provider", "live upgrade decision",
                          "`ready` never means install readiness"):
            self.assertIn(statement, text)

    def test_new_files_have_no_locator_or_credential_patterns(self):
        patterns = (
            r"[a-z][a-z0-9+.-]*://", r"\b(?:\d{1,3}\.){3}\d{1,3}\b",
            r"\b[a-z0-9][a-z0-9.-]*\.(?:com|org|net|io|ai|dev|local|internal)\b",
            r"\b[^\s@]+@[^\s@]+\.[a-z]{2,}\b",
            r"-----BEGIN [A-Z ]*PRIVATE KEY-----",
            r"\b(?:gh[pousr]_|sk-)[A-Za-z0-9_-]{16,}\b",
            r"\b(?:password|api[_-]?key|access[_-]?token)\s*[:=]\s*['\"]?[A-Za-z0-9]{8,}",
        )
        for path in (MANIFEST, SIZES, DOC, Path(__file__)):
            for pattern in patterns:
                with self.subTest(file=path.name, pattern=pattern):
                    self.assertIsNone(re.search(pattern, path.read_text(), re.IGNORECASE))


if __name__ == "__main__":
    unittest.main()
