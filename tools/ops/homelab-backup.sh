#!/usr/bin/env bash
# Proxmox host operator backup and disaster-recovery verification script for
# the Controller SQLite database, Git custody tree, and non-secret configs.
set -euo pipefail

CONTROLLER_CTID="210"
DEST_DIR="/var/backups/codex-homelab"
KEEP_DAYS="14"
VERIFY_RESTORE=0

usage() {
  cat <<'EOF'
Usage: homelab-backup.sh [options]

Options:
  --controller-ctid CTID  Proxmox LXC ID for Controller (default: 210)
  --dest-dir DIR          Backup destination directory on host (default: /var/backups/codex-homelab)
  --keep-days N           Delete backups older than N days (default: 14)
  --verify-restore        Extract backup to temp dir and verify SHA-256, SQLite integrity, and custody git fsck
  -h, --help              Show this help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --controller-ctid) CONTROLLER_CTID="${2:?}"; shift 2 ;;
    --dest-dir) DEST_DIR="${2:?}"; shift 2 ;;
    --keep-days) KEEP_DAYS="${2:?}"; shift 2 ;;
    --verify-restore) VERIFY_RESTORE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

mkdir -p "$DEST_DIR"
chmod 0700 "$DEST_DIR"

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
STAGE_DIR="$(mktemp -d "${DEST_DIR}/.staging-${STAMP}-XXXXXX")"
VERIFY_DIR=""
cleanup() {
  rm -rf "$STAGE_DIR"
  if [ -n "$VERIFY_DIR" ]; then
    rm -rf "$VERIFY_DIR"
  fi
}
trap cleanup EXIT

DB_STAGE="${STAGE_DIR}/controller.sqlite"
CUSTODY_TAR="${STAGE_DIR}/custody.tar.gz"
CFG_STAGE="${STAGE_DIR}/config-nonsecret"
mkdir -p "$CFG_STAGE"

echo "=== Backing up Controller LXC ${CONTROLLER_CTID} (${STAMP}) ==="
pct exec "$CONTROLLER_CTID" -- bash -s -- "$STAMP" <<'EOF' > "$DB_STAGE"
set -euo pipefail
STAMP="$1"
TMP_DB="/tmp/codex-controller-backup-${STAMP}-$$.sqlite"
trap 'rm -f "$TMP_DB"' EXIT
sqlite3 /var/lib/codex-controller/controller.sqlite ".backup '${TMP_DB}'"
cat "$TMP_DB"
EOF

pct exec "$CONTROLLER_CTID" -- tar --sort=name -czf - -C /var/lib/codex-controller custody > "$CUSTODY_TAR"

for fname in execution.json repository-policy.json worker-repository-policy.json principals.json; do
  if pct exec "$CONTROLLER_CTID" -- test -r "/etc/codex-controller/revival-20261110/${fname}"; then
    pct exec "$CONTROLLER_CTID" -- cat "/etc/codex-controller/revival-20261110/${fname}" > "${CFG_STAGE}/${fname}"
    chmod 0600 "${CFG_STAGE}/${fname}"
  fi
done

ARCHIVE_NAME="codex-homelab-${STAMP}.tar.gz"
ARCHIVE_PATH="${DEST_DIR}/${ARCHIVE_NAME}"
tar --sort=name -czf "$ARCHIVE_PATH" -C "$STAGE_DIR" controller.sqlite custody.tar.gz config-nonsecret
chmod 0600 "$ARCHIVE_PATH"
(
  cd "$DEST_DIR"
  sha256sum "$ARCHIVE_NAME" > "${ARCHIVE_NAME}.sha256"
  chmod 0600 "${ARCHIVE_NAME}.sha256"
)

find "$DEST_DIR" -maxdepth 1 -type f -name 'codex-homelab-*.tar.gz*' -mtime "+${KEEP_DAYS}" -delete

echo "backup_archive=${ARCHIVE_PATH}"
echo "backup_bytes=$(stat -c %s "$ARCHIVE_PATH")"

if [ "$VERIFY_RESTORE" -eq 1 ]; then
  echo "=== Verifying backup restore integrity ==="
  VERIFY_DIR="$(mktemp -d /tmp/codex-dr-verify-XXXXXX)"
  (cd "$DEST_DIR" && sha256sum -c "${ARCHIVE_NAME}.sha256")
  tar -xzf "$ARCHIVE_PATH" -C "$VERIFY_DIR"
  INTEGRITY="$(sqlite3 "${VERIFY_DIR}/controller.sqlite" 'PRAGMA integrity_check;')"
  echo "sqlite_integrity=${INTEGRITY}"
  if [ "$INTEGRITY" != "ok" ]; then
    echo "ERROR: SQLite integrity check failed: $INTEGRITY" >&2
    exit 1
  fi
  TASKS_COUNT="$(sqlite3 "${VERIFY_DIR}/controller.sqlite" 'SELECT count(*) FROM tasks;')"
  ATTEMPTS_COUNT="$(sqlite3 "${VERIFY_DIR}/controller.sqlite" 'SELECT count(*) FROM task_attempts;')"
  echo "restored_tasks=${TASKS_COUNT} restored_attempts=${ATTEMPTS_COUNT}"

  mkdir -p "${VERIFY_DIR}/custody-tree"
  tar -xzf "${VERIFY_DIR}/custody.tar.gz" -C "${VERIFY_DIR}/custody-tree"
  REPO_COUNT=0
  for repo in "${VERIFY_DIR}/custody-tree"/custody/*/repo.git; do
    [ -d "$repo" ] || continue
    git -C "$repo" fsck --full --strict >/dev/null
    REPO_COUNT=$((REPO_COUNT + 1))
  done
  echo "custody_repos_fsck_ok=${REPO_COUNT}"
fi
