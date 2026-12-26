#!/usr/bin/env bash
# Operator script run on the Proxmox host to refresh the K3s worker OCI image,
# update Controller host CLIs (codex-publish, codex-custody), run offline gates,
# import into containerd, and switch KUBERNETES_WORKER_IMAGE cleanly.
set -euo pipefail

BASE_DIR="/pool/workerimg-base"
OUT_DIR="/pool/workerimg-current"
BUNDLE_PATH=""
REPO_NAME="WilliamLi0623/agent-homelab"
REF_NAME="refs/heads/main"
CONTROLLER_CTID="210"
BUILD_CTID="230"
K3S_HOST="ubuntu@192.0.2.20"
K3S_IDENTITY=""
K3S_VMID=""
PVE_BIND_IP="192.0.2.10"
SERVE_PORT="18899"
GIT_VERSION="2.56.1"
POLICY_FILE=""
ADD_REPO=""
ADD_REPO_LOCATION=""
EXTRA_BUNDLES=()
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: refresh-worker-image.sh [options]

Options:
  --bundle PATH            Git bundle containing target ref (required unless --add-repo only)
  --repo OWNER/REPO        Repository slug (default: WilliamLi0623/agent-homelab)
  --ref REF                Git ref to publish to worker mirror (default: refs/heads/main)
  --base-dir DIR           Directory holding base-image.tar, git-layer.tar, worker-repository-policy.json
  --out-dir DIR            Directory for output archive & manifest metadata
  --controller-ctid CTID   Proxmox LXC ID for Controller (default: 210)
  --build-ctid CTID        Proxmox LXC ID for build guest (default: 230)
  --k3s-host USER@IP               SSH target for KVM K3s worker VM (default: ubuntu@192.0.2.20)
  --ssh-key PATH                   Optional SSH private key path for K3s VM
  --k3s-vmid VMID                  Proxmox VMID for KVM K3s worker VM (uses qm guest exec)
  --pve-bind-ip IP                 Proxmox vmbr0 IP used to stream OCI archive (default: 192.0.2.10)
  --serve-port PORT                Ephemeral HTTP port on PVE host (default: 18899)
  --add-repo OWNER/REPO            Optional second repository slug to register in --policy-file
  --add-repo-location DIR          Bare mirror path on host/worker for --add-repo
  --policy-file PATH               Repository policy JSON path updated when --add-repo is set
  --extra-bundle SLUG=DIR=BUNDLE   Repeatable extra repo mirror bundle to embed & self-test
  --dry-run                Validate prerequisites and inputs without modifying guests
  -h, --help               Show this help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --bundle) BUNDLE_PATH="${2:?}"; shift 2 ;;
    --repo) REPO_NAME="${2:?}"; shift 2 ;;
    --ref) REF_NAME="${2:?}"; shift 2 ;;
    --base-dir) BASE_DIR="${2:?}"; shift 2 ;;
    --out-dir) OUT_DIR="${2:?}"; shift 2 ;;
    --controller-ctid) CONTROLLER_CTID="${2:?}"; shift 2 ;;
    --build-ctid) BUILD_CTID="${2:?}"; shift 2 ;;
    --k3s-host) K3S_HOST="${2:?}"; shift 2 ;;
    --ssh-key) K3S_IDENTITY="${2:?}"; shift 2 ;;
    --k3s-vmid) K3S_VMID="${2:?}"; shift 2 ;;
    --pve-bind-ip) PVE_BIND_IP="${2:?}"; shift 2 ;;
    --serve-port) SERVE_PORT="${2:?}"; shift 2 ;;
    --add-repo) ADD_REPO="${2:?}"; shift 2 ;;
    --add-repo-location) ADD_REPO_LOCATION="${2:?}"; shift 2 ;;
    --policy-file) POLICY_FILE="${2:?}"; shift 2 ;;
    --extra-bundle) EXTRA_BUNDLES+=("${2:?}"); shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

