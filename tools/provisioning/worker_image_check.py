#!/usr/bin/env python3
"""Read-only checks for the worker image procedure (B5, B8, A1b, A2c).

Every check fails closed: a missing member, an unreadable file or any
exception ends the program with a non-zero exit status.
"""
# Imported unchanged from the procedure's reviewed inline check_image.py
# (revision 3, sha256 c68f27340c6c7566171c8ed21ab5f03bb5791ec8199313507aecb03994285dcd).
# Run as: python3 -I tools/provisioning/worker_image_check.py <mode> <arguments>.
# v5 (procedure 0.5 item 3): `image` takes an optional sixth argument, the raw
# Git layer; the image then has 14 layers (the 12 base layers, the Git layer,
# the worker layer). Pass '' as the fifth argument to give a sixth without the
# control manifest check. Without a sixth argument `image` is unchanged, and
# so are `layers` and `pinned`.
import gzip, hashlib, io, json, re, sys, tarfile

GIT_HISTORY = re.compile(r"install pinned Git [0-9]{1,4}(?:\.[0-9]{1,4}){1,3}\Z")

def sha_stream(f):
    h = hashlib.sha256()
    for block in iter(lambda: f.read(1 << 20), b""):
        h.update(block)
    return h.hexdigest()

def members(path):
    """name -> (type, mode, uid, gid, size, sha256 of content or '')."""
    out = {}
    with tarfile.open(path, "r:") as t:
        for m in t:
            h = sha_stream(t.extractfile(m)) if m.isfile() else ""
            out[m.name] = (m.type, m.mode, m.uid, m.gid, m.size, h)
    return out

def layers(old, new):
    a, b = members(old), members(new)
    diff = sorted(n for n in set(a) | set(b) if a.get(n) != b.get(n))
    print("differing members:", diff)
    if diff != ["usr/local/bin/codex-agentd"]:
        sys.exit("layer differs beyond codex-agentd")
    if a[diff[0]][:4] != b[diff[0]][:4]:
        sys.exit("codex-agentd type, mode or owner differs")

class Archive:
    """An OCI layout archive whose blobs are all verified against their names."""
    def __init__(self, path):
        self.path = path
        self.blobs = {}          # hex digest -> size
        self.small = {}          # hex digest -> bytes, for blobs under 1 MiB
        with tarfile.open(path, "r:") as t:
            self.index = json.loads(t.extractfile("index.json").read())
            for m in t:
                if not (m.name.startswith("blobs/sha256/") and m.isfile()):
                    continue
                name = m.name.rsplit("/", 1)[1]
                if m.size < (1 << 20):
                    data = t.extractfile(m).read()
                    digest = hashlib.sha256(data).hexdigest()
                    self.small[name] = data
                else:
                    digest = sha_stream(t.extractfile(m))
                if digest != name:
                    sys.exit("blob digest mismatch: " + m.name)
                self.blobs[name] = m.size

    def need(self, descriptor):
        """The descriptor's blob exists with the descriptor's size."""
        name = descriptor["digest"].removeprefix("sha256:")
        if self.blobs.get(name) != descriptor["size"]:
            sys.exit("blob missing or size differs: " + descriptor["digest"])
        return name

    def manifest(self, descriptor):
        m = json.loads(self.small[self.need(descriptor)])
        c = json.loads(self.small[self.need(m["config"])])
        for layer in m["layers"]:
            self.need(layer)
        if len(c["rootfs"]["diff_ids"]) != len(m["layers"]):
            sys.exit("diff_ids and layers differ in number")
        return m, c

def blob_bytes(path, descriptor):
    with tarfile.open(path, "r:") as t:
        return t.extractfile("blobs/sha256/" + descriptor["digest"][7:]).read()

def check_image(control, new, raw_layer, agentd, control_manifest=None, git_layer=None):
    if git_layer is not None:
        return check_git_image(control, new, raw_layer, agentd, control_manifest, git_layer)
    ca, na = Archive(control), Archive(new)
    if len(ca.index["manifests"]) != 1 or len(na.index["manifests"]) != 1:
        sys.exit("derived archive must have one manifest")
    if control_manifest and ca.index["manifests"][0]["digest"] != control_manifest:
        sys.exit("control manifest is not " + control_manifest)
    if na.index["manifests"][0].get("platform") != {"os": "linux", "architecture": "amd64"}:
        sys.exit("platform")
    cm, cc = ca.manifest(ca.index["manifests"][0])
    nm, nc = na.manifest(na.index["manifests"][0])
    if len(nm["layers"]) != 13 or nm["layers"][:12] != cm["layers"][:12]:
        sys.exit("base layers differ")
    with open(raw_layer, "rb") as f:
        raw = f.read()
    if nc["rootfs"]["diff_ids"][-1] != "sha256:" + hashlib.sha256(raw).hexdigest():
        sys.exit("diff_id is not the raw layer")
    cc["rootfs"]["diff_ids"][-1] = nc["rootfs"]["diff_ids"][-1]
    if cc != nc:
        sys.exit("config differs beyond the last diff_id")
    with tarfile.open(new, "r:") as t:
        gz = t.extractfile("blobs/sha256/" + nm["layers"][-1]["digest"][7:]).read()
    if gzip.decompress(gz) != raw:
        sys.exit("layer blob does not gunzip to the raw layer")
    with tarfile.open(fileobj=io.BytesIO(raw)) as t:
        if sha_stream(t.extractfile("usr/local/bin/codex-agentd")) != agentd:
            sys.exit("codex-agentd hash")
    print("image ok manifest", na.index["manifests"][0]["digest"], "config", nm["config"]["digest"])

