#!/usr/bin/env python3
"""Assemble an image's root filesystem from an exported image archive, offline.

Used by the worker image procedure (gate G0, build root BG0). Read-only on its
inputs; refuses an existing output; starts and imports nothing; no network.

The archive is an OCI image layout tar (index.json, blobs/sha256/...), as the
derive helper writes it and as `ctr images export` writes it (that export also
carries a docker-archive manifest.json whose paths name the same blobs). The
image is selected by its manifest digest, never by name. The manifest, the
config and every layer blob are verified against their digests before anything
is written, and each layer is hashed again while it is applied (compressed
digest and uncompressed diff_id).

Layers are applied in manifest order, member by member, with explicit checks:
- names: relative, normalised, no `..`, no NUL or newline; a leading `./` and a
  directory's trailing `/` are accepted; `.` is the root and is skipped;
- parents: every parent path is resolved inside the output, following symbolic
  links of the image as the image sees them (an absolute target is anchored at
  the image root); a parent that would leave the root, or that is not a
  directory, is refused; a missing parent is created (mode 0755);
- OCI whiteouts: `.wh.<name>` removes `<name>` of lower layers (a missing name
  is no error; a name created by the same layer is refused); `.wh..wh..opq`
  hides every entry of lower layers in its directory, never an entry of its own
  layer, wherever the marker sits in the layer (applied when the layer ends);
  any other `.wh..wh.` name and a whiteout used as a directory are refused;
- symbolic links whose relative target climbs above the image root are
  refused; absolute targets are kept (they resolve inside the image root);
- hard links must name a regular file written earlier by the same layer;
- character and block devices and FIFOs are skipped and counted; sparse files
  and other member types are refused;
- a later entry replaces an earlier one of another type (file, link or
  directory, with its contents); a directory over a directory merges;
- files are owned by the invoking user (no ownership is applied); modes are
  kept, including the executable bits, except that set-uid and set-gid bits
  are stripped (counted); directories keep owner rwx so that the build user
  can extend and remove the tree; their other bits are applied at the end.
Extended attributes and timestamps are not applied. On failure the output is
incomplete: the exit status is non-zero and the directory must not be used.
"""
import argparse
import gzip
import hashlib
import json
import os
import re
import shutil
import stat
import sys
import tarfile

DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")
MANIFEST_TYPES = {"application/vnd.docker.distribution.manifest.v2+json",
                  "application/vnd.oci.image.manifest.v1+json"}
LAYER_TYPES = {"application/vnd.docker.image.rootfs.diff.tar.gzip": True,
               "application/vnd.oci.image.layer.v1.tar+gzip": True,
               "application/vnd.docker.image.rootfs.diff.tar": False,
               "application/vnd.oci.image.layer.v1.tar": False}
OPAQUE = ".wh..wh..opq"
WHITEOUT = ".wh."
METADATA_LIMIT = 1 << 20
CHUNK = 1 << 20
MAX_LINKS = 40
FILE_FLAGS = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC


class HashingReader:
    """A read-only stream wrapper that hashes and counts what passes through it."""

    def __init__(self, source):
        self.source = source
        self.hash = hashlib.sha256()
        self.size = 0

    def read(self, size=-1):
        data = self.source.read(size)
        self.hash.update(data)
        self.size += len(data)
        return data

    def drain(self):
        while self.read(CHUNK):
            pass

    def digest(self):
        return "sha256:" + self.hash.hexdigest()


def member_parts(name):
    """Split a layer member name into checked components; [] is the root."""
    if "\x00" in name or "\n" in name:
        raise ValueError("member name contains NUL or newline")
    if name.startswith("/"):
        raise ValueError("absolute member name")
    while name.startswith("./"):
        name = name[2:]
    if name in ("", "."):
        return []
    parts = name.split("/")
    if any(part in ("", ".", "..") for part in parts):
        raise ValueError("unsafe or non-normalised member name")
    return parts