# Accepts BRANCH or refs/heads/BRANCH. The name must follow the rules of
# git check-ref-format and may use only letters, digits and "._/-". Checked
# in bash because this script does not otherwise need git on the Proxmox host.
# Keep in step with sync-homelab-repos.sh.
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

# The primary repository always uses agent-homelab.git. An extra repository with
# the same mirror directory as another one would be fetched into its history.
declare -A MIRROR_OWNERS=([agent-homelab.git]="$REPO_NAME")
for spec in "${EXTRA_BUNDLES[@]}"; do
  E_SLUG="${spec%%=*}"
  E_REST="${spec#*=}"
  E_DIR="${E_REST%%=*}"
  if [ -z "$E_SLUG" ] || [[ ! "$E_DIR" =~ ^[A-Za-z0-9_-][A-Za-z0-9._-]*\.git$ ]]; then
    printf 'invalid --extra-bundle: %q (expected SLUG=NAME.git=BUNDLE)\n' "$spec" >&2
    exit 2
  fi
  if [ -n "${MIRROR_OWNERS[${E_DIR,,}]:-}" ]; then
    printf 'repositories %q and %q use the same mirror: %s\n' "${MIRROR_OWNERS[${E_DIR,,}]}" "$E_SLUG" "$E_DIR" >&2
    exit 2
  fi
  MIRROR_OWNERS[${E_DIR,,}]="$E_SLUG"
done

for req in base-image.tar git-layer.tar worker-repository-policy.json; do
  if [ ! -r "${BASE_DIR}/${req}" ]; then
    echo "missing base artifact: ${BASE_DIR}/${req}" >&2
    exit 1
  fi
done

if [ -n "$ADD_REPO" ]; then
  if [ -z "$POLICY_FILE" ] || [ -z "$ADD_REPO_LOCATION" ]; then
    echo "--add-repo requires --policy-file and --add-repo-location" >&2
    exit 2
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    echo "[dry-run] would register repository ${ADD_REPO} -> ${ADD_REPO_LOCATION} in ${POLICY_FILE}"
  else
    python3 - "$POLICY_FILE" "$ADD_REPO" "$ADD_REPO_LOCATION" <<'PY'
import json, os, sys
path, repo, location = sys.argv[1:4]
with open(path, "r", encoding="utf-8") as f:
    data = json.load(f)
