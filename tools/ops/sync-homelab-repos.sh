#!/usr/bin/env bash
# Operator script run on the Proxmox VE host to sync GitHub repositories into
# Controller and optional K3s VM bare mirrors (--mirrors-only) or perform a full
# refresh of both bare mirrors and the K3s worker OCI image via refresh-worker-image.sh.
set -euo pipefail

REPO_NAME="WilliamLi0623/agent-homelab"
EXTRA_REPOS=()
REF_NAME="main"
CONTROLLER_CTID="210"
K3S_VMID=""
PVE_BIND_IP="192.0.2.10"
SERVE_PORT="18898"
LOCK_FILE="/tmp/homelab-repo-sync.lock"
MIRRORS_ONLY=0
REFRESH_SCRIPT="/usr/local/sbin/refresh-worker-image.sh"
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: sync-homelab-repos.sh [options]

Options:
  --repo OWNER/REPO         Primary repository slug (default: WilliamLi0623/agent-homelab)
  --extra-repo OWNER/REPO   Repeatable secondary repository slug to sync
  --ref REF                 Branch name to sync (default: main)
  --controller-ctid CTID    Proxmox LXC ID for Controller (default: 210)
  --k3s-vmid VMID           Proxmox VMID for KVM K3s worker VM (synced in --mirrors-only or passed to refresh script)
  --pve-bind-ip IP          Proxmox bridge IP used when serving bundles or worker image (default: 192.0.2.10)
  --serve-port PORT         Ephemeral HTTP port on PVE host for --mirrors-only VM sync (default: 18898)
  --lock-file PATH          Non-blocking flock path preventing overlapping sync runs (default: /tmp/homelab-repo-sync.lock)
  --mirrors-only            Incrementally sync /opt/codex-repositories/*.git on Controller LXC (and K3s VM when --k3s-vmid is set) without rebuilding OCI image
  --refresh-script PATH     Path to refresh-worker-image.sh (default: /usr/local/sbin/refresh-worker-image.sh)
  --dry-run                 Validate options and print planned commands without cloning or modifying guests
  -h, --help                Show this help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --repo) REPO_NAME="${2:?}"; shift 2 ;;
    --extra-repo) EXTRA_REPOS+=("${2:?}"); shift 2 ;;
    --ref) REF_NAME="${2:?}"; shift 2 ;;
    --controller-ctid) CONTROLLER_CTID="${2:?}"; shift 2 ;;
    --k3s-vmid) K3S_VMID="${2:?}"; shift 2 ;;
    --pve-bind-ip) PVE_BIND_IP="${2:?}"; shift 2 ;;
    --serve-port) SERVE_PORT="${2:?}"; shift 2 ;;
    --lock-file) LOCK_FILE="${2:?}"; shift 2 ;;
    --mirrors-only) MIRRORS_ONLY=1; shift ;;
    --refresh-script) REFRESH_SCRIPT="${2:?}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

# Accepts BRANCH or refs/heads/BRANCH. The name must follow the rules of
# git check-ref-format and may use only letters, digits and "._/-".
# Keep in step with refresh-worker-image.sh.
validate_ref() {
  local LC_ALL=C branch="${1#refs/heads/}"
  if [[ ! "$branch" =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]] ||
    [[ "$branch" == *..* || "$branch" == *//* || "$branch" == */.* || "$branch" == */ || "$branch" == *. ]] ||
    [[ "$branch/" == *.lock/* ]]; then
    printf 'invalid --ref: %q\n' "$1" >&2
    exit 2
  fi
}

validate_ref "$REF_NAME"
REF_NAME="${REF_NAME#refs/heads/}"

validate_slug() {
  local slug="$1"
  if [[ ! "$slug" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
    echo "invalid repository slug: $slug" >&2
    exit 2
  fi
}

if [[ ! "$SERVE_PORT" =~ ^[0-9]+$ ]] || [ "$SERVE_PORT" -lt 1024 ] || [ "$SERVE_PORT" -gt 65535 ]; then
  echo "invalid --serve-port: $SERVE_PORT (expected 1024-65535)" >&2
  exit 2
fi

validate_slug "$REPO_NAME"
for extra in "${EXTRA_REPOS[@]}"; do
  validate_slug "$extra"
done

repo_git_name() {
  printf '%s.git' "${1##*/}"
}

