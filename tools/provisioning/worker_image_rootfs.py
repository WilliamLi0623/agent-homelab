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

Confinement: every filesystem operation (create, replace, remove, link, chmod,
read) is made relative to a directory file descriptor that was reached from the
output's own descriptor one component at a time with O_NOFOLLOW|O_DIRECTORY, so
no symbolic link on the host is ever followed and nothing outside the output
can be named. Symbolic links of the image are interpreted by the tool itself
(see "parents" below), never by the kernel.

Layers are applied in manifest order, member by member, with explicit checks:
- names: relative, normalised, no `..`, no NUL or newline; a leading `./` and a
  directory's trailing `/` are accepted; `.` is the root and is skipped;
- parents: every parent path is mapped to real directories of the output,
  following symbolic links of the image as the image sees them (an absolute
  target is anchored at the image root); a parent that would climb above the
  root, or that is not a directory, is refused; a missing parent is created
  (mode 0755);
- OCI whiteouts: `.wh.<name>` removes `<name>` of lower layers (a missing name
  is no error; a name this layer wrote, created as a parent, or holds entries
  under, is refused); `.wh..wh..opq` hides every entry of lower layers in its
  directory, never an entry of its own layer, and is applied when it is read
  (entries the layer wrote before it are kept; entries after it are new), so
  its place in the layer does not matter; a later member of the same layer that
  replaces that directory or one of its ancestors by a non-directory, or whites
  it out, is refused; any other `.wh..wh.` name and a whiteout used as a
  directory are refused;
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
  can extend and remove the tree; their other bits are applied at the end;
- limits (fail closed, configurable): uncompressed bytes per layer, total
  bytes of extracted files, and members over all layers.
