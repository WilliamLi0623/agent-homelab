"""Offline K3SDNS contracts; fixtures are synthetic, never a cluster export."""
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[2]
TOOL = ROOT / "tools/provisioning/render_k3s_addons.py"
VERSION = "v1.37.0+k3s1"
PACKAGES = {
    "coredns.yaml": "coredns",
    "local-storage.yaml": "local-path-provisioner",
    "metrics-server/metrics-server-deployment.yaml": "metrics-server",
}
TOLERATION = {"key": "codex-control", "operator": "Equal", "value": "true",
              "effect": "NoSchedule"}


def documents(name):
    return [
        {"apiVersion": "v1", "kind": "ConfigMap",
         "metadata": {"name": name, "namespace": "kube-system"},
         "data": {"synthetic": "preserve me\ntrue: a string\n"}},
        {"apiVersion": "apps/v1", "kind": "Deployment",
         "metadata": {"name": name, "namespace": "kube-system"},
         "spec": {"replicas": 1, "selector": {"matchLabels": {"app": name}},
                  "template": {"metadata": {"labels": {"app": name}}, "spec": {
                      "containers": [{"name": name, "image": "example.invalid/addon:synthetic"}],
                      "nodeSelector": {"kubernetes.io/os": "linux"},
                      "tolerations": [
                          {"key": "CriticalAddonsOnly", "operator": "Exists"},
                          {"key": "node-role.kubernetes.io/control-plane",
                           "operator": "Exists", "effect": "NoSchedule"},
                      ]}}}},
    ]