repos = data.setdefault("Repositories", {})
repos[repo] = {"Transport": "file", "Location": location, "AllowFile": True}
tmp = path + ".tmp"
with open(tmp, "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2)
    f.write("\n")
os.chmod(tmp, 0o600)
os.replace(tmp, path)
print(f"updated {path}: added {repo}")
PY
  fi
  if [ -z "$BUNDLE_PATH" ]; then
    exit 0
  fi
fi

if [ -z "$BUNDLE_PATH" ] || [ ! -r "$BUNDLE_PATH" ]; then
  echo "--bundle PATH is required and must be readable" >&2
  exit 1
fi

BASE_ARCHIVE_DIGEST="sha256:$(python3 -c '
import json, tarfile, sys
with tarfile.open(sys.argv[1], "r:") as t:
    idx = json.loads(t.extractfile("index.json").read())
    print(idx["manifests"][0]["digest"].split(":", 1)[1])
' "${BASE_DIR}/base-image.tar")"
GIT_LAYER_SHA="$(sha256sum "${BASE_DIR}/git-layer.tar" | awk '{print $1}')"

if [ "$DRY_RUN" -eq 1 ]; then
  echo "[dry-run] base_dir=${BASE_DIR} base_manifest=${BASE_ARCHIVE_DIGEST} git_layer=${GIT_LAYER_SHA}"
  echo "[dry-run] bundle=${BUNDLE_PATH} repo=${REPO_NAME} ref=${REF_NAME}"
  echo "[dry-run] controller_ct=${CONTROLLER_CTID} build_ct=${BUILD_CTID} k3s_host=${K3S_HOST} pve_bind_ip=${PVE_BIND_IP}:${SERVE_PORT}"
  exit 0
fi

mkdir -p "$OUT_DIR"
chmod 0700 "$OUT_DIR"
WORK_DIR="/tmp/workerimg-refresh-$$"
cleanup() {
  pct exec "$BUILD_CTID" -- rm -rf "$WORK_DIR" >/dev/null 2>&1 || true
  pct exec "$CONTROLLER_CTID" -- rm -f "/tmp/refresh-main-$$.bundle" >/dev/null 2>&1 || true
}
trap cleanup EXIT

pct exec "$BUILD_CTID" -- mkdir -p "$WORK_DIR"
pct push "$BUILD_CTID" "$BUNDLE_PATH" "${WORK_DIR}/main.bundle" --perms 0644
pct push "$BUILD_CTID" "${BASE_DIR}/base-image.tar" "${WORK_DIR}/base-image.tar" --perms 0644
pct push "$BUILD_CTID" "${BASE_DIR}/git-layer.tar" "${WORK_DIR}/git-layer.tar" --perms 0644
pct push "$BUILD_CTID" "${BASE_DIR}/worker-repository-policy.json" "${WORK_DIR}/policy.json" --user 0 --group 0 --perms 0600

EXTRA_SPEC_FILE="/tmp/workerimg-extra-$$.list"
: > "$EXTRA_SPEC_FILE"
EXTRA_IDX=0
for spec in "${EXTRA_BUNDLES[@]}"; do
  EXTRA_IDX=$((EXTRA_IDX + 1))
  E_SLUG="${spec%%=*}"
  E_REST="${spec#*=}"
  E_DIR="${E_REST%%=*}"
  E_BUNDLE="${E_REST#*=}"
  if [ -z "$E_SLUG" ] || [ -z "$E_DIR" ] || [ ! -r "$E_BUNDLE" ]; then
    echo "invalid --extra-bundle: $spec" >&2
    exit 2
  fi
  pct push "$BUILD_CTID" "$E_BUNDLE" "${WORK_DIR}/extra-${EXTRA_IDX}.bundle" --perms 0644
  printf '%s\t%s\t%s\n' "$E_SLUG" "$E_DIR" "${WORK_DIR}/extra-${EXTRA_IDX}.bundle" >> "$EXTRA_SPEC_FILE"
  pct push "$CONTROLLER_CTID" "$E_BUNDLE" "/tmp/refresh-extra-${EXTRA_IDX}-$$.bundle" --perms 0644
  pct exec "$CONTROLLER_CTID" -- bash -s -- "/tmp/refresh-extra-${EXTRA_IDX}-$$.bundle" "/opt/codex-repositories/${E_DIR}" "$REF_NAME" <<'ECMD'
set -euo pipefail
BUNDLE="$1"; DEST="$2"; REF="$3"
if [ ! -d "$DEST" ]; then
  git clone --bare "$BUNDLE" "$DEST"
  chmod 0700 "$DEST"
  rm -rf "$DEST/hooks"
else
  git -C "$DEST" fetch "$BUNDLE" "${REF}:${REF}"
fi
rm -f "$BUNDLE"
ECMD
done
pct push "$BUILD_CTID" "$EXTRA_SPEC_FILE" "${WORK_DIR}/extra.list" --perms 0644
rm -f "$EXTRA_SPEC_FILE"

pct exec "$BUILD_CTID" -- bash -s -- "$WORK_DIR" "$REF_NAME" "$BASE_ARCHIVE_DIGEST" "$GIT_LAYER_SHA" "$GIT_VERSION" "$REPO_NAME" <<'EOF'
set -euo pipefail
export PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
WORK_DIR="$1"
REF_NAME="$2"
BASE_MANIFEST="$3"
GIT_SHA="$4"
GIT_VER="$5"
REPO_NAME="$6"
BRANCH_SHORT="${REF_NAME#refs/heads/}"

cd "$WORK_DIR"
git clone --branch "$BRANCH_SHORT" "$WORK_DIR/main.bundle" "$WORK_DIR/src"
HEAD="$(git -C "$WORK_DIR/src" rev-parse HEAD)"
SHORT_HEAD="${HEAD:0:7}"

cd "$WORK_DIR/src"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK_DIR/codex-agentd" ./cmd/agentd
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK_DIR/codex-publish" ./cmd/codex-publish
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$WORK_DIR/codex-custody" ./cmd/codex-custody
AGENTD_SHA="$(sha256sum "$WORK_DIR/codex-agentd" | awk '{print $1}')"

cd "$WORK_DIR"
git clone --bare --branch "$BRANCH_SHORT" --single-branch "$WORK_DIR/src" "$WORK_DIR/mirror.git"
rm -rf "$WORK_DIR/mirror.git/hooks" "$WORK_DIR/mirror.git/FETCH_HEAD" "$WORK_DIR/mirror.git/objects/info" "$WORK_DIR/mirror.git/packed-refs" "$WORK_DIR/mirror.git/refs/tags"
git -C "$WORK_DIR/mirror.git" update-ref refs/heads/main "$HEAD"
printf 'ref: refs/heads/main\n' > "$WORK_DIR/mirror.git/HEAD"
find "$WORK_DIR/mirror.git/objects/pack" -type f ! -name '*.pack' ! -name '*.idx' -delete
git -C "$WORK_DIR/mirror.git" fsck --full

EXTRA_LAYER_ARGS=()
EXTRA_DERIVE_ARGS=()
SELF_TEST_TARGETS=("${REPO_NAME}	${HEAD}")
EXTRA_NUM=0
while IFS=$'\t' read -r e_slug e_dir e_bundle; do
  [ -z "$e_slug" ] && continue
  EXTRA_NUM=$((EXTRA_NUM + 1))
  git clone --branch "$BRANCH_SHORT" "$e_bundle" "${WORK_DIR}/extra-src-${EXTRA_NUM}"
  E_HEAD="$(git -C "${WORK_DIR}/extra-src-${EXTRA_NUM}" rev-parse HEAD)"
  git clone --bare --branch "$BRANCH_SHORT" --single-branch "${WORK_DIR}/extra-src-${EXTRA_NUM}" "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git"
  rm -rf "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/hooks" "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/FETCH_HEAD" "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/objects/info" "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/packed-refs" "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/refs/tags"
  git -C "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git" update-ref refs/heads/main "$E_HEAD"
  printf 'ref: refs/heads/main\n' > "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/HEAD"
  find "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git/objects/pack" -type f ! -name '*.pack' ! -name '*.idx' -delete
  git -C "${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git" fsck --full
  EXTRA_LAYER_ARGS+=(--extra-source "${e_dir}=${WORK_DIR}/extra-mirror-${EXTRA_NUM}.git:${E_HEAD}")
  EXTRA_DERIVE_ARGS+=(--extra-source "${e_dir}=${E_HEAD}")
  SELF_TEST_TARGETS+=("${e_slug}	${E_HEAD}")
done < "$WORK_DIR/extra.list"

python3 "$WORK_DIR/src/tools/provisioning/worker_image_layers.py" worker \
  --agentd "$WORK_DIR/codex-agentd" \
  --agentd-sha256 "$AGENTD_SHA" \
  --source "$WORK_DIR/mirror.git" \
  --source-commit "$HEAD" \
  --goroot /usr/local/go \
  "${EXTRA_LAYER_ARGS[@]}" \
  --output "$WORK_DIR/worker-layer.tar"

python3 "$WORK_DIR/src/tools/provisioning/worker_image_derive.py" \
  --base "$WORK_DIR/base-image.tar" \
  --base-manifest "$BASE_MANIFEST" \
  --layer "$WORK_DIR/worker-layer.tar" \
  --output "$WORK_DIR/worker-image.tar" \
  --reference "localhost/codex-worker:main-${SHORT_HEAD}-go1275-git2561" \
  --agentd-sha256 "$AGENTD_SHA" \
  --source-commit "$HEAD" \
  "${EXTRA_DERIVE_ARGS[@]}" \
  --git-layer "$WORK_DIR/git-layer.tar" \
  --git-layer-sha256 "$GIT_SHA" \
  --git-version "$GIT_VER" | tee "$WORK_DIR/derive.json"

MANIFEST="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["manifest"])' "$WORK_DIR/derive.json")"
REFERENCE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["reference"])' "$WORK_DIR/derive.json")"
python3 "$WORK_DIR/src/tools/provisioning/worker_image_rootfs.py" \
  --archive "$WORK_DIR/worker-image.tar" \
  --manifest "$MANIFEST" \
  --output "$WORK_DIR/rootfs" \
  --expect-layers 14 \
  --sha256 usr/local/bin/codex-agentd >/dev/null