Extended attributes and timestamps are not applied. On failure the output is
incomplete: the exit status is non-zero and the directory must not be used.
Run it in a work directory on a filesystem with headroom above the limits.
"""
import argparse
import gzip
import hashlib
import json
import os
import re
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
DIR_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
READ_FLAGS = os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC
# Defaults above the real worker image (largest layer under 1 GiB, about
# 2 GB of files and 50,000 members in all).
MAX_LAYER_BYTES = 8 << 30
MAX_TOTAL_BYTES = 32 << 30
MAX_ENTRIES = 1_000_000


class HashingReader:
    """A read-only stream wrapper that hashes and counts what passes through it."""

    def __init__(self, source, limit=None):
        self.source = source
        self.hash = hashlib.sha256()
        self.size = 0
        self.limit = limit

    def read(self, size=-1):
        data = self.source.read(size)
        self.hash.update(data)
        self.size += len(data)
        if self.limit is not None and self.size > self.limit:
            raise ValueError("layer exceeds the uncompressed size limit")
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
    """The output tree; every operation goes through no-follow directory descriptors."""

    def __init__(self, output, max_total_bytes=MAX_TOTAL_BYTES, max_entries=MAX_ENTRIES):
        os.mkdir(output, 0o700)
        self.fd = os.open(output, DIR_FLAGS)
        self.root = os.path.realpath(output)     # for the report only; never used to operate
        self.modes = {}          # real components (tuple) of a directory -> mode applied at the end
        self.skipped = 0
        self.stripped = 0
        self.total_bytes = 0
        self.entries = 0
        self.max_total_bytes = max_total_bytes
        self.max_entries = max_entries
        self.start_layer()

    def close(self):
        os.close(self.fd)

    def start_layer(self):
        self.written = set()     # real components of entries this layer wrote
        self.created = set()     # directories created implicitly as parents in this layer
        self.ancestors = set()   # every proper ancestor of the two sets above
        self.opaque = set()      # directories this layer made opaque

    def open_dir(self, parts):
        """Descriptor of the real directory at parts; refuses any symbolic link or non-directory."""
        fd = os.dup(self.fd)
        try:
            for part in parts:
                child = os.open(part, DIR_FLAGS, dir_fd=fd)
                os.close(fd)
                fd = child
        except BaseException:
            os.close(fd)
            raise
        return fd

    def note(self, parts, implicit=False):
        key = tuple(parts)
        (self.created if implicit else self.written).add(key)
        for n in range(1, len(key)):
            self.ancestors.add(key[:n])

    def resolve(self, parts, create):
        """Map image path components to real components, following the image's own links.

        Returns the list of real components, or None when create is false and a
        component is missing. Each step is a no-follow lookup in a directory
        descriptor reached from the output's descriptor.
        """
        current, pending, links = [], list(parts), 0
        fd = os.dup(self.fd)
        try:
            while pending:
                part = pending.pop(0)
                if part in ("", "."):
                    continue
                if part == "..":
                    if not current:
                        raise ValueError("path leaves the image root through a symbolic link")
                    current.pop()
                    os.close(fd)
                    fd = self.open_dir(current)
                    continue
                try:
                    info = os.stat(part, dir_fd=fd, follow_symlinks=False)
                except FileNotFoundError:
                    if not create:
                        return None
                    os.mkdir(part, 0o700, dir_fd=fd)
                    self.modes[tuple(current + [part])] = 0o755
                    self.note(current + [part], implicit=True)
                    info = os.stat(part, dir_fd=fd, follow_symlinks=False)
                if stat.S_ISLNK(info.st_mode):
                    links += 1
                    if links > MAX_LINKS:
                        raise ValueError("too many symbolic links in a parent path")
                    target = os.readlink(part, dir_fd=fd)
                    if target.startswith("/"):
                        current = []
                        os.close(fd)
                        fd = os.dup(self.fd)
                    pending = target.split("/") + pending
                    continue
                if not stat.S_ISDIR(info.st_mode):
                    raise ValueError("a parent path is not a directory")
                child = os.open(part, DIR_FLAGS, dir_fd=fd)
                os.close(fd)
                fd = child
                current.append(part)
            return current
        finally:
            os.close(fd)

    def forget(self, parts):
        key = tuple(parts)
        for other in [k for k in self.modes if k[:len(key)] == key]:
            del self.modes[other]

    def remove_at(self, fd, name):
        """Remove name (recursively for a directory) inside the directory descriptor fd."""
        try:
            info = os.stat(name, dir_fd=fd, follow_symlinks=False)
        except FileNotFoundError:
            return
        if stat.S_ISDIR(info.st_mode):
            child = os.open(name, DIR_FLAGS, dir_fd=fd)
            try:
                for entry in os.listdir(child):
                    self.remove_at(child, entry)
            finally:
                os.close(child)
            os.rmdir(name, dir_fd=fd)
        else:
            os.unlink(name, dir_fd=fd)

    def remove(self, parts):
        fd = self.open_dir(parts[:-1])
        try:
            self.remove_at(fd, parts[-1])
        finally:
            os.close(fd)
        self.forget(parts)

    def guard_replacement(self, parts):
        """Refuse replacing, by a non-directory or a whiteout, an opaque directory of this layer or an ancestor."""
        key = tuple(parts)
        if any(directory[:len(key)] == key for directory in self.opaque):
            raise ValueError("a directory made opaque by this layer is replaced")

    def make_opaque(self, parts):
        """Hide the lower layers' entries below parts now; keep what this layer already wrote."""
        self.opaque.add(tuple(parts))
        fd = self.open_dir(parts)
        try:
            self.prune_at(fd, parts)
        finally:
            os.close(fd)

    def prune_at(self, fd, parts):
        for name in sorted(os.listdir(fd)):
            key = tuple(parts) + (name,)
            if key in self.written or key in self.created or key in self.ancestors:
                if stat.S_ISDIR(os.stat(name, dir_fd=fd, follow_symlinks=False).st_mode):
                    child = os.open(name, DIR_FLAGS, dir_fd=fd)
                    try:
                        self.prune_at(child, list(key))
                    finally:
                        os.close(child)
            else:
                self.remove_at(fd, name)
                self.forget(list(key))

    def count(self):
        self.entries += 1
        if self.entries > self.max_entries:
            raise ValueError("image exceeds the member count limit")

    def apply_layer(self, stream):
        self.start_layer()
        with tarfile.open(fileobj=stream, mode="r|") as layer:
            for member in layer:
                self.count()
                self.apply_member(layer, member)

    def apply_member(self, layer, member):
        parts = member_parts(member.name)
        if not parts:
            if not member.isdir():
                raise ValueError("the root entry is not a directory")
            return
        if any(part.startswith(WHITEOUT) for part in parts[:-1]):
            raise ValueError("whiteout used as a directory")
        base = parts[-1]
        if base == OPAQUE:
            if not member.isfile():
                raise ValueError("opaque marker is not a regular file")
            self.make_opaque(self.resolve(parts[:-1], create=True))
            return
        if base.startswith(WHITEOUT + WHITEOUT) or base in (WHITEOUT, WHITEOUT + ".", WHITEOUT + ".."):
            raise ValueError("unsupported whiteout name")
        if base.startswith(WHITEOUT):
            if not member.isfile():
                raise ValueError("whiteout is not a regular file")
            directory = self.resolve(parts[:-1], create=False)
            if directory is None:
                return
            target = directory + [base[len(WHITEOUT):]]
            key = tuple(target)
            if key in self.written or key in self.created or key in self.ancestors:
                raise ValueError("whiteout of an entry of its own layer")
            self.guard_replacement(target)
            self.remove(target)
            return
        if member.ischr() or member.isblk() or member.isfifo():
            self.skipped += 1
            return
        if member.issparse():
            raise ValueError("sparse layer member")
        if not (member.isreg() or member.isdir() or member.issym() or member.islnk()):
            raise ValueError("unsupported layer member type")
        directory = self.resolve(parts[:-1], create=True)
        target = directory + [base]
        mode = member.mode & 0o7777
        if mode & 0o6000:
            self.stripped += 1
            mode &= ~0o6000
        if not member.isdir():
            self.guard_replacement(target)
        if member.isreg():
            self.total_bytes += member.size
            if self.total_bytes > self.max_total_bytes:
                raise ValueError("image exceeds the extracted size limit")
        if member.issym():
            check_link_target(member.linkname, directory)
        source = None
        if member.islnk():
            source_parts = member_parts(member.linkname)
            if not source_parts:
                raise ValueError("hard link to the root")
            source_directory = self.resolve(source_parts[:-1], create=False)
            if source_directory is None:
                raise ValueError("hard link target not yet extracted")
            source = source_directory + [source_parts[-1]]
            if tuple(source) not in self.written:
                raise ValueError("hard link target not written earlier by this layer")
            if source == target:
                raise ValueError("hard link to itself")
        fd = self.open_dir(directory)
        try:
            try:
                existing = os.stat(base, dir_fd=fd, follow_symlinks=False)
            except FileNotFoundError:
                existing = None
            if member.isdir():
                if existing is None or not stat.S_ISDIR(existing.st_mode):
                    self.remove_at(fd, base)
                    self.forget(target)
                    os.mkdir(base, 0o700, dir_fd=fd)
                self.modes[tuple(target)] = mode | 0o700
            else:
                self.remove_at(fd, base)
                self.forget(target)
                if member.isreg():
                    out = os.open(base, FILE_FLAGS, 0o600, dir_fd=fd)
                    try:
                        data = layer.extractfile(member)
                        copied = 0
                        for block in iter(lambda: data.read(CHUNK), b""):
                            _write_all(out, block)
                            copied += len(block)
                        if copied != member.size:
                            raise ValueError("truncated layer member")
                        os.fchmod(out, mode)
                    finally:
                        os.close(out)
                elif member.issym():
                    os.symlink(member.linkname, base, dir_fd=fd)
                else:
                    source_fd = self.open_dir(source[:-1])
                    try:
                        if not stat.S_ISREG(os.stat(source[-1], dir_fd=source_fd, follow_symlinks=False).st_mode):
                            raise ValueError("hard link target is not a regular file")
                        os.link(source[-1], base, src_dir_fd=source_fd, dst_dir_fd=fd, follow_symlinks=False)
                    finally:
                        os.close(source_fd)
        finally:
            os.close(fd)
        self.note(target)

    def finish(self):
        for parts, mode in self.modes.items():
            try:
                fd = self.open_dir(parts)
            except OSError:
                continue         # replaced by a non-directory later; never followed
            try:
                os.fchmod(fd, mode)
            finally:
                os.close(fd)
        os.fchmod(self.fd, 0o755)

    def sha256(self, name):
        parts = member_parts(name.lstrip("/"))
        directory = self.resolve(parts[:-1], create=False) if parts else None
        if directory is None:
            raise ValueError("no such file in the rootfs: " + name)
        fd = self.open_dir(directory)
        try:
            try:
                descriptor = os.open(parts[-1], READ_FLAGS, dir_fd=fd)
            except OSError as error:
                raise ValueError("not a readable regular file in the rootfs: " + name) from error
        finally:
            os.close(fd)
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