class Archive:
    """Blobs of an image layout tar, each read only after its member was checked."""

    def __init__(self, path):
        self.tar = tarfile.open(path, "r:")
        self.blobs = {}
        for member in self.tar:
            if member.name.startswith("blobs/sha256/"):
                if member.name in self.blobs:
                    raise ValueError("duplicate blob in archive: " + member.name)
                self.blobs[member.name] = member

    def member(self, descriptor_digest, size=None):
        if not isinstance(descriptor_digest, str) or not DIGEST.fullmatch(descriptor_digest):
            raise ValueError("invalid digest")
        member = self.blobs.get("blobs/sha256/" + descriptor_digest[7:])
        if member is None or not member.isfile():
            raise ValueError("blob missing: " + descriptor_digest)
        if size is not None and (type(size) is not int or member.size != size):
            raise ValueError("blob size differs from its descriptor: " + descriptor_digest)
        return member

    def metadata(self, descriptor_digest, size=None):
        member = self.member(descriptor_digest, size)
        if member.size > METADATA_LIMIT:
            raise ValueError("metadata blob too large")
        data = self.tar.extractfile(member).read(METADATA_LIMIT + 1)
        if len(data) != member.size or "sha256:" + hashlib.sha256(data).hexdigest() != descriptor_digest:
            raise ValueError("metadata blob digest mismatch: " + descriptor_digest)
        return json.loads(data)

    def verify(self, descriptor_digest, size):
        reader = HashingReader(self.tar.extractfile(self.member(descriptor_digest, size)))
        reader.drain()
        if reader.digest() != descriptor_digest or reader.size != size:
            raise ValueError("layer blob digest mismatch: " + descriptor_digest)


def image_layers(archive, manifest_digest):
    """The verified (descriptor, diff_id, gzip) list of one linux/amd64 image."""
    manifest = archive.metadata(manifest_digest)
    if manifest.get("schemaVersion") != 2 or manifest.get("mediaType") not in MANIFEST_TYPES:
        raise ValueError("unsupported manifest")
    config = archive.metadata(manifest["config"]["digest"], manifest["config"]["size"])
    if config.get("os") != "linux" or config.get("architecture") != "amd64":
        raise ValueError("image platform is not linux/amd64")
    rootfs = config.get("rootfs", {})
    diff_ids = rootfs.get("diff_ids")
    layers = manifest.get("layers")
    if rootfs.get("type") != "layers" or not isinstance(layers, list) or not layers \
            or not isinstance(diff_ids, list) or len(diff_ids) != len(layers):
        raise ValueError("manifest layers and config diff_ids differ")
    result = []
    for descriptor, diff_id in zip(layers, diff_ids):
        if descriptor.get("mediaType") not in LAYER_TYPES:
            raise ValueError("unsupported layer media type")
        if not isinstance(diff_id, str) or not DIGEST.fullmatch(diff_id):
            raise ValueError("invalid diff_id")
        archive.member(descriptor.get("digest"), descriptor.get("size"))
        result.append((descriptor, diff_id, LAYER_TYPES[descriptor["mediaType"]]))
    for descriptor, _, _ in result:
        archive.verify(descriptor["digest"], descriptor["size"])
    return result