test ! -e "$WORK_DIR/rootfs/usr/local/bin/codex-publish"
test ! -e "$WORK_DIR/rootfs/usr/local/bin/codex-custody"
for target in "${SELF_TEST_TARGETS[@]}"; do
  t_repo="${target%%	*}"
  t_commit="${target#*	}"
  for i in 1 2 3; do
    bwrap --ro-bind "$WORK_DIR/rootfs" / --dev /dev --proc /proc --tmpfs /tmp \
      --tmpfs /run --ro-bind "$WORK_DIR/policy.json" /run/policy.json \
      --perms 0700 --tmpfs /var/lib/codex-worker/source \
      --setenv PATH /usr/bin:/bin \
      --setenv HOMELAB_LEGACY_EXECUTABLE_UNFREEZE owner-break-glass-retained-line \
      --unshare-pid --die-with-parent \
      /usr/local/bin/codex-agentd \
        -self-test-source /run/policy.json \
        -self-test-repository "$t_repo" \
        -self-test-commit "$t_commit"
  done
done
printf '%s\n' "$HEAD" > "$WORK_DIR/head.txt"
printf '%s\n' "$MANIFEST" > "$WORK_DIR/manifest.txt"
printf '%s\n' "$REFERENCE" > "$WORK_DIR/reference.txt"
EOF

