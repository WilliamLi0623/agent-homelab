"""Read-only, value-free check of one ops.env file; standard library only.

This checks the leaf and its contents, not trusted ancestry, installed policy or
live readiness. validate_file returns the owner-check status (checked/skipped);
the CLI deliberately emits only its fixed result, even when run without root.
"""
import sys

# The CLI must remain read-only even when its caller omits python -B.
sys.dont_write_bytecode = True

import os
import re
import stat

from ops_config import INPUTS, ConfigError, absolute_path, validate_values

LAUNCHER_NAMES = tuple('HOMELAB_OPS_LAUNCH_' + key for key in ('USER', 'BINARY', 'TMPDIR'))
NAMES = INPUTS + LAUNCHER_NAMES
MAX_BYTES = 64 * 1024


class Refusal(ValueError):
    def __init__(self, category):
        self.category = category
        super().__init__(category)


def parse_env(data, names=NAMES):
    """FH-4, matching execenv.ParseEnv, including one optional terminal LF."""
    try:
        text = data.decode('utf-8')
    except UnicodeError:
        raise Refusal('parser') from None
    allowed = set(names)
    if len(allowed) != len(names) or any(re.fullmatch(r'[A-Z_][A-Z0-9_]*', n) is None for n in names):
        raise Refusal('parser')
    values = {}
    for line in text.removesuffix('\n').split('\n'):
        name, separator, value = line.partition('=')
        if (not separator or name not in allowed or name in values or not value or
                value.strip() != value or
                any(ord(c) < 32 or ord(c) > 126 or c in "\"'\\$`#" for c in value)):
            raise Refusal('parser')
        values[name] = value
    if set(values) != allowed:
        raise Refusal('parser')
    return values


def validate_bundle(values):
    try:
        # VM101 is fixed by the launcher, never selected by ops.env.
        validate_values({**{name: values[name] for name in INPUTS},
                         'HOMELAB_OPS_MCP_VM101_MAX_RUNS': '0'})
    except ConfigError:
        raise Refusal('values') from None
    try:
        if re.fullmatch(r'[a-z_][a-z0-9_-]{0,31}', values[LAUNCHER_NAMES[0]]) is None:
            raise ConfigError()
        for name in LAUNCHER_NAMES[1:]:
            if str(absolute_path(values[name])) == '/':
                raise ConfigError()
    except ConfigError:
        raise Refusal('launcher') from None


def file_metadata(info):
    return (info.st_dev, info.st_ino, info.st_mode, info.st_nlink, info.st_uid,
            info.st_gid, info.st_size, info.st_mtime_ns, info.st_ctime_ns)


def validate_file(path):
    """Use one no-follow descriptor for metadata and a bounded read; no writes."""
    owner_check = 'checked' if os.geteuid() == 0 else 'skipped'
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC)
        try:
            before = os.fstat(fd)
            if not stat.S_ISREG(before.st_mode):
                raise Refusal('type')
            if stat.S_IMODE(before.st_mode) != 0o600:
                raise Refusal('mode')
            if before.st_nlink != 1:
                raise Refusal('nlink')
            if owner_check == 'checked' and (before.st_uid != 0 or before.st_gid != 0):
                raise Refusal('owner')
            if before.st_size > MAX_BYTES:
                raise Refusal('size')
            data = bytearray()
            while len(data) <= MAX_BYTES:
                block = os.read(fd, MAX_BYTES + 1 - len(data))
                if not block:
                    break
                data.extend(block)
            if len(data) > MAX_BYTES:
                raise Refusal('size')
            if file_metadata(before) != file_metadata(os.fstat(fd)) or len(data) != before.st_size:
                raise Refusal('file')
        finally:
            os.close(fd)
    except (OSError, ValueError) as error:
        if isinstance(error, Refusal):
            raise
        raise Refusal('file') from None
    validate_bundle(parse_env(data))
    return owner_check


def main(args=None):
    args = sys.argv[1:] if args is None else args
    try:
        if len(args) != 1:
            raise Refusal('arguments')
        validate_file(args[0])
    except Refusal as error:
        print('ops.env: refused ' + error.category)
        return 1
    print('ops.env: ok')
    return 0


if __name__ == '__main__':
    sys.exit(main())