class Rootfs:
    def __init__(self, output):
        os.mkdir(output, 0o700)
        self.root = os.path.realpath(output)
        self.modes = {}          # relative directory path -> mode applied at the end
        self.skipped = 0
        self.stripped = 0
        self.created = set()     # directories created implicitly while applying the current layer

    def host(self, parts):
        return os.path.join(self.root, *parts)

    def resolve(self, parts, create):
        """Resolve directory components inside the root; returns real components or None."""
        current, pending, links = [], list(parts), 0
        while pending:
            part = pending.pop(0)
            if part in ("", "."):
                continue
            if part == "..":
                if not current:
                    raise ValueError("path leaves the image root through a symbolic link")
                current.pop()
                continue
            path = self.host(current + [part])
            try:
                info = os.lstat(path)
            except FileNotFoundError:
                if not create:
                    return None
                os.mkdir(path, 0o700)
                self.modes["/".join(current + [part])] = 0o755
                info = os.lstat(path)
                self.created.add("/".join(current + [part]))
            if stat.S_ISLNK(info.st_mode):
                links += 1
                if links > MAX_LINKS:
                    raise ValueError("too many symbolic links in a parent path")
                target = os.readlink(path)
                if target.startswith("/"):
                    current = []
                pending = target.split("/") + pending
                continue
            if not stat.S_ISDIR(info.st_mode):
                raise ValueError("a parent path is not a directory")
            current.append(part)
        resolved = self.host(current)
        if resolved != self.root and not resolved.startswith(self.root + os.sep):
            raise ValueError("path leaves the image root")
        return current

    def remove(self, parts):
        path = self.host(parts)
        try:
            info = os.lstat(path)
        except FileNotFoundError:
            return
        if stat.S_ISDIR(info.st_mode):
            shutil.rmtree(path)
            prefix = "/".join(parts)
            for key in [k for k in self.modes if k == prefix or k.startswith(prefix + "/")]:
                del self.modes[key]
        else:
            os.unlink(path)

    def prune(self, parts, keep, parents):
        """Remove every entry below parts that this layer did not write."""
        path = self.host(parts)
        for name in sorted(os.listdir(path)):
            child = parts + [name]
            relative = "/".join(child)
            if relative in keep or relative in parents:
                if stat.S_ISDIR(os.lstat(self.host(child)).st_mode):
                    self.prune(child, keep, parents)
            else:
                self.remove(child)

    def apply_layer(self, stream):
        written = set()           # real relative paths of entries this layer wrote
        opaque = []
        self.created = set()
        with tarfile.open(fileobj=stream, mode="r|") as layer:
            for member in layer:
                parts = member_parts(member.name)
                if not parts:
                    if not member.isdir():
                        raise ValueError("the root entry is not a directory")
                    continue
                if any(part.startswith(WHITEOUT) for part in parts[:-1]):
                    raise ValueError("whiteout used as a directory")
                base = parts[-1]
                if base == OPAQUE:
                    if not member.isfile():
                        raise ValueError("opaque marker is not a regular file")
                    directory = self.resolve(parts[:-1], create=True)
                    opaque.append(directory)
                    continue
                if base.startswith(WHITEOUT + WHITEOUT) or base in (WHITEOUT, WHITEOUT + ".", WHITEOUT + ".."):
                    raise ValueError("unsupported whiteout name")
                if base.startswith(WHITEOUT):
                    if not member.isfile():
                        raise ValueError("whiteout is not a regular file")
                    directory = self.resolve(parts[:-1], create=False)
                    if directory is None:
                        continue
                    target = directory + [base[len(WHITEOUT):]]
                    if "/".join(target) in written:
                        raise ValueError("whiteout of an entry of its own layer")
                    self.remove(target)
                    continue
                if member.ischr() or member.isblk() or member.isfifo():
                    self.skipped += 1
                    continue
                if member.issparse():
                    raise ValueError("sparse layer member")
                if not (member.isreg() or member.isdir() or member.issym() or member.islnk()):
                    raise ValueError("unsupported layer member type")
                directory = self.resolve(parts[:-1], create=True)
                target = directory + [base]
                relative = "/".join(target)
                path = self.host(target)
                mode = member.mode & 0o7777
                if mode & 0o6000:
                    self.stripped += 1
                    mode &= ~0o6000
                try:
                    existing = os.lstat(path)
                except FileNotFoundError:
                    existing = None
                if member.isdir():
                    if existing is None or not stat.S_ISDIR(existing.st_mode):
                        self.remove(target)
                        os.mkdir(path, 0o700)
                    self.modes[relative] = mode | 0o700
                elif member.isreg():
                    self.remove(target)
                    descriptor = os.open(path, FILE_FLAGS, 0o600)
                    try:
                        source = layer.extractfile(member)
                        copied = 0
                        for block in iter(lambda: source.read(CHUNK), b""):
                            _write_all(descriptor, block)
                            copied += len(block)
                        if copied != member.size:
                            raise ValueError("truncated layer member")
                        os.fchmod(descriptor, mode)
                    finally:
                        os.close(descriptor)
                elif member.issym():
                    check_link_target(member.linkname, directory)
                    self.remove(target)
                    os.symlink(member.linkname, path)
                else:
                    source_parts = member_parts(member.linkname)
                    if not source_parts:
                        raise ValueError("hard link to the root")
                    source_directory = self.resolve(source_parts[:-1], create=False)
                    if source_directory is None:
                        raise ValueError("hard link target not yet extracted")
                    source = source_directory + [source_parts[-1]]
                    if "/".join(source) not in written:
                        raise ValueError("hard link target not written earlier by this layer")
                    if not stat.S_ISREG(os.lstat(self.host(source)).st_mode):
                        raise ValueError("hard link target is not a regular file")
                    if source == target:
                        raise ValueError("hard link to itself")
                    self.remove(target)
                    os.link(self.host(source), path, follow_symlinks=False)
                written.add(relative)
        parents = set()
        for relative in written | self.created:
            pieces = relative.split("/")
            for n in range(1, len(pieces)):
                parents.add("/".join(pieces[:n]))
        for directory in opaque:
            self.prune(directory, written | self.created, parents)

    def finish(self):
        for relative, mode in self.modes.items():
            path = self.host(relative.split("/"))
            info = os.lstat(path)
            if stat.S_ISDIR(info.st_mode):
                os.chmod(path, mode)
        os.chmod(self.root, 0o755)

    def sha256(self, name):
        parts = member_parts(name.lstrip("/"))
        directory = self.resolve(parts[:-1], create=False) if parts else None
        if directory is None:
            raise ValueError("no such file in the rootfs: " + name)
        try:
            descriptor = os.open(self.host(directory + [parts[-1]]), os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)
        except OSError as error:
            raise ValueError("not a readable regular file in the rootfs: " + name) from error
        try:
            if not stat.S_ISREG(os.fstat(descriptor).st_mode):
                raise ValueError("not a regular file in the rootfs: " + name)
            h = hashlib.sha256()
            for block in iter(lambda: os.read(descriptor, CHUNK), b""):
                h.update(block)
            return h.hexdigest()
        finally:
            os.close(descriptor)