pct pull "$BUILD_CTID" "${WORK_DIR}/worker-image.tar" "${OUT_DIR}/worker-image.tar"
pct pull "$BUILD_CTID" "${WORK_DIR}/derive.json" "${OUT_DIR}/derive.json"
pct pull "$BUILD_CTID" "${WORK_DIR}/codex-publish" "${OUT_DIR}/codex-publish"
pct pull "$BUILD_CTID" "${WORK_DIR}/codex-custody" "${OUT_DIR}/codex-custody"
HEAD_SHA="$(pct exec "$BUILD_CTID" -- cat "${WORK_DIR}/head.txt")"
MANIFEST_DIGEST="$(pct exec "$BUILD_CTID" -- cat "${WORK_DIR}/manifest.txt")"
IMAGE_REF="$(pct exec "$BUILD_CTID" -- cat "${WORK_DIR}/reference.txt")"
TAR_SHA="$(sha256sum "${OUT_DIR}/worker-image.tar" | awk '{print $1}')"

pct push "$CONTROLLER_CTID" "$BUNDLE_PATH" "/tmp/refresh-main-$$.bundle" --perms 0644
pct exec "$CONTROLLER_CTID" -- bash -s -- "/tmp/refresh-main-$$.bundle" "$REF_NAME" <<'EOF'
set -euo pipefail
BUNDLE="$1"; REF="$2"
git -C /opt/codex-repositories/agent-homelab.git fetch "$BUNDLE" "${REF}:${REF}"
rm -f "$BUNDLE"
EOF
pct exec "$CONTROLLER_CTID" -- mkdir -p "/usr/local/libexec/codex-controller-revival/${HEAD_SHA}/bin"
pct push "$CONTROLLER_CTID" "${OUT_DIR}/codex-publish" "/usr/local/libexec/codex-controller-revival/${HEAD_SHA}/bin/codex-publish" --user 0 --group 0 --perms 0755
pct push "$CONTROLLER_CTID" "${OUT_DIR}/codex-custody" "/usr/local/libexec/codex-controller-revival/${HEAD_SHA}/bin/codex-custody" --user 0 --group 0 --perms 0755
pct exec "$CONTROLLER_CTID" -- ln -sfn "/usr/local/libexec/codex-controller-revival/${HEAD_SHA}/bin/codex-publish" /usr/local/bin/codex-publish
pct exec "$CONTROLLER_CTID" -- ln -sfn "/usr/local/libexec/codex-controller-revival/${HEAD_SHA}/bin/codex-custody" /usr/local/bin/codex-custody