# Mirrors are named after the repository only, without its owner, so two
# repositories can claim one mirror. Refuse that before any guest is touched.
declare -A MIRROR_OWNERS=()
for slug in "$REPO_NAME" "${EXTRA_REPOS[@]}"; do
  mirror_name=$(repo_git_name "$slug")
  if [ -n "${MIRROR_OWNERS[${mirror_name,,}]:-}" ]; then
    echo "repositories ${MIRROR_OWNERS[${mirror_name,,}]} and ${slug} use the same mirror: ${mirror_name}" >&2
    exit 2
  fi
  MIRROR_OWNERS[${mirror_name,,}]="$slug"
done

if [ "$DRY_RUN" = "1" ]; then
  echo "[dry-run] primary repo=$REPO_NAME ref=refs/heads/$REF_NAME controller-ctid=$CONTROLLER_CTID mirrors-only=$MIRRORS_ONLY"
  for extra in "${EXTRA_REPOS[@]}"; do
    echo "[dry-run] extra repo=$extra mirror=$(repo_git_name "$extra")"
  done
  if [ "$MIRRORS_ONLY" = "1" ]; then
    echo "[dry-run] would fetch bundles into /opt/codex-repositories/*.git on CTID $CONTROLLER_CTID"
    if [ -n "$K3S_VMID" ]; then
      echo "[dry-run] would serve bundles on ${PVE_BIND_IP}:${SERVE_PORT} and fetch into /opt/codex-repositories/*.git on VM $K3S_VMID"
    fi
  else
    echo "[dry-run] would invoke $REFRESH_SCRIPT --repo $REPO_NAME --ref refs/heads/$REF_NAME --controller-ctid $CONTROLLER_CTID --pve-bind-ip $PVE_BIND_IP${K3S_VMID:+ --k3s-vmid $K3S_VMID}"
  fi
  exit 0
fi

if command -v flock >/dev/null 2>&1; then
  exec 9>"$LOCK_FILE"
  if ! flock -n 9; then
    echo "sync-homelab-repos: another sync holds ${LOCK_FILE}; skipping"
    exit 0
  fi
fi