def _write_all(descriptor, data):
    view = memoryview(data)
    while view:
        view = view[os.write(descriptor, view):]


def check_link_target(target, directory):
    if not target or "\x00" in target or "\n" in target:
        raise ValueError("invalid symbolic link target")
    if target.startswith("/"):
        return
    depth = len(directory)
    for part in target.split("/"):
        if part == "..":
            depth -= 1
            if depth < 0:
                raise ValueError("symbolic link target leaves the image root")
        elif part not in ("", "."):
            depth += 1


def assemble_rootfs(archive_path, manifest_digest, output, expect_layers=None, hashes=()):
    if not DIGEST.fullmatch(manifest_digest):
        raise ValueError("invalid manifest digest")
    if os.path.lexists(output):
        raise ValueError("output exists")
    archive = Archive(archive_path)
    try:
        layers = image_layers(archive, manifest_digest)
        if expect_layers is not None and len(layers) != expect_layers:
            raise ValueError("image has %d layers, expected %d" % (len(layers), expect_layers))
        rootfs = Rootfs(output)
        for descriptor, diff_id, compressed in layers:
            blob = HashingReader(archive.tar.extractfile(archive.member(descriptor["digest"], descriptor["size"])))
            raw = HashingReader(gzip.GzipFile(fileobj=blob, mode="rb") if compressed else blob)
            rootfs.apply_layer(raw)
            raw.drain()
            blob.drain()
            if blob.digest() != descriptor["digest"] or blob.size != descriptor["size"]:
                raise ValueError("layer blob changed while it was applied")
            if raw.digest() != diff_id:
                raise ValueError("layer content differs from its diff_id")
        rootfs.finish()
        result = {"output": rootfs.root, "manifest": manifest_digest, "layers": len(layers),
                  "skipped_devices": rootfs.skipped, "stripped_setid": rootfs.stripped,
                  "sha256": {name: rootfs.sha256(name) for name in hashes}}
    finally:
        archive.tar.close()
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--archive", required=True)
    parser.add_argument("--manifest", required=True, help="manifest digest sha256:<hex>")
    parser.add_argument("--output", required=True, help="new directory (must not exist)")
    parser.add_argument("--expect-layers", type=int)
    parser.add_argument("--sha256", action="append", default=[], metavar="PATH",
                        help="print the sha256 of this regular file of the rootfs (no final symbolic link)")
    args = parser.parse_args(argv)
    os.umask(0o077)
    try:
        result = assemble_rootfs(args.archive, args.manifest, args.output, args.expect_layers, args.sha256)
    except (OSError, ValueError, EOFError, KeyError, TypeError, tarfile.TarError, gzip.BadGzipFile) as error:
        print("FAIL: assemble_rootfs: %s: %s (output incomplete; do not use it)"
              % (type(error).__name__, error), file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
