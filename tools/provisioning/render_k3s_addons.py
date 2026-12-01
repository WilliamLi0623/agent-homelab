#!/usr/bin/env python3
"""Render a private K3s addon bundle offline; never install it or call Kubernetes.

Requires PyYAML 6.0.3. Inputs are the installed, rendered packaged manifests,
not API exports or upstream templates. See docs/runbooks/k3s-control-addons.md.
"""
import argparse
import copy
import hashlib
import json
from pathlib import Path
import re
import stat
import sys

import yaml


PACKAGES = {
    "coredns.yaml": "coredns",
    "local-storage.yaml": "local-path-provisioner",
    "metrics-server/metrics-server-deployment.yaml": "metrics-server",
}
TOLERATION = {"key": "codex-control", "operator": "Equal", "value": "true",
              "effect": "NoSchedule"}
PASSIVE_KINDS = {
    "v1": {"ServiceAccount", "Service", "ConfigMap"},
    "rbac.authorization.k8s.io/v1": {"Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"},
    "storage.k8s.io/v1": {"StorageClass"},
    "apiregistration.k8s.io/v1": {"APIService"},
}
MAX_INPUT_BYTES = 1024 * 1024


class RenderError(ValueError):
    """Value-free diagnostics: source manifests can contain private settings."""


class ManifestLoader(yaml.SafeLoader):
    def compose_node(self, parent, index):
        if self.check_event(yaml.AliasEvent):
            raise RenderError("yaml_alias_unsupported")
        return super().compose_node(parent, index)

    def construct_mapping(self, node, deep=False):
        result = {}
        for key_node, value_node in node.value:
            key = self.construct_object(key_node, deep=deep)
            if not isinstance(key, str) or key in result:
                raise RenderError("yaml_duplicate_or_nonstring_key")
            result[key] = self.construct_object(value_node, deep=deep)
        return result


def rendered_documents(payload, name):
    try:
        docs = [doc for doc in yaml.load_all(payload, Loader=ManifestLoader) if doc is not None]
    except RenderError:
        raise
    except (yaml.YAMLError, ValueError, LookupError, TypeError, AttributeError,
            OverflowError, RecursionError):
        # SafeLoader's explicit scalar/collection constructors also raise Python
        # exceptions. Their messages and traceback context can contain source data.
        raise RenderError("invalid_yaml") from None
    if not docs or len(docs) > 256:
        raise RenderError("invalid_document_count")
    identities = set()
    targets = 0
    for doc in docs:
        if not isinstance(doc, dict) or not isinstance(doc.get("metadata"), dict):
            raise RenderError("invalid_resource")
        api, kind, meta = doc.get("apiVersion"), doc.get("kind"), doc["metadata"]
        identity = (api, kind, meta.get("namespace", ""), meta.get("name"))
        if not all(isinstance(field, str) for field in identity) or not identity[-1]:
            raise RenderError("invalid_resource_identity")
        if identity in identities:
            raise RenderError("duplicate_resource")
        identities.add(identity)
        if meta.get("namespace", "kube-system") != "kube-system":
            raise RenderError("unexpected_namespace")
        if kind != "Deployment":
            if kind not in PASSIVE_KINDS.get(api, set()):
                raise RenderError("unsupported_resource_kind")
            continue
        if identity != ("apps/v1", "Deployment", "kube-system", name):
            raise RenderError("unexpected_deployment")
        targets += 1
        try:
            pod = doc["spec"]["template"]["spec"]
        except (KeyError, TypeError) as error:
            raise RenderError("invalid_pod_template") from error
        if not isinstance(pod, dict) or not isinstance(pod.get("containers"), list) or not pod["containers"]:
            raise RenderError("invalid_pod_template")
        tolerations = pod.get("tolerations")
        if tolerations is None:
            tolerations = []
        if not isinstance(tolerations, list):
            raise RenderError("invalid_tolerations")
        exact = 0
        for item in tolerations:
            if (not isinstance(item, dict)
                    or set(item) - (TOLERATION.keys() | {"tolerationSeconds"})):
                raise RenderError("invalid_tolerations")
            if any(field in item and not isinstance(item[field], str) for field in TOLERATION):
                raise RenderError("invalid_tolerations")
            if (item.get("operator", "") not in ("", "Equal", "Exists")
                    or item.get("effect", "") not in ("", "NoSchedule", "PreferNoSchedule", "NoExecute")
                    or (item.get("operator") == "Exists" and item.get("value", "") != "")):
                raise RenderError("invalid_tolerations")
            seconds = item.get("tolerationSeconds")
            if seconds is not None and (type(seconds) is not int
                                        or not -(2**63) <= seconds < 2**63
                                        or item.get("effect") != "NoExecute"):
                raise RenderError("invalid_tolerations")
            if item == TOLERATION:
                exact += 1
            elif item.get("key", "") in ("", TOLERATION["key"]):
                # Never silently retain a wildcard or resolve conflicting policy.
                raise RenderError("conflicting_control_toleration")
        if exact > 1:
            raise RenderError("duplicate_control_toleration")
        if not exact:
            pod["tolerations"] = tolerations + [copy.deepcopy(TOLERATION)]
    if targets != 1:
        raise RenderError("missing_deployment")
    try:
        # JSON-compatible Kubernetes data only; preserve string scalars in YAML.
        json.dumps(docs, allow_nan=False)
        return yaml.safe_dump_all(docs, sort_keys=False).encode("utf-8")
    except (TypeError, ValueError, RecursionError) as error:
        raise RenderError("invalid_resource_values") from error