WORK=$(mktemp -d /tmp/homelab-repo-sync.XXXXXX)
SRV_PID=""
cleanup() {
  if [ -n "$SRV_PID" ]; then
    kill "$SRV_PID" 2>/dev/null || true
    wait "$SRV_PID" 2>/dev/null || true
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

create_bundle() {
  local slug="$1"
  local label="$2"
  local bare="${WORK}/${label}.git"
  local bundle="${WORK}/${label}.bundle"
  # Callers use $(...), which does not inherit errexit.
  git clone --bare --single-branch --branch "$REF_NAME" "https://github.com/${slug}.git" "$bare" || return 1
  git -C "$bare" bundle create "$bundle" HEAD "refs/heads/${REF_NAME}" || return 1
  printf '%s' "$bundle"
}

PRIMARY_BUNDLE=$(create_bundle "$REPO_NAME" "primary")

if [ "$MIRRORS_ONLY" = "1" ]; then
  ALL_SLUGS=("$REPO_NAME")
  ALL_BUNDLES=("$PRIMARY_BUNDLE")
  for idx in "${!EXTRA_REPOS[@]}"; do
    extra="${EXTRA_REPOS[$idx]}"
    extra_bundle=$(create_bundle "$extra" "extra-$idx")
    ALL_SLUGS+=("$extra")
    ALL_BUNDLES+=("$extra_bundle")
  done

  sync_controller_mirror() {
    local slug="$1"
    local bundle="$2"
    local mirror_name
    mirror_name=$(repo_git_name "$slug")
    local remote_bundle="/tmp/sync-${mirror_name}.bundle"
    pct push "$CONTROLLER_CTID" "$bundle" "$remote_bundle" --perms 0600
    pct exec "$CONTROLLER_CTID" -- bash -s -- "$mirror_name" "$remote_bundle" "$REF_NAME" <<'EOF'
set -euo pipefail
MIRROR_NAME="$1"
BUNDLE="$2"
REF="$3"
trap 'rm -f "$BUNDLE"' EXIT
REPO_DIR="/opt/codex-repositories/${MIRROR_NAME}"
mkdir -p /opt/codex-repositories
if [ ! -d "${REPO_DIR}/objects" ]; then
  git init --bare --initial-branch="$REF" "$REPO_DIR"
fi
git -c gc.auto=0 -C "$REPO_DIR" fetch --update-head-ok "$BUNDLE" "refs/heads/${REF}:refs/heads/${REF}"
git -C "$REPO_DIR" fsck --no-dangling
EOF
    echo "Synced ${slug} (${REF_NAME}) -> LXC ${CONTROLLER_CTID}:/opt/codex-repositories/${mirror_name}"
  }

  for idx in "${!ALL_SLUGS[@]}"; do
    sync_controller_mirror "${ALL_SLUGS[$idx]}" "${ALL_BUNDLES[$idx]}"
  done

  if [ -n "$K3S_VMID" ]; then
    python3 -m http.server "$SERVE_PORT" --bind "$PVE_BIND_IP" --directory "$WORK" >/dev/null 2>&1 &
    SRV_PID=$!
    sleep 1
    FETCH_ORIGIN="http:""//${PVE_BIND_IP}:${SERVE_PORT}"
    # Values reach the VM as positional arguments, never as script text.
    VM_SCRIPT=$(cat <<'EOF'
set -euo pipefail
VMID="$1"
ORIGIN="$2"
REF="$3"
shift 3
trap 'rm -f /tmp/vm-sync-*.bundle' EXIT
mkdir -p /opt/codex-repositories
chmod 0755 /opt/codex-repositories
while [ $# -gt 0 ]; do
  SLUG="$1"
  BUNDLE_NAME="$2"
  BUNDLE_SHA="$3"
  MIRROR_NAME="$4"
  shift 4
  TMP_B="/tmp/vm-sync-${MIRROR_NAME}.bundle"
  REPO_DIR="/opt/codex-repositories/${MIRROR_NAME}"
  curl -fsS --max-time 60 "${ORIGIN}/${BUNDLE_NAME}" -o "$TMP_B"
  echo "${BUNDLE_SHA}  ${TMP_B}" | sha256sum -c
  if [ ! -d "$REPO_DIR/objects" ]; then
    git init --bare --initial-branch="$REF" "$REPO_DIR"
  fi
  git -c gc.auto=0 -C "$REPO_DIR" fetch --update-head-ok "$TMP_B" "refs/heads/${REF}:refs/heads/${REF}"
  git -C "$REPO_DIR" fsck --no-dangling
  chown -R root:root "$REPO_DIR"
  chmod 0755 "$REPO_DIR"
  rm -f "$TMP_B"
  echo "Synced ${SLUG} (${REF}) -> VM ${VMID}:${REPO_DIR}"
done
EOF
)
    VM_ARGS=("$K3S_VMID" "$FETCH_ORIGIN" "$REF_NAME")
    for idx in "${!ALL_SLUGS[@]}"; do
      slug="${ALL_SLUGS[$idx]}"
      bundle="${ALL_BUNDLES[$idx]}"
      bname="$(basename "$bundle")"
      bsha="$(sha256sum "$bundle" | awk '{print $1}')"
      mirror_name="$(repo_git_name "$slug")"
      VM_ARGS+=("$slug" "$bname" "$bsha" "$mirror_name")
    done
    QM_RES="$(qm guest exec "$K3S_VMID" --timeout 180 -- bash -c "$VM_SCRIPT" vm-sync "${VM_ARGS[@]}")"
    python3 - "$QM_RES" <<'PY'
import json, sys
d = json.loads(sys.argv[1])
if d.get("out-data"):
    sys.stdout.write(d["out-data"])
if d.get("err-data"):
    sys.stderr.write(d["err-data"])
sys.exit(int(d.get("exitcode", 1)))
PY
    kill "$SRV_PID" 2>/dev/null || true
    wait "$SRV_PID" 2>/dev/null || true
    SRV_PID=""
  fi
  exit 0
fi

if [ ! -x "$REFRESH_SCRIPT" ]; then
  echo "refresh script is not executable: $REFRESH_SCRIPT" >&2
  exit 1
fi

CMD=(
  "$REFRESH_SCRIPT"
  --bundle "$PRIMARY_BUNDLE"
  --repo "$REPO_NAME"
  --ref "refs/heads/${REF_NAME}"
  --controller-ctid "$CONTROLLER_CTID"
  --pve-bind-ip "$PVE_BIND_IP"
)
if [ -n "$K3S_VMID" ]; then
  CMD+=(--k3s-vmid "$K3S_VMID")
fi
for idx in "${!EXTRA_REPOS[@]}"; do
  extra="${EXTRA_REPOS[$idx]}"
  extra_bundle=$(create_bundle "$extra" "extra-$idx")
  CMD+=(--extra-bundle "${extra}=$(repo_git_name "$extra")=${extra_bundle}")
done

"${CMD[@]}"
