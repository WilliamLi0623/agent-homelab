#!/bin/bash -p
# Sourced only by the root-operated scripts in this directory.
set -euo pipefail
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
umask 077

die() { printf 'REFUSE: %s\n' "$1" >&2; exit 1; }
require_root() { (( EUID == 0 )) || die 'root required'; }

# Check every component, not only the leaf. No symlinks or writable parents.
# Root can intentionally change deployment configuration; jobs cannot.
trusted_path() {
    local item=$1 metadata owner mode
    [[ $item == /* && $item != *'/../'* && $item != *'/./'* ]] || die 'unsafe path'
    while :; do
        [[ ! -L $item ]] || die 'symlink in trusted path'
        metadata=$(stat -c '%u %a' -- "$item") || die 'cannot stat trusted path'
        read -r owner mode <<< "$metadata"
        [[ $owner == 0 && $mode =~ ^[0-7]{3,4}$ ]] || die 'path must be root-owned'
        (( (8#$mode & 0022) == 0 )) || die 'path must not be group/other writable'
        [[ $item != / ]] || break
        item=$(dirname -- "$item")
    done
}

service_name() { [[ $1 =~ ^[a-zA-Z0-9][a-zA-Z0-9_.@-]*\.service$ ]]; }