def check_git_image(control, new, raw_layer, agentd, control_manifest, git_layer):
    """The v5 image: control's 12 base layers, then the Git layer, then the worker layer."""
    ca, na = Archive(control), Archive(new)
    if len(ca.index["manifests"]) != 1 or len(na.index["manifests"]) != 1:
        sys.exit("derived archive must have one manifest")
    if control_manifest and ca.index["manifests"][0]["digest"] != control_manifest:
        sys.exit("control manifest is not " + control_manifest)
    if na.index["manifests"][0].get("platform") != {"os": "linux", "architecture": "amd64"}:
        sys.exit("platform")
    cm, cc = ca.manifest(ca.index["manifests"][0])
    nm, nc = na.manifest(na.index["manifests"][0])
    if len(cm["layers"]) != 13 or len(nm["layers"]) != 14 or nm["layers"][:12] != cm["layers"][:12]:
        sys.exit("base layers differ")
    if nm["layers"][12]["mediaType"] != nm["layers"][13]["mediaType"]:
        sys.exit("Git and worker layer media types differ")
    with open(raw_layer, "rb") as f:
        raw = f.read()
    with open(git_layer, "rb") as f:
        git = f.read()
    if nc["rootfs"]["diff_ids"][-1] != "sha256:" + hashlib.sha256(raw).hexdigest():
        sys.exit("diff_id is not the raw layer")
    if nc["rootfs"]["diff_ids"][-2] != "sha256:" + hashlib.sha256(git).hexdigest():
        sys.exit("diff_id is not the raw Git layer")
    history = nc.get("history", [])
    if len(history) < 2 or not isinstance(history[-2], dict) \
            or set(history[-2]) != {"created", "created_by"} \
            or history[-2]["created"] != "1970-01-01T00:00:00Z" \
            or not isinstance(history[-2]["created_by"], str) or not GIT_HISTORY.fullmatch(history[-2]["created_by"]):
        sys.exit("Git history entry missing or unexpected")
    cc["rootfs"]["diff_ids"][-1:] = nc["rootfs"]["diff_ids"][-2:]
    control_history = cc.get("history", [])
    cc["history"] = control_history[:-1] + [history[-2]] + control_history[-1:]
    if cc != nc:
        sys.exit("config differs beyond the last two diff_ids and the Git history entry")
    if gzip.decompress(blob_bytes(new, nm["layers"][-2])) != git:
        sys.exit("Git layer blob does not gunzip to the raw Git layer")
    if gzip.decompress(blob_bytes(new, nm["layers"][-1])) != raw:
        sys.exit("layer blob does not gunzip to the raw layer")
    with tarfile.open(fileobj=io.BytesIO(raw)) as t:
        if sha_stream(t.extractfile("usr/local/bin/codex-agentd")) != agentd:
            sys.exit("codex-agentd hash")
    print("image ok manifest", na.index["manifests"][0]["digest"], "config", nm["config"]["digest"], "layers 14")

def pinned(path, manifest, tag_ref, derived=None):
    a = Archive(path)
    entries = a.index["manifests"]
    names = sorted(e["annotations"]["io.containerd.image.name"] for e in entries)
    want = sorted([tag_ref, "localhost/codex-worker@" + manifest])
    if names != want or {e["digest"] for e in entries} != {manifest}:
        sys.exit("pinned index: %r" % names)
    m, _ = a.manifest(entries[0])           # manifest, config and every layer present
    if derived:                             # same layer set as the derived archive
        d = Archive(derived)
        dm, _ = d.manifest(d.index["manifests"][0])
        if [l["digest"] for l in m["layers"]] != [l["digest"] for l in dm["layers"]] \
                or m["config"]["digest"] != dm["config"]["digest"]:
            sys.exit("pinned layers or config differ from the derived archive")
    print("pinned ok", names)

if __name__ == "__main__":
    cmd, args = sys.argv[1], sys.argv[2:]
    {"layers": layers, "image": check_image, "pinned": pinned}[cmd](*args)