python3 - "$OUT_DIR" "$PVE_BIND_IP" "$SERVE_PORT" <<'PY' &
import http.server, os, sys, threading, time
os.chdir(sys.argv[1])
class H(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/worker-image.tar":
            self.send_error(404); return
        super().do_GET()
        threading.Thread(target=lambda: (time.sleep(1.0), os._exit(0)), daemon=True).start()
srv = http.server.HTTPServer((sys.argv[2], int(sys.argv[3])), H)
threading.Thread(target=lambda: (time.sleep(120), os._exit(2)), daemon=True).start()
srv.serve_forever()
PY
SRV_PID=$!
sleep 1

FETCH_ORIGIN="http:""//${PVE_BIND_IP}:${SERVE_PORT}"
# Values reach the worker VM as positional arguments, never as script text.
K3S_IMPORT_SCRIPT=$(cat <<'EOF'
set -euo pipefail
  ORIGIN="$1"; TAR_SHA="$2"; IMAGE_REF="$3"; IMAGE_PIN="localhost/codex-worker@$4"
  curl -fsS --max-time 60 "${ORIGIN}/worker-image.tar" -o /tmp/worker-image-refresh.tar
  echo "${TAR_SHA}  /tmp/worker-image-refresh.tar" | sha256sum -c
  sudo k3s ctr -n k8s.io images import --all-platforms /tmp/worker-image-refresh.tar
  rm -f /tmp/worker-image-refresh.tar
  sudo k3s ctr -n k8s.io images tag --force "$IMAGE_REF" "$IMAGE_PIN"
  sudo k3s crictl inspecti "$IMAGE_PIN" >/dev/null
EOF
)
K3S_IMPORT_CMD=(bash -c "$K3S_IMPORT_SCRIPT" worker-image-import "$FETCH_ORIGIN" "$TAR_SHA" "$IMAGE_REF" "$MANIFEST_DIGEST")

if [ -n "$K3S_VMID" ]; then
  QM_RES="$(qm guest exec "$K3S_VMID" --timeout 180 -- "${K3S_IMPORT_CMD[@]}")"
  python3 - "$QM_RES" <<'PY'
import json, sys
d = json.loads(sys.argv[1])
if d.get("out-data"): sys.stdout.write(d["out-data"])
if d.get("err-data"): sys.stderr.write(d["err-data"])
sys.exit(int(d.get("exitcode", 1)))
PY
else
  SSH_OPTS=(-o BatchMode=yes)
  if [ -n "$K3S_IDENTITY" ]; then
    SSH_OPTS+=(-i "$K3S_IDENTITY")
  fi
  # ssh joins its arguments into one line for the remote shell, so quote each one.
  ssh "${SSH_OPTS[@]}" "$K3S_HOST" "$(printf '%q ' "${K3S_IMPORT_CMD[@]}")"
fi
wait "$SRV_PID" || true

pct exec "$CONTROLLER_CTID" -- bash -s -- "$MANIFEST_DIGEST" <<'EOF'
set -euo pipefail
ENV_FILE=/etc/codex-controller/revival-20261110/controller-live.env
cp -a "$ENV_FILE" "${ENV_FILE}.bak-$(date +%Y%m%dT%H%M%S)"
chmod 0600 "${ENV_FILE}".bak-*
sed -i "s|^KUBERNETES_WORKER_IMAGE=.*|KUBERNETES_WORKER_IMAGE=\"localhost/codex-worker@${1}\"|" "$ENV_FILE"
systemctl restart codex-controller-v3
systemctl is-active codex-controller-v3
EOF

echo "Activated worker image localhost/codex-worker@${MANIFEST_DIGEST} (commit ${HEAD_SHA})"