def assemble_rootfs(archive_path, manifest_digest, output, expect_layers=None, hashes=(),
                    max_layer_bytes=MAX_LAYER_BYTES, max_total_bytes=MAX_TOTAL_BYTES, max_entries=MAX_ENTRIES):
    if not DIGEST.fullmatch(manifest_digest):
        raise ValueError("invalid manifest digest")
    if os.path.lexists(output):
        raise ValueError("output exists")
    archive = Archive(archive_path)
    try:
        layers = image_layers(archive, manifest_digest)
        if expect_layers is not None and len(layers) != expect_layers:
            raise ValueError("image has %d layers, expected %d" % (len(layers), expect_layers))
        rootfs = Rootfs(output, max_total_bytes, max_entries)
        try:
            for descriptor, diff_id, compressed in layers:
                blob = HashingReader(archive.tar.extractfile(archive.member(descriptor["digest"], descriptor["size"])))
                raw = HashingReader(gzip.GzipFile(fileobj=blob, mode="rb") if compressed else blob, max_layer_bytes)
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
            rootfs.close()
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
    parser.add_argument("--max-layer-bytes", type=int, default=MAX_LAYER_BYTES,
                        help="uncompressed bytes per layer (default %(default)s)")
    parser.add_argument("--max-total-bytes", type=int, default=MAX_TOTAL_BYTES,
                        help="bytes of extracted files over all layers (default %(default)s)")
    parser.add_argument("--max-entries", type=int, default=MAX_ENTRIES,
                        help="layer members over all layers (default %(default)s)")
    args = parser.parse_args(argv)
    os.umask(0o077)
    try:
        result = assemble_rootfs(args.archive, args.manifest, args.output, args.expect_layers, args.sha256,
                                 args.max_layer_bytes, args.max_total_bytes, args.max_entries)
    except (OSError, ValueError, EOFError, KeyError, TypeError, tarfile.TarError, gzip.BadGzipFile) as error:
        print("FAIL: assemble_rootfs: %s: %s (output incomplete; do not use it)"
              % (type(error).__name__, error), file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