class K3sAddonTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.source = self.directory / "packaged"
        self.source.mkdir()
        self.output = self.directory / "bundle"
        for relative, name in PACKAGES.items():
            self.write(relative, documents(name))

    def write(self, relative, docs):
        path = self.source / relative
        path.parent.mkdir(exist_ok=True)
        path.write_text(yaml.safe_dump_all(docs, sort_keys=False))

    def module(self):
        spec = importlib.util.spec_from_file_location("render_k3s_addons", TOOL)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def cli(self, output=None):
        return subprocess.run(
            [sys.executable, "-B", str(TOOL), "--manifests-dir", str(self.source),
             "--k3s-version", VERSION, "--output-dir", str(output or self.output)],
            capture_output=True, text=True, timeout=10)

    def test_cli_renders_only_exact_toleration_and_preserves_every_other_field(self):
        before = {p: (self.source / p).read_bytes() for p in PACKAGES}
        result = self.cli()
        self.assertEqual(result.returncode, 0, result.stderr)
        for relative, name in PACKAGES.items():
            expected = documents(name)
            expected[1]["spec"]["template"]["spec"]["tolerations"].append(TOLERATION)
            actual = list(yaml.safe_load_all(
                (self.output / "manifests" / ("homelab-" + name + ".yaml")).read_text()))
            self.assertEqual(actual, expected)
            self.assertEqual((self.output / "manifests" / (relative + ".skip")).read_bytes(), b"")
            self.assertEqual((self.source / relative).read_bytes(), before[relative])
        self.assertEqual(len(list((self.output / "manifests").rglob("*.yaml"))), 3)
        self.assertEqual(len(list((self.output / "manifests").rglob("*.skip"))), 3)

    def test_receipt_binds_version_input_and_every_installed_byte(self):
        self.assertEqual(self.cli().returncode, 0)
        receipt = json.loads((self.output / "receipt.json").read_text())
        self.assertEqual(receipt["k3s_version"], VERSION)
        self.assertEqual(receipt["schema"], 1)
        self.assertEqual(receipt["inputs"], {
            path: hashlib.sha256((self.source / path).read_bytes()).hexdigest() for path in PACKAGES})
        actual = {str(p.relative_to(self.output / "manifests")): hashlib.sha256(p.read_bytes()).hexdigest()
                  for p in (self.output / "manifests").rglob("*") if p.is_file()}
        self.assertEqual(receipt["outputs"], actual)

    def test_absent_or_null_tolerations_are_supported_and_exact_entry_is_idempotent(self):
        for value in (None, [], [TOLERATION]):
            for relative, name in PACKAGES.items():
                docs = documents(name)
                docs[1]["spec"]["template"]["spec"]["tolerations"] = copy.deepcopy(value)
                self.write(relative, docs)
            output = self.directory / ("case-" + str(value))
            result = self.cli(output)
            self.assertEqual(result.returncode, 0, result.stderr)
            for name in PACKAGES.values():
                docs = list(yaml.safe_load_all((output / "manifests" / ("homelab-" + name + ".yaml")).read_text()))
                self.assertEqual(docs[1]["spec"]["template"]["spec"]["tolerations"], [TOLERATION])
        for relative, name in PACKAGES.items():
            docs = documents(name)
            del docs[1]["spec"]["template"]["spec"]["tolerations"]
            self.write(relative, docs)
        self.assertEqual(self.cli().returncode, 0)

    def test_restart_rewrite_cannot_change_custom_manifest_or_skip_markers(self):
        self.assertEqual(self.cli().returncode, 0)
        before = {str(p.relative_to(self.output)): p.read_bytes()
                  for p in self.output.rglob("*") if p.is_file()}
        # Model only K3s's documented packaged-file rewrite, not a live restart.
        for relative, name in PACKAGES.items():
            path = self.output / "manifests" / relative
            path.write_text(yaml.safe_dump_all(documents(name)))
        for relative, payload in before.items():
            self.assertEqual((self.output / relative).read_bytes(), payload)

    def test_upgrade_refresh_uses_new_images_without_losing_tolerations(self):
        for relative, name in PACKAGES.items():
            docs = documents(name)
            docs[1]["spec"]["template"]["spec"]["containers"][0]["image"] = "example.invalid/addon:next"
            self.write(relative, docs)
        module = self.module()
        module.render_bundle(self.source, "v1.37.1+k3s1", self.output)
        for name in PACKAGES.values():
            docs = list(yaml.safe_load_all((self.output / "manifests" / ("homelab-" + name + ".yaml")).read_text()))
            spec = docs[1]["spec"]["template"]["spec"]
            self.assertEqual(spec["containers"][0]["image"], "example.invalid/addon:next")
            self.assertEqual(spec["tolerations"][-1], TOLERATION)

    def test_rejects_broad_conflicting_duplicate_or_malformed_tolerations_before_writing(self):
        bad = [
            [{"operator": "Exists"}],
            [{"key": "codex-control", "operator": "Exists", "effect": "NoSchedule"}],
            [dict(TOLERATION, effect="NoExecute")], [dict(TOLERATION, value=True)],
            [dict(TOLERATION, value="false")], [TOLERATION, TOLERATION],
            "invalid", [None],
        ]
        for tolerations in bad:
            with self.subTest(tolerations=tolerations):
                docs = documents("coredns")
                docs[1]["spec"]["template"]["spec"]["tolerations"] = tolerations
                self.write("coredns.yaml", docs)
                self.assertNotEqual(self.cli().returncode, 0)
                self.assertFalse(self.output.exists())

    def test_rejects_unknown_workload_namespace_duplicate_missing_or_helm_package(self):
        cases = []
        for field, value in (("kind", "HelmChart"), ("apiVersion", "apps/v2")):
            docs = documents("coredns")
            docs[1][field] = value
            cases.append(docs)
        for field, value in (("name", "ordinary-workload"), ("namespace", "default")):
            docs = documents("coredns")
            docs[1]["metadata"][field] = value
            cases.append(docs)
        cases.extend([documents("coredns")[:1], documents("coredns") * 2,
                      documents("coredns") + [documents("ordinary-workload")[1]],
                      documents("coredns") + [{"apiVersion": "v1", "kind": "Secret",
                                              "metadata": {"name": "synthetic"}}]])
        for docs in cases:
            with self.subTest(docs=docs):
                self.write("coredns.yaml", docs)
                self.assertNotEqual(self.cli().returncode, 0)
                self.assertFalse(self.output.exists())

    def test_explicit_yaml_constructor_errors_are_value_free_before_writing(self):
        marker = "synthetic-private-marker"
        scalars = [
            f'!!{tag} "{marker}"' for tag in ("int", "float", "bool", "timestamp")
        ] + [
            '!!int ""', '!!int "+"', '!!int "_"', '!!float ""', '!!float "_"',
            '!!timestamp "2026-13-01"', '!!timestamp "2026-01-01T00:00:00+99:00"',
            f'!!map [{marker}]', f'!!map "{marker}"',
        ]
        for relative, name in PACKAGES.items():
            original = (self.source / relative).read_text()
            for scalar in scalars:
                with self.subTest(package=relative, scalar=scalar):
                    docs = documents(name)
                    docs[0]["data"]["probe"] = "SCALAR_PLACEHOLDER"
                    payload = yaml.safe_dump_all(docs, sort_keys=False)
                    (self.source / relative).write_text(
                        payload.replace("SCALAR_PLACEHOLDER", scalar) + f"# {marker}\n")
                    result = self.cli()
                    self.assertEqual(result.returncode, 1)
                    self.assertEqual(result.stdout, "")
                    self.assertNotIn(marker, result.stderr)
                    self.assertNotIn("Traceback", result.stderr)
                    self.assertEqual(result.stderr, "REFUSED: invalid_yaml\n")
                    self.assertFalse(self.output.exists())
            (self.source / relative).write_text(original)

    def test_valid_explicit_scalars_preserve_source_values(self):
        for relative, name in PACKAGES.items():
            docs = documents(name)
            docs[0]["data"]["probe"] = "synthetic-private-marker"
            docs[1]["spec"]["template"]["spec"]["hostNetwork"] = False
            payload = yaml.safe_dump_all(docs, sort_keys=False)
            payload = payload.replace("probe: synthetic-private-marker",
                                      'probe: !!str "synthetic-private-marker"')
            payload = payload.replace("replicas: 1", "replicas: !!int 1")
            payload = payload.replace("hostNetwork: false", "hostNetwork: !!bool false")
            (self.source / relative).write_text(payload)
        result = self.cli()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("synthetic-private-marker", result.stdout + result.stderr)
        for relative, name in PACKAGES.items():
            expected = list(yaml.safe_load_all((self.source / relative).read_text()))
            expected[1]["spec"]["template"]["spec"]["tolerations"].append(TOLERATION)
            actual = list(yaml.safe_load_all(
                (self.output / "manifests" / ("homelab-" + name + ".yaml")).read_text()))
            self.assertEqual(actual, expected)

    def test_invalid_toleration_field_types_are_refused_before_writing(self):
        cases = []
        for field in ("key", "operator", "value", "effect"):
            for value in (None, False, 1, 1.5, [], {}):
                cases.append(dict(key="unrelated", operator="Equal", value="true",
                                  effect="NoSchedule") | {field: value})
        cases += [{"key": "", "operator": "Exists", "effect": "NoSchedule"}]
        cases += [dict(key="unrelated", effect="NoExecute", tolerationSeconds=value)
                  for value in (False, "30", 1.5, [], {}, 2**63, -(2**63)-1)]
        cases += [
            {"key": "unrelated", "operator": "synthetic-invalid"},
            {"key": "unrelated", "effect": "synthetic-invalid"},
            {"key": "unrelated", "operator": "Exists", "value": "true"},
            {"key": "unrelated", "effect": "NoSchedule", "tolerationSeconds": 30},
            {"key": "unrelated", "synthetic-unknown-field": "true"},
        ]
        for relative, name in PACKAGES.items():
            original = (self.source / relative).read_text()
            for index, item in enumerate(cases):
                with self.subTest(package=relative, toleration=item):
                    docs = documents(name)
                    docs[1]["spec"]["template"]["spec"]["tolerations"].append(item)
                    self.write(relative, docs)
                    output = self.directory / f"invalid-{name}-{index}"
                    result = self.cli(output)
                    self.assertEqual(result.returncode, 1)
                    self.assertEqual(result.stdout, "")
                    self.assertIn(result.stderr, ("REFUSED: invalid_tolerations\n",
                                                 "REFUSED: conflicting_control_toleration\n"))
                    self.assertFalse(output.exists())
            (self.source / relative).write_text(original)

    def test_unrelated_valid_toleration_fields_are_preserved(self):
        tolerations = [
            {"key": "unrelated"},
            {"key": "unrelated", "operator": "Equal", "value": "true", "effect": "NoSchedule"},
            {"key": "unrelated", "operator": "Exists", "value": "", "effect": ""},
            {"key": "unrelated", "operator": "", "value": "", "effect": "PreferNoSchedule"},
        ] + [dict(key="unrelated", operator="Exists", effect="NoExecute", tolerationSeconds=value)
             for value in (None, 0, 30, -1, 2**63-1, -(2**63))]
        for relative, name in PACKAGES.items():
            docs = documents(name)
            docs[1]["spec"]["template"]["spec"]["tolerations"] = copy.deepcopy(tolerations)
            self.write(relative, docs)
        result = self.cli()
        self.assertEqual(result.returncode, 0, result.stderr)
        for name in PACKAGES.values():
            expected = documents(name)
            expected[1]["spec"]["template"]["spec"]["tolerations"] = tolerations + [TOLERATION]
            actual = list(yaml.safe_load_all(
                (self.output / "manifests" / ("homelab-" + name + ".yaml")).read_text()))
            self.assertEqual(actual, expected)

    def test_malformed_duplicate_key_alias_and_nonobject_yaml_are_value_free_errors(self):
        for content in ("kind: [", "kind: Deployment\nkind: ConfigMap\n", "---\n- not-an-object\n",
                        "key: &alias {synthetic: value}\ncopy: *alias\n"):
            (self.source / "coredns.yaml").write_text(content + "# synthetic-private-marker\n")
            result = self.cli()
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("synthetic-private-marker", result.stdout + result.stderr)
            self.assertFalse(self.output.exists())

    def test_missing_or_symlinked_input_and_existing_output_are_refused(self):
        path = self.source / "coredns.yaml"
        original = path.read_bytes()
        path.unlink()
        self.assertNotEqual(self.cli().returncode, 0)
        self.assertFalse(self.output.exists())
        other = self.directory / "other.yaml"
        other.write_bytes(original)
        path.symlink_to(other)
        self.assertNotEqual(self.cli().returncode, 0)
        self.assertFalse(self.output.exists())
        path.unlink()
        path.write_bytes(original)
        self.output.mkdir()
        marker = self.output / "retain"
        marker.write_text("synthetic")
        self.assertNotEqual(self.cli().returncode, 0)
        self.assertEqual(marker.read_text(), "synthetic")

    def test_renderer_never_installs_into_the_input_manifests_directory(self):
        self.assertNotEqual(self.cli(self.source / "nested").returncode, 0)
        self.assertFalse((self.source / "nested").exists())

    def test_invalid_last_input_leaves_no_partial_bundle(self):
        last = self.source / "metrics-server/metrics-server-deployment.yaml"
        last.write_text("kind: [")
        self.assertNotEqual(self.cli().returncode, 0)
        self.assertFalse(self.output.exists())
        last.unlink()
        self.assertNotEqual(self.cli().returncode, 0)
        self.assertFalse(self.output.exists())

    def test_server_taint_is_preserved_in_config_and_install_instructions(self):
        config = yaml.safe_load((ROOT / "deploy/k3s/control-taint.yaml.example").read_text())
        self.assertEqual(config, {"node-taint": ["codex-control=true:NoSchedule"]})
        runbook = (ROOT / "docs/runbooks/k3s-control-addons.md").read_text()
        self.assertIn("--node-taint codex-control=true:NoSchedule", runbook)

    def test_hygiene_accepts_exact_public_references_and_rejects_lookalikes(self):
        repo = self.directory / "hygiene"
        repo.mkdir()
        env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
        env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        subprocess.run(["git", "init", "-q", str(repo)], env=env, check=True, capture_output=True)
        refs = ("docs.k3s.io", "addons.k3s.cattle.io", "helmcharts.helm.cattle.io",
                "node-role.kubernetes.io", "storage.k8s.io", "apiregistration.k8s.io")
        samples = [("\n".join("https://" + host + "/" for host in refs), 0)]
        samples += [("https://" + host + ".unreviewed." + "org/", 1) for host in refs]
        for content, expected in samples:
            (repo / "references.md").write_text(content + "\n")
            subprocess.run(["git", "add", "references.md"], cwd=repo, env=env,
                           check=True, capture_output=True)
            result = subprocess.run(["bash", str(ROOT / "scripts/check-public-hygiene.sh"), "--cached"],
                                    cwd=repo, env=env, capture_output=True, text=True, timeout=15)
            self.assertEqual(result.returncode, expected, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