def read_manifest(root, relative):
    path = root
    for part in Path(relative).parts:
        path = path / part
        mode = path.lstat().st_mode
        if stat.S_ISLNK(mode):
            raise RenderError("input_symlink")
    if not stat.S_ISREG(mode) or path.stat().st_size > MAX_INPUT_BYTES:
        raise RenderError("input_not_regular_or_too_large")
    with path.open("rb") as source:
        payload = source.read(MAX_INPUT_BYTES + 1)
    if len(payload) > MAX_INPUT_BYTES:
        raise RenderError("input_too_large")
    return payload


def digest(payload):
    return hashlib.sha256(payload).hexdigest()


def render_bundle(manifests_dir, version, output_dir):
    if yaml.__version__ != "6.0.3":
        raise RenderError("requires_pyyaml_6_0_3")
    if not re.fullmatch(r"v1\.[0-9]+\.[0-9]+\+k3s[0-9]+", version):
        raise RenderError("invalid_k3s_version")
    source = Path(manifests_dir).resolve(strict=True)
    output = Path(output_dir)
    if output.resolve().is_relative_to(source):
        raise RenderError("output_inside_manifests")
    if output.exists() or output.is_symlink():
        raise RenderError("output_already_exists")
    inputs, files = {}, {}
    # Complete all parsing and policy validation before creating any output.
    for relative, name in PACKAGES.items():
        payload = read_manifest(source, relative)
        inputs[relative] = digest(payload)
        files["homelab-" + name + ".yaml"] = rendered_documents(payload, name)
        files[relative + ".skip"] = b""
    receipt = {"schema": 1, "k3s_version": version, "inputs": inputs,
               "outputs": {path: digest(payload) for path, payload in files.items()}}
    output.mkdir(mode=0o700)
    manifests = output / "manifests"
    manifests.mkdir(mode=0o700)
    for relative, payload in files.items():
        path = manifests / relative
        path.parent.mkdir(mode=0o700, exist_ok=True)
        with path.open("xb") as target:
            path.chmod(0o600)
            target.write(payload)
    with (output / "receipt.json").open("x") as target:
        (output / "receipt.json").chmod(0o600)
        target.write(json.dumps(receipt, indent=2, sort_keys=True) + "\n")
    return receipt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--manifests-dir", type=Path, required=True)
    parser.add_argument("--k3s-version", required=True)
    parser.add_argument("--output-dir", type=Path, required=True)
    args = parser.parse_args()
    try:
        render_bundle(args.manifests_dir, args.k3s_version, args.output_dir)
    except RenderError as error:
        print("REFUSED: " + str(error), file=sys.stderr)
        return 1
    except OSError:
        # No paths or source lines in diagnostics; retain partial staging output
        # on I/O failure for inspection, and never install a partial bundle.
        print("REFUSED: filesystem_error", file=sys.stderr)
        return 1
    print("Rendered three addons and skip markers; nothing installed.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
