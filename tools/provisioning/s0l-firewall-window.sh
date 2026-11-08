#!/bin/bash
# S0-L A33 -- OWNER-RUN. Shows that a NAMED PVE firewall security group attached to an isolated
# rehearsal guest is what enforces traffic. PVE host, root only, single-node host only.
# Everything is checked BEFORE the first change; any observation that cannot be read is a refusal.
# Every change is verified; cleanup is verified by readback; a five-minute systemd timer rolls the
# host back if this script dies, and is left ARMED if cleanup cannot be verified.
# Documentation addresses only (192.0.2.0/24). Prints booleans. Exit 0 only on a verified PASS.
# Usage: s0l-firewall-window.sh <rehearsal-vmid>
set -u
umask 077
G=${1:-}
BR=vmbrs0r; GW=192.0.2.1; GUESTIP=192.0.2.10; OTHER=192.0.2.99; GROUP=s0l-test
FW=/etc/pve/firewall; UNIT=s0l-fw-rollback; LISTEN=s0l-listen; TAG=w12-rehearsal
ROLLBACK=$HOME/s0l-fw-rollback.sh; EV=$HOME/w12-evidence-s0l; INTENT=$HOME/intent-w12-token.log
die() { echo "REFUSED: $*"; exit 2; }

# ---------------------------------------------------------------- preconditions (no changes yet)
[[ $(id -u) == 0 ]] || die "not root"
for t in pct pvesh pve-firewall ip ss systemd-run systemctl timeout python3 ls; do
  command -v "$t" >/dev/null 2>&1 || die "missing tool $t"
done
[[ $G =~ ^[1-9][0-9]{2,8}$ ]] || die "vmid must be a canonical decimal number"
(( G != 101 && G != 210 && (G < 3000 || G > 4999) )) || die "reserved vmid range"
NODE=$(hostname) || die "hostname"
[[ -d /etc/pve/nodes/$NODE ]] || die "node directory missing"
[[ $(ls -1 /etc/pve/nodes | wc -l) == 1 ]] || die "not a single-node host"
HOSTFW=/etc/pve/nodes/$NODE/host.fw
CONF=$(pct config "$G" 2>/dev/null) || die "cannot read the guest configuration"
python3 -c '
import sys
tag = sys.argv[1]
tags = []
for line in sys.stdin.read().splitlines():
    if line.startswith("tags:"):
        tags = [t.strip() for t in line[5:].split(";") if t.strip()]
sys.exit(0 if tag in tags and not any(t.startswith("codex-worker") for t in tags) else 1)
' "$TAG" <<<"$CONF" || die "guest tags do not contain exactly the rehearsal tag, or it is a worker"
grep -Eq '^net[0-9]+:' <<<"$CONF" && die "guest already has a network interface"
POOLS=$(pvesh get /cluster/resources --type vm --output-format json 2>/dev/null) || die "cannot read cluster resources"
python3 -c '
import json, sys
vm = int(sys.argv[1])
rows = [r for r in json.load(sys.stdin) if r.get("vmid") == vm]
sys.exit(0 if len(rows) == 1 and not rows[0].get("pool") else 1)
' "$G" <<<"$POOLS" || die "guest belongs to a pool or cannot be identified uniquely"
[[ $(pct status "$G" 2>/dev/null) == "status: running" ]] || die "guest not running"
pct exec "$G" -- sh -c 'ss -ltn | grep -q ":22 "' || die "nothing listens on tcp/22 in the guest"
[[ -d /sys/class/net/$BR/bridge ]] || die "$BR is not a bridge"
[[ -d /sys/class/net/$BR/brif && -z $(ls -A /sys/class/net/$BR/brif) ]] || die "bridge has ports or cannot be read"
[[ -z $(ip -4 -o addr show dev "$BR") ]] || die "bridge already has an IPv4 address"
[[ -z $(ip route show 192.0.2.0/24) ]] || die "a route for the test subnet exists"
ST=$(pve-firewall status 2>/dev/null) || die "cannot read the firewall status"
[[ $ST == *disabled* ]] || die "firewall is not disabled"
[[ -d $FW && -z $(ls -A "$FW") ]] || die "firewall directory is not empty or unreadable"
[[ ! -e $HOSTFW ]] || die "host firewall file exists"
[[ ! -e $ROLLBACK ]] || die "stale rollback script exists"
systemctl is-active --quiet "$UNIT.timer" && die "rollback timer already active"
mkdir -p "$EV" || die "cannot create the evidence directory"
OUT=$EV/firewall-$(date -u +%Y%m%dT%H%M%SZ).txt
log() { echo "$(date -u +%FT%TZ) $*" | tee -a "$OUT" >> "$INTENT" || true; }

