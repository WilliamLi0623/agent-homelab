#!/usr/bin/env bash
# Operator script run on the Proxmox VE host to sync GitHub repositories into
# Controller bare mirrors (--mirrors-only) or perform a full refresh of both
# bare mirrors and the K3s worker OCI image via refresh-worker-image.sh.
set -euo pipefail

REPO_NAME="WilliamLi0623/agent-homelab"
EXTRA_REPOS=()
REF_NAME="main"
CONTROLLER_CTID="210"
K3S_VMID=""
PVE_BIND_IP="192.0.2.10"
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
  --k3s-vmid VMID           Proxmox VMID for KVM K3s worker VM (passed to refresh script)
  --pve-bind-ip IP          Proxmox bridge IP used when serving worker image (default: 192.0.2.10)
  --mirrors-only            Sync /opt/codex-repositories/*.git on Controller LXC without rebuilding OCI image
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
    --mirrors-only) MIRRORS_ONLY=1; shift ;;
    --refresh-script) REFRESH_SCRIPT="${2:?}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

REF_NAME="${REF_NAME#refs/heads/}"

validate_slug() {
  local slug="$1"
  if [[ ! "$slug" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
    echo "invalid repository slug: $slug" >&2
    exit 2
  fi
}

validate_slug "$REPO_NAME"
for extra in "${EXTRA_REPOS[@]}"; do
  validate_slug "$extra"
done

repo_git_name() {
  printf '%s.git' "${1##*/}"
}

if [ "$DRY_RUN" = "1" ]; then
  echo "[dry-run] primary repo=$REPO_NAME ref=refs/heads/$REF_NAME controller-ctid=$CONTROLLER_CTID mirrors-only=$MIRRORS_ONLY"
  for extra in "${EXTRA_REPOS[@]}"; do
    echo "[dry-run] extra repo=$extra mirror=$(repo_git_name "$extra")"
  done
  if [ "$MIRRORS_ONLY" = "1" ]; then
    echo "[dry-run] would fetch bundles into /opt/codex-repositories/*.git on CTID $CONTROLLER_CTID"
  else
    echo "[dry-run] would invoke $REFRESH_SCRIPT --repo $REPO_NAME --ref refs/heads/$REF_NAME --controller-ctid $CONTROLLER_CTID --pve-bind-ip $PVE_BIND_IP${K3S_VMID:+ --k3s-vmid $K3S_VMID}"
  fi
  exit 0
fi

WORK=$(mktemp -d /tmp/homelab-repo-sync.XXXXXX)
trap 'rm -rf "$WORK"' EXIT

create_bundle() {
  local slug="$1"
  local label="$2"
  local bare="${WORK}/${label}.git"
  local bundle="${WORK}/${label}.bundle"
  git clone --bare --single-branch --branch "$REF_NAME" "https://github.com/${slug}.git" "$bare"
  git -C "$bare" bundle create "$bundle" HEAD "refs/heads/${REF_NAME}"
  printf '%s' "$bundle"
}

PRIMARY_BUNDLE=$(create_bundle "$REPO_NAME" "primary")

if [ "$MIRRORS_ONLY" = "1" ]; then
  sync_mirror() {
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
git -C "/opt/codex-repositories/${MIRROR_NAME}" fetch "$BUNDLE" "refs/heads/${REF}:refs/heads/${REF}"
git -C "/opt/codex-repositories/${MIRROR_NAME}" fsck --no-dangling
EOF
    echo "Synced ${slug} (${REF_NAME}) -> LXC ${CONTROLLER_CTID}:/opt/codex-repositories/${mirror_name}"
  }

  sync_mirror "$REPO_NAME" "$PRIMARY_BUNDLE"
  for idx in "${!EXTRA_REPOS[@]}"; do
    extra="${EXTRA_REPOS[$idx]}"
    extra_bundle=$(create_bundle "$extra" "extra-$idx")
    sync_mirror "$extra" "$extra_bundle"
  done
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