# ---------------------------------------------------------------- rollback and verification
cat > "$ROLLBACK" <<RB || die "cannot write the rollback script"
#!/bin/bash
rc=0
rm -f $FW/cluster.fw $HOSTFW $FW/$G.fw || rc=1
pve-firewall restart || rc=1
pct exec $G -- systemctl stop $LISTEN 2>/dev/null
pct set $G --delete net0 || rc=1
ip addr del $GW/24 dev $BR 2>/dev/null
exit \$rc
RB
chmod 700 "$ROLLBACK" || die "cannot protect the rollback script"
verify_clean() {
  local st conf addrs brif unit
  st=$(pve-firewall status 2>/dev/null) || return 1;       [[ $st == *disabled* ]] || return 1
  [[ -d $FW && -z $(ls -A "$FW") && ! -e $HOSTFW ]] || return 1
  conf=$(pct config "$G" 2>/dev/null) || return 1;         ! grep -Eq '^net[0-9]+:' <<<"$conf" || return 1
  addrs=$(ip -4 -o addr show dev "$BR" 2>/dev/null) || return 1;   [[ -z $addrs ]] || return 1
  brif=$(ls -A /sys/class/net/$BR/brif 2>/dev/null) || return 1;   [[ -z $brif ]] || return 1
  unit=$(pct exec "$G" -- systemctl is-active "$LISTEN" 2>/dev/null); [[ $unit != active ]] || return 1
  return 0
}
DONE=0; ARMED=0
finish_failed() {   # runs the rollback, verifies it, leaves the timer ARMED when unverified
  DONE=1; bash "$ROLLBACK"; verify_clean
  if [ $? -eq 0 ]; then log "ROLLED BACK and verified clean"; systemctl stop "$UNIT.timer" 2>/dev/null; exit 3
  else log "UNKNOWN: rollback could not be verified; the five-minute timer stays armed; inspect the host"; exit 4; fi
}
on_exit() { if [ "$DONE" != 1 ] && [ "$ARMED" = 1 ]; then DONE=1; finish_failed; fi; }
trap on_exit EXIT
must() { "$@" || { log "FAILED: $*"; DONE=0; finish_failed; }; }

log "INTENT S0-L A33 firewall window on rehearsal guest $G: named group $GROUP via cluster.fw, host.fw enable=0, guest fw enable=1 with GROUP rule, net0 on $BR; dead-man timer 300s; owner-run"
must systemd-run --quiet --unit="$UNIT" --on-active=300 /bin/bash "$ROLLBACK"
ARMED=1

probe() { timeout 3 bash -c "</dev/tcp/$1/$2" >/dev/null 2>&1 && echo true || echo false; }
restart_fw() { pve-firewall restart || return 1; sleep 4; [[ $(pve-firewall status) == *enabled* ]]; }

# ---------------------------------------------------------------- attach, baseline, enable
must pct set "$G" --net0 "name=eth0,bridge=$BR,ip=$GUESTIP/24,gw=$GW,type=veth,firewall=1"
must ip addr add "$GW/24" dev "$BR"
must ip link set "$BR" up
must pct exec "$G" -- systemd-run --quiet --unit="$LISTEN" python3 -c '
import socket, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 2222)); s.listen(5)
time.sleep(600)'
sleep 3
P22=$(probe "$GUESTIP" 22); P2222=$(probe "$GUESTIP" 2222)
[ "$P22" = true ] && [ "$P2222" = true ] || { log "baseline probes before enabling: tcp22=$P22 tcp2222=$P2222; refusing to continue"; DONE=0; finish_failed; }

write() { printf '%s' "$2" > "$1" && [ "$(cat "$1")" = "$2" ]; }   # write and read back
must write "$HOSTFW" $'[OPTIONS]\nenable: 0\n'
G1=$'[OPTIONS]\nenable: 1\n\n[group '"$GROUP"$']\nIN ACCEPT -source '"$GW"$' -p tcp -dport 22\n'
G2=$'[OPTIONS]\nenable: 1\n\n[group '"$GROUP"$']\nIN ACCEPT -source '"$OTHER"$' -p tcp -dport 22\n'
must write "$FW/cluster.fw" "$G1"
must write "$FW/$G.fw" $'[OPTIONS]\nenable: 1\npolicy_in: DROP\n\n[RULES]\nGROUP '"$GROUP"$'\n'
must restart_fw
log "firewall: $(pve-firewall status | tr '\n' ' ')"

A=$(probe "$GUESTIP" 22)      # the group allows the host source on tcp/22
B=$(probe "$GUESTIP" 2222)    # listener works (baseline true), no rule: the guest policy must drop it
must write "$FW/cluster.fw" "$G2"
must restart_fw
C=$(probe "$GUESTIP" 22)      # the group now names another source only: must be blocked
ALLOW=$A; BLOCK_PORT=$([ "$B" = false ] && echo true || echo false); BLOCK_SRC=$([ "$C" = false ] && echo true || echo false)
log "group_allows_host_source=$ALLOW other_port_blocked=$BLOCK_PORT other_source_group_blocks=$BLOCK_SRC"

# ---------------------------------------------------------------- cleanup, verified
bash "$ROLLBACK"; RBRC=$?
if verify_clean && [ $RBRC -eq 0 ]; then CLEAN=true; else CLEAN=false; fi
if [ "$CLEAN" = true ]; then systemctl stop "$UNIT.timer" 2>/dev/null; DONE=1; fi   # timer stays armed otherwise
log "cleanup_ok=$CLEAN"
PASS=false; [ "$ALLOW" = true ] && [ "$BLOCK_PORT" = true ] && [ "$BLOCK_SRC" = true ] && [ "$CLEAN" = true ] && PASS=true
log "A33_named_group_enforced=$PASS (evidence file $OUT, private)"
echo "group_allows_host_source=$ALLOW other_port_blocked=$BLOCK_PORT other_source_group_blocks=$BLOCK_SRC cleanup_ok=$CLEAN A33_named_group_enforced=$PASS"
[ "$PASS" = true ] && exit 0
[ "$CLEAN" = true ] || { DONE=0; exit 4; }
exit 1
