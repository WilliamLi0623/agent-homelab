#!/usr/bin/env bash
# Regression tests for check-public-hygiene.sh and check-commit-identity.sh.
# Runs both scripts against a throwaway repository with synthetic values that are
# assembled at run time, so this file itself stays clean. The throwaway repository
# disables signing and hooks so global configuration cannot change the result.
# Usage:
#   bash scripts/test-check-scripts.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
real_git=$(command -v git)
tmp=$(mktemp -d) || { echo "SETUP FAILED: mktemp"; exit 2; }
trap 'rm -rf "$tmp"' EXIT
fail=0
assert() { # name, shell condition
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}
setup() { # run a setup step; abort the whole test if it fails
  "$@" >/dev/null 2>&1 || { echo "SETUP FAILED: $*"; exit 2; }
}
commit() { # message [env assignments are passed by the caller]
  setup git -c commit.gpgsign=false -c core.hooksPath="$tmp/nohooks" commit -q -m "$1"
}

repo="$tmp/repo"
setup "$real_git" init -q "$repo"
cd "$repo" || exit 2
mkdir "$tmp/nohooks"
setup git config user.name test
setup git config user.email test@example.invalid
setup git config core.autocrlf false
setup git config commit.gpgsign false
mkdir scripts
setup cp "$here/check-public-hygiene.sh" "$here/check-commit-identity.sh" scripts/

# Synthetic sensitive values (built so no regex matches this source file).
ip="10.$((1 + 1)).3.4"
cgnat="100.$((60 + 4)).9.9"
keypath="/root/demo_""key"
ula="fd$((10 + 2)):3456:789a::1"
ula_upper="FD$((10 + 2)):ABCD:EF01::1"
ula_zero="fd$((10 + 2)):3456::"
printf 'host %s\nnode %s\npath %s\nv6 %s\nV6 %s\nv6z %s\n' "$ip" "$cgnat" "$keypath" "$ula" "$ula_upper" "$ula_zero" > leak.md
setup git add -A
commit "add synthetic leak"

out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "hygiene fails on synthetic values" '[ "$rc" -ne 0 ]'
assert "hygiene output hides the matched values" \
  '! printf "%s" "$out" | grep -qF -e "$ip" -e "$cgnat" -e "$keypath" -e "$ula" -e "$ula_upper" -e "$ula_zero"'
assert "hygiene catches every synthetic class, including uppercase IPv6" \
  '(for n in 1 2 3 4 5 6; do printf "%s" "$out" | grep -q "leak.md:$n" || exit 1; done)'

setup git rm -q leak.md
commit "remove synthetic leak"
out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "hygiene passes on a clean tree" '[ "$rc" -eq 0 ]'

# Each bypass is tested alone, in both the working tree and index. Synthetic
# values are assembled here; failures must print locations, never their contents.
fixture() { # name, path, expected status, contents, optional encoding, line, hidden value and category
  local name=$1 path=$2 expected=$3 contents=$4 encoding=${5:-utf-8} location=${6:-1} hidden=${7:-$4} category=${8:-} mode out rc
  mkdir -p "$(dirname "$path")"
  printf '%s\n' "$contents" > "$path"
  # Include bytes on both sides of NULs, not just a file classified as binary.
  if [[ "$path" = *.bin ]]; then printf '\0%s\0\n' "$contents" > "$path"; fi
  if [ "$encoding" != utf-8 ]; then
    setup python3 -c 'import codecs, pathlib, sys; p = pathlib.Path(sys.argv[1]); encoding = sys.argv[2]; bom = {"utf-16-le": codecs.BOM_UTF16_LE, "utf-16-be": codecs.BOM_UTF16_BE}[encoding]; p.write_bytes(bom + p.read_text().encode(encoding))' "$path" "$encoding"
  fi
  setup git add -- "$path"
  for mode in tree index; do
    if [ "$mode" = index ]; then
      out=$(bash scripts/check-public-hygiene.sh --cached 2>&1); rc=$?
    else
      out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
    fi
    assert "$name ($mode)" '[ "$rc" -eq "$expected" ]'
    if [ "$expected" -ne 0 ]; then
      assert "$name reports location ($mode)" 'printf "%s\n" "$out" | grep -qxF "  $path:$location"'
      assert "$name hides content ($mode)" '! printf "%s" "$out" | grep -qF -- "$hidden"'
      if [ -n "$category" ]; then
        assert "$name reports category ($mode)" 'printf "%s\n" "$out" | grep -qxF "FAIL: $category"'
      fi
    fi
  done
  setup git rm -q --cached -- "$path"
  rm -- "$path"
}
email="fixture@""synthetic-account.""net"
sshpath="/home/fixture/backup/"".ssh/id_ed25519"
provider="https:""//api.synthetic-provider.""internal/v1"
secret="ghp_$(printf '%036d' 7)"
auth="{\"access_""token\":\"synthetic-oauth-value\"}"
pvetoken="fixture@pam""!demo=synthetic-proxmox-value"
fixture 'account email' leak.md 1 "$email"
fixture 'email inside URL userinfo' leak.md 1 "https:""//$email@example.invalid/"
fixture 'short account email' leak.md 1 "a@""synthetic-account.""net"
fixture 'noreply suffix spoof' leak.md 1 "a@""users.noreply.github.com.synthetic.invalid"
fixture 'nested home SSH key' leak.md 1 "$sshpath"
fixture 'variable suffix cannot hide private path' leak.md 1 "${sshpath}_"'${BACKUP_SUFFIX}'
fixture 'nested SSH backup directory' leak.md 1 '/root/archive/'"ssh-backup-synthetic"
fixture 'nested root SSH key' leak.md 1 "/root/backup/"".ssh/id_ed25519"
fixture 'nested macOS private key' leak.md 1 "/Users/fixture/backup/""client.pem"
fixture 'tilde private key' leak.md 1 "~/backup/""id_rsa"
fixture 'Windows nested key with fixture username' leak_test.go 1 'D:\'"Users\\test\\backup\\"".ssh\id_ed25519"
fixture 'private provider' leak.md 1 "$provider"
fixture 'example path does not exempt provider' leak.md 1 "$provider/example.invalid"
fixture 'encoded provider authority' leak.md 1 "https:""//%61pi.synthetic-provider.""internal/v1"
fixture 'provider suffix spoof' leak.md 1 "https:""//api.openai.com.synthetic-provider.""internal/v1"
fixture 'example userinfo does not exempt provider' leak.md 1 "https:""//example.invalid@""api.synthetic-provider.""internal/v1"
fixture 'bare private hostname' leak.md 1 "api.synthetic-provider.""internal"
fixture 'JSON hostname configuration' config.json 1 '{"hostname":"synthetic-private-node"}'
fixture 'environment hostname configuration' config.env 1 'PROVIDER_HOST=synthetic-private-node'
fixture 'hostname configuration' leak.md 1 'hostname:'" synthetic-private-node"
fixture 'OAuth access JSON' auth.json 1 "$auth"
fixture 'OAuth refresh JSON' auth.json 1 '{"refresh_'"token"'":"synthetic-refresh-value"}'
fixture 'OAuth ID JSON' auth.json 1 '{"id_'"token"'":"synthetic-id-value"}'
fixture 'multiline OAuth JSON' auth.json 1 '{"refresh_'"token"'":
"synthetic-refresh-value"}'
fixture 'OAuth value beginning with escaped quote' auth.json 1 '{"access_'"token"'":"\"synthetic-token"}'
fixture 'OAuth escaped JSON' leak.md 1 "{\\\"access_""token\\\":\\\"synthetic-oauth-value\\\"}"
fixture 'Proxmox API token' leak.md 1 "$pvetoken"
fixture 'private IP with sentence punctuation' leak.md 1 "Address $ip."
fixture 'private IP with trailing DNS dot' leak.md 1 "https:""//$ip./"
fixture 'unmarked private IP in Go test' leak_test.go 1 "$ip"
fixture 'unmarked CGNAT in Go test' leak_test.go 1 "$cgnat"
fixture 'unmarked ULA in Go test' leak_test.go 1 "$ula"
fixture 'synthetic marker needs reason' leak_test.go 1 "$ip // hygiene:allow-synthetic"
fixture 'synthetic IP with reason' leak_test.go 0 "$ip // hygiene:allow-synthetic: private-address validation fixture"
fixture 'synthetic CGNAT with reason' leak_test.go 0 "$cgnat // hygiene:allow-synthetic: rejected address fixture"
fixture 'marker does not exempt production' leak.go 1 "$ip // hygiene:allow-synthetic: fixture"
fixture 'marker does not exempt credentials' leak_test.go 1 "$secret // hygiene:allow-synthetic: credential-rejection fixture"
for value in "$email" "$sshpath" "$provider"; do
  fixture 'marker does not exempt non-IP data' leak_test.go 1 "$value // hygiene:allow-synthetic: rejection fixture"
done
fixture 'marker does not exempt another line' leak_test.go 1 "$ip
// hygiene:allow-synthetic: fixture"
for path in ui/package-lock.json go.sum versions.lock nested/deps.lock nested/checksums.txt; do
  fixture 'credential in dependency metadata' "$path" 1 "$secret"
  fixture 'OAuth in dependency metadata' "$path" 1 "$auth"
  fixture 'Proxmox in dependency metadata' "$path" 1 "$pvetoken"
done
fixture 'credential with NULs' leak.bin 1 "$secret"
fixture 'OAuth with NULs' leak.bin 1 "$auth"
fixture 'email with NULs' leak.bin 1 "$email"
fixture 'key path with NULs' leak.bin 1 "$sshpath"
for tunnel in synthetic-tunnel 00000000000000000000000000000000 "$(printf '%08d-%04d-%04d-%04d-%012d' 0 0 0 0 0)"; do
  fixture 'tunnel identifier of arbitrary shape' deploy/tunnel-client/test.yaml 1 "tunnel_id: $tunnel"
done
fixture 'quoted tunnel key' deploy/tunnel-client/test.yaml 1 '"tunnel_id": "synthetic-tunnel"'
fixture 'inline tunnel mapping' deploy/tunnel-client/test.yaml 1 '{tunnel_id: synthetic-tunnel}'
fixture 'tunnel placeholder suffix' deploy/tunnel-client/test.yaml 1 'tunnel_id: <tunnel-id>-extra'
fixture 'tunnel placeholder in comment' deploy/tunnel-client/test.yaml 1 'tunnel_id: synthetic-tunnel # <tunnel-id>'
fixture 'tunnel block scalar' deploy/tunnel-client/test.yaml 1 'tunnel_id: |'
fixture 'tunnel empty scalar' deploy/tunnel-client/test.yaml 1 'tunnel_id:'
fixture 'tunnel placeholder' deploy/tunnel-client/test.yaml 0 'tunnel_id: "<tunnel-id>" # deployment configuration'
fixture 'inline tunnel placeholder' deploy/tunnel-client/test.yaml 0 '{"tunnel_id": "<tunnel-id>"}'
fixture 'documentation values' clean.md 0 '192.0.2.1 https://pve-node.example.invalid /home/<user>/.ssh/id_ed25519'
fixture 'documentation emails' clean.md 0 'test@example.invalid noreply@github.com 123+fixture@users.noreply.github.com'
fixture 'public upstream and clone URL' clean.md 0 'https://api.openai.com git@github.com:owner/repo.git'
fixture 'auth placeholders' auth.json 0 '{"access_token":"<access-token>","refresh_token":"${REFRESH_TOKEN}","id_token":""}'
fixture 'checksums and upstream package URL' ui/package-lock.json 0 '{"resolved":"https://registry.npmjs.org/example/-/example-10.'"2.3.4"'.tgz","integrity":"sha512-synthetic-checksum"}'

# HYGIENE-GAPS-FIX: each reviewed bypass has an isolated red/green fixture.
fixture 'H1 external sensitive backup directory' leak.md 1 'External back'"up: "'`/'"data/fixture-tls-archive"'` root/0700, archive root/0600'
fixture 'H1 backup configuration reference' clean.md 0 'External backup: `P28_TLS_BACKUP_DIR` root/0700, archive root/0600'
fixture 'H1 backup documentation path' clean.md 0 'External back'"up: "'`/home/<user>/backups` root/0700'
for key in 'access\u005ftoken' 'refr\u0065sh_token' '\u0069d_token'; do
  escaped_auth='{"tokens":{"'"$key"'":"synthetic-auth-value"}}'
  fixture 'H2 escaped auth member' auth.json 1 "$escaped_auth"
  fixture 'H2 escaped auth member in lockfile' ui/package-lock.json 1 "$escaped_auth"
  fixture 'H2 escaped auth member in embedded JSON' leak.md 1 "Example: $escaped_auth"
  fixture 'H2 escaped auth placeholder' auth.json 0 '{"'"$key"'":"<token>"}'
done
fixture 'H2 split-line escaped auth member' auth.json 1 '{"tokens":{
"refresh\u005f'"token"'":
"synthetic-auth-value"}}' utf-8 2
fixture 'non-string auth number' auth.json 1 '{"access_'"token"'":12345}'
fixture 'non-string auth boolean' auth.json 1 '{"refresh_'"token"'":false}'
fixture 'non-string auth null' auth.json 1 '{"id_'"token"'":null}'
fixture 'non-string auth object' auth.json 1 '{"id_'"token"'":{}}'
fixture 'non-string auth array' auth.json 1 '{"id_'"token"'":[]}'
for root in /home/fixture /root /Users/fixture /var/lib/fixture /srv/fixture /export/home/fixture; do
  for suffix in .bak .old '~' .orig .save .20261014 .20261014T120000Z; do
    for extension in pem p12 pfx; do
      fixture 'H3 retained private key backup' leak.md 1 "$root/archive/client.$extension$suffix"
    done
  done
  fixture 'H3 alternate home SSH identity' leak.md 1 "$root/archive/"".ssh/id_ed25519"
done
fixture 'H3 Windows retained private key' leak.md 1 'C:\'"Users\\fixture\\archive\\client.pem.bak"
fixture 'H3 arbitrary root SSH identity' leak.md 1 '/custom/fixture/archive/'".ssh/id_ed25519"
fixture 'H3 arbitrary root PEM backup' leak.md 1 '/custom/fixture/archive/'"client.pem.bak"
fixture 'H3 private key placeholder backup' clean.md 0 '/home/<user>/archive/client.pem.bak'
fixture 'H3 public-key destination' clean.md 0 '/root/.ssh/authorized_keys'
fixture 'H3 public-key backup is not private key' clean.md 0 '/home/<user>/archive/client.pub.bak'
fixture 'H4 JSON escaped tunnel key' deploy/tunnel-client/test.json 1 '{"control_plane":{"tunnel\u005fid":"synthetic-tunnel"}}'
fixture 'H4 JSON duplicate tunnel key' deploy/tunnel-client/test.json 1 '{"tunnel_id":"synthetic-tunnel","tunnel_id":"<tunnel-id>"}'
fixture 'H4 YAML escaped quoted key' deploy/tunnel-client/test.yaml 1 '"tunnel\u005fid": synthetic-tunnel'
fixture 'H4 YAML explicit key' deploy/tunnel-client/test.yaml 1 '? tunnel_id
: synthetic-tunnel'
fixture 'H4 YAML explicit quoted key' deploy/tunnel-client/test.yaml 1 '? "tunnel_id"
: synthetic-tunnel'
fixture 'H4 YAML multiline quoted key' deploy/tunnel-client/test.yaml 1 '"tunnel_id
": synthetic-tunnel'
fixture 'H4 YAML flow explicit key' deploy/tunnel-client/test.yaml 1 '{? tunnel_id: synthetic-tunnel}'
fixture 'H4 YAML flow single quoted key' deploy/tunnel-client/test.yaml 1 "{'tunnel_id': synthetic-tunnel}"
fixture 'H4 YAML multiline flow key' deploy/tunnel-client/test.yaml 1 '{tunnel_id
: synthetic-tunnel}'
fixture 'H4 YAML multiline value' deploy/tunnel-client/test.yaml 1 'tunnel_id:
  synthetic-tunnel'
fixture 'H4 YAML folded value' deploy/tunnel-client/test.yaml 1 'tunnel_id: >-
  synthetic-tunnel'
fixture 'H4 YAML anchor on key' deploy/tunnel-client/test.yaml 1 '&field tunnel_id: synthetic-tunnel'
fixture 'H4 YAML alias key' deploy/tunnel-client/test.yaml 1 'field: &field tunnel_id
*field: synthetic-tunnel'
fixture 'H4 YAML anchor value' deploy/tunnel-client/test.yaml 1 'tunnel_id: &value synthetic-tunnel'
fixture 'H4 YAML merge mapping' deploy/tunnel-client/test.yaml 1 'defaults: &defaults {tunnel_id: synthetic-tunnel}
control_plane:
  <<: *defaults'
fixture 'H4 JSON escaped placeholder' deploy/tunnel-client/test.json 0 '{"control_plane":{"tunnel\u005fid":"<tunnel-id>"}}'
fixture 'H4 simple quoted YAML placeholder' deploy/tunnel-client/test.yaml 0 "'tunnel_id': '<tunnel-id>'"
fixture 'H4 simple flow YAML placeholder' deploy/tunnel-client/test.yaml 0 '{tunnel_id: <tunnel-id>}'
fixture 'H4 nested flow placeholder' deploy/tunnel-client/test.yaml 0 '{control_plane: {tunnel_id: <tunnel-id>}}'
fixture 'H4 YAML escaped placeholder' deploy/tunnel-client/test.yaml 0 '"tunnel\u005fid": "<tunnel-id>"'
fixture 'H4 hash inside plain value is not comment' deploy/tunnel-client/test.yaml 1 'tunnel_id: <tunnel-id>#synthetic-suffix'
encoded_ip=$(python3 -c 'import sys; print("".join("%%%02x" % ord(c) for c in sys.argv[1]))' "$ip")
encoded_cgnat=$(python3 -c 'import sys; print("".join("%%%02x" % ord(c) for c in sys.argv[1]))' "$cgnat")
encoded_ula=$(python3 -c 'import sys; print("".join("%%%02x" % ord(c) for c in sys.argv[1]))' "$ula")
for authority in "$encoded_ip" "$encoded_cgnat" "[$encoded_ula]"; do
  fixture 'H5 encoded private URL' leak.md 1 "https:""//$authority/"
  fixture 'H5 unmarked encoded private URL in test' leak_test.go 1 "https:""//$authority/"
  fixture 'H5 marked encoded IP fixture' leak_test.go 0 "\"https:""//$authority/\" // hygiene:allow-synthetic: private-address validation fixture"
done
fixture 'H5 encoded documentation address' clean.md 0 'https://%31%39%32%2e%30%2e%32%2e%31/'
fixture 'marker inside raw Go string' leak_test.go 1 "\`$ip // hygiene:allow-synthetic: private-address validation fixture
\`"
fixture 'marker inside multiline raw Go string' leak_test.go 1 "\`example
$ip // hygiene:allow-synthetic: private-address validation fixture
\`" utf-8 2
fixture 'marker inside quoted Go string' leak_test.go 1 "\"$ip // hygiene:allow-synthetic: private-address validation fixture\""
fixture 'marker inside block comment' leak_test.go 1 "/* $ip // hygiene:allow-synthetic: private-address validation fixture
*/"
fixture 'real marker following raw string' leak_test.go 0 "\`$ip\` // hygiene:allow-synthetic: private-address validation fixture"
fixture 'real marker following quoted URL' leak_test.go 0 "\"https:""//$ip/\" // hygiene:allow-synthetic: private-address validation fixture"
for encoding in utf-16-le utf-16-be; do
  fixture 'UTF-16 credential rejected' encoded.txt 1 "$secret" "$encoding"
  fixture 'UTF-16 auth rejected' encoded.json 1 "$auth" "$encoding"
  fixture 'UTF-16 lockfile rejected' ui/package-lock.json 1 "$auth" "$encoding"
done

# HYGIENE-GAPS-FIX-2: source strings must be decoded one enclosing layer at a
# time. A literal backslash in a member is not a Unicode escape in that member.
serialize() { python3 -c 'import json, sys; print(json.dumps(sys.stdin.read()))'; }
for key in 'access\u005ftoken' 'refr\u0065sh_token' '\u0069d_\u0074oken' 'refresh_token'; do
  serialized='{"tokens":{"'"$key"'":"synthetic-auth-value"}}'
  setup python3 -c 'import json, sys; tokens = json.loads(sys.argv[1])["tokens"]; assert list(tokens) in [["access_token"], ["refresh_token"], ["id_token"]]' "$serialized"
  for depth in 1 2 3; do
    serialized=$(printf '%s' "$serialized" | serialize)
    fixture "R1 serialized auth Go depth $depth" leak.go 1 "package fixture
var auth = $serialized" utf-8 2 synthetic-auth-value
    fixture "R1 serialized auth lockfile depth $depth" ui/package-lock.json 1 "{
\"metadata\": $serialized}" utf-8 2 synthetic-auth-value
    fixture "R1 serialized auth NUL adjacency depth $depth" leak.bin 1 "$serialized" utf-8 1 synthetic-auth-value
  done
done
for value in '<token>' '${AUTH_TOKEN}' '$AUTH_TOKEN' 'env:AUTH_TOKEN' ''; do
  serialized='{"access\u005ftoken":'"$(printf '%s' "$value" | serialize)"'}'
  for depth in 1 2 3; do
    serialized=$(printf '%s' "$serialized" | serialize)
    fixture "R1 serialized placeholder depth $depth" ui/package-lock.json 0 "$serialized"
  done
done
serialized='{"access\\u005ftoken":"synthetic-auth-value"}'
for depth in 0 1 2 3; do
  fixture "R1 literal backslash member depth $depth" auth.json 0 "$serialized"
  serialized=$(printf '%s' "$serialized" | serialize)
done
for value in null false 12345 '{}' '[]'; do
  serialized=$(printf '{"id\\u005ftoken":%s}' "$value" | serialize)
  fixture 'R1 serialized non-string credential' ui/package-lock.json 1 "$serialized"
done
serialized=$(printf '{"refresh\\u005ftoken":"synthetic-auth-value","refresh_token":"<token>"}' | serialize)
fixture 'R1 serialized duplicate key cannot hide credential' auth.json 1 "$serialized" utf-8 1 synthetic-auth-value
fixture 'R1 marker does not exempt serialized credential' leak_test.go 1 "$serialized // hygiene:allow-synthetic: credential-rejection fixture" utf-8 1 synthetic-auth-value
serialized=$(printf '{\n"access\\u005ftoken":\n"synthetic-auth-value"\n}' | serialize)
fixture 'R1 decoded newlines preserve physical source line' leak.go 1 "package fixture

var auth = $serialized" utf-8 3 synthetic-auth-value
fixture 'R1 raw multiline source keeps member line' leak.go 1 'package fixture
var auth = `{
"access\u005f'"token"'":"synthetic-auth-value"
}`' utf-8 3 synthetic-auth-value
for escape in '\x72' '\162' '\U00000072'; do
  fixture 'R1 Go outer string escape rules' leak.go 1 'package fixture
var auth = "{\"'"$escape"'efresh\\u005ftoken\":\"synthetic-auth-value\"}"' utf-8 2 synthetic-auth-value
done
serialized=$auth
deep_placeholder='{"access_token":"<token>"}'
for depth in 1 2 3 4 5 6 7 8; do
  serialized=$(printf '%s' "$serialized" | serialize)
  deep_placeholder=$(printf '%s' "$deep_placeholder" | serialize)
done
fixture 'R1 bounded repeated serialization' auth.json 1 "$serialized" utf-8 1 synthetic-oauth-value 'OAuth/auth JSON value'
fixture 'R1 placeholder at depth limit' auth.json 0 "$deep_placeholder"
serialized=$(printf '%s' "$serialized" | serialize)
fixture 'R1 excessive serialization fails closed' auth.json 1 "$serialized" utf-8 1 synthetic-oauth-value 'auth decoding depth limit exceeded'
oversized=$(python3 -c 'import json; print(json.dumps(" " * (1024 * 1024) + json.dumps({"refresh_" + "token": "synthetic-large-auth-value"})))')
fixture 'R1 oversized string fails closed' auth.json 1 "$oversized" utf-8 1 synthetic-large-auth-value 'auth string size limit exceeded'
oversized=$(python3 -c 'import json; print(json.dumps(["synthetic-budget-" + "x" * (1024 * 1024 - 32)] * 9))')
fixture 'R1 aggregate decoding size fails closed' ui/package-lock.json 1 "$oversized" utf-8 1 synthetic-budget- 'auth decoding size limit exceeded'

# Windows profile casing, drive casing and separators are independent. A Go
# fixture username prevents the generic profile rule from masking key detection.
for root in 'C:\'"uSeRs\\test" 'c:\'"users\\test" 'C:/'"USERS/test" 'c:\'"UsErS/test" \
  'C:\\'"uSeRs\\\\test" 'C:\Windows\ServiceProfiles\LocalService' \
  'd:/WINDOWS/system32/config/systemprofile' 'E:\custom\fixture' \
  '\\fixture-server\share\fixture' '//fixture-server/share/fixture' \
  '\\fixture-server/share\fixture' '\\?\C:\custom\fixture' \
  '\\?\UNC\fixture-server\share\fixture'; do
  for leaf in 'client.PEM.bak' '.ssh\id_ed25519.old' 'signing.KEY.save'; do
    fixture 'R2 Windows sensitive path variants' leak_test.go 1 "$root/archive/$leaf" utf-8 1 "$root/archive/$leaf" 'private home key or credential path'
  done
done
for root in /custom/fixture /uSeRs/fixture; do
  for suffix in '' .bak .old '~' .orig .save .20261014; do
    fixture 'R2 alternate root key extension' leak.md 1 "$root/archive/signing.key$suffix"
  done
done
fixture 'R2 macOS case variant sensitive directory' leak.md 1 '/uSeRs/fixture/archive/'"secret-material"
private_root='c:\'"uSeRs\\fixture\\archive"
fixture 'R2 mixed Windows key with NULs' leak.bin 1 "$private_root/client.pem.bak"
private_root='C:\custom\Users\<user>'
fixture 'R2 placeholder component cannot hide concrete Windows root' leak_test.go 1 "$private_root/archive/client.pem.bak"
for root in 'C:\Users\<user>' 'c:/uSeRs/<user>' '/Users/<user>' '/uSeRs/<user>'; do
  fixture 'R2 documentation home placeholders' clean.md 0 "$root/archive/client.pem.bak"
done
for value in /root/.ssh /root/.ssh/authorized_keys /root/.ssh/known_hosts '~/.ssh/authorized_keys' \
  /etc/ssl/certs/ssl-cert-snakeoil.pem /etc/pve/pve-root-ca.pem; do
  fixture 'R2 exact public destination exception' clean.md 0 "$value"
  fixture 'R2 public destination exception is exact' leak.md 1 "$value.bak"
done
fixture 'R2 ordinary Windows path remains clean' clean.md 0 'C:/Windows/System32/example.txt'
fixture 'R2 ordinary UNC path remains clean' clean.md 0 '//fixture-server/share/example.txt'
guest_key='/etc/ssl/private/'"ssl-cert-snakeoil.key"
fixture 'R2 standard guest TLS artifact reference' clean.md 0 "$guest_key"
fixture 'R2 guest TLS artifact backup is private' leak.md 1 "$guest_key.bak"
fixture 'R2 guest TLS artifact exception is exact' leak.md 1 "/custom$guest_key"
fixture 'R2 relative archive rejection fixture is not absolute path' clean.md 0 "etc/../../${guest_key#/}"

# HYGIENE-GAPS-FIX-3: harmless quotation in earlier Go data must not consume
# the next real literal. All six combinations below are valid Go source.
auth_json='{"id_'"token"'":"synthetic-auth-value"}'
for preceding in '// an unmatched " in a line comment' \
  '/* an unmatched " in a block comment */' \
  'var note = `an unmatched " in raw data`'; do
  for literal in "\`$auth_json\`" "$(printf '%s' "$auth_json" | serialize)"; do
    fixture 'R3-A preceding Go quote cannot swallow auth' leak.go 1 "package fixture
$preceding
var auth = $literal" utf-8 3 synthetic-auth-value 'OAuth/auth JSON value'
  done
done

# Every root is tested without an IP marker; the Windows test username also
# prevents the profile-name rule from masking a key-path extraction failure.
spaced_paths=(
  '/Users/fixture/Library/Application Support/'"client.pem"
  '/custom/fixture/archive folder/'"signing.key"
  'C:\'"Users\\test\\App Data\\"'client.pem'
  'C:\Windows\ServiceProfiles\LocalService\App Data\'"signing.key"
  '\\fixture-server\shared folder\'"client.pem"
  'D:/custom/fixture/archive folder/'"signing.key"
)
for value in "${spaced_paths[@]}"; do
  fixture 'R3-B quoted path with spaces' leak_test.go 1 "\"$value\"" utf-8 1 "$value" 'private home key or credential path'
  for quote in "'" '`' ''; do
    fixture 'R3-B other quotes and unquoted spaced path' leak_test.go 1 "$quote$value$quote" utf-8 1 "$value" 'private home key or credential path'
  done
done

# Comments/raw data are inspected, and physical lines survive lexical isolation.
for contents in "// $auth_json" "/* $auth_json */" "var auth = \`$auth_json\`"; do
  fixture 'R3-A credentials in Go comment or raw data' leak.go 1 "package fixture
$contents" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
done
for opener in '/*' 'var auth = `'; do
  closer='*/'
  if [ "$opener" != '/*' ]; then closer='`'; fi
  fixture 'R3-A multiline raw or comment preserves location' leak.go 1 "package fixture
$opener
an unmatched quotation: \"
$auth_json
$closer" utf-8 4 synthetic-auth-value 'OAuth/auth JSON value'
done
for preceding in '/* unmatched " */' 'var note = `unmatched "`;'; do
  fixture 'R3-A same-line lexical boundary' leak.go 1 "package fixture
$preceding var auth = \`$auth_json\`" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
done
for path in leak.go auth.json config.yaml; do
  fixture 'R3-A invalid quotation recovers on next line' "$path" 1 "\"unfinished quotation
$auth_json" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
done
for preceding in '# an unmatched " in a YAML comment' "note: 'an unmatched \" in single quotes'"; do
  fixture 'R3-A YAML lexical boundary' config.yaml 1 "$preceding
auth: '$auth_json'" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
done
fixture 'R3-A YAML comment contents checked' config.yaml 1 "# $auth_json" utf-8 1 synthetic-auth-value 'OAuth/auth JSON value'
for contents in "// stray \" before $auth_json" "/* stray \" before $auth_json */" \
  "var auth = \`stray \" before $auth_json\`"; do
  fixture 'R3-A invalid inline quotation cannot swallow member' leak.go 1 "package fixture
$contents" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
done
serialized=$(printf '%s' "$auth_json" | serialize)
fixture 'R3-A invalid inline quotation cannot swallow literal' leak.go 1 "package fixture
var bad = \"unfinished; var auth = $serialized" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
serialized=$(printf '%s' "$auth_json" | serialize)
fixture 'R3-A interpreted literal keeps physical line' leak.go 1 "package fixture
// an unmatched \"
var auth = $serialized" utf-8 3 synthetic-auth-value 'OAuth/auth JSON value'
for contents in "$auth_json" "$serialized"; do
  fixture 'R3-A raw Go contents retain recursive decoding' leak.go 1 "package fixture
var auth = \`$contents\`" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
done
duplicate_auth='{"id_'"token"'":"synthetic-auth-value","id_'"token"'":"<token>"}'
fixture 'R3-A raw Go duplicate keys remain checked' leak.go 1 "package fixture
var auth = \`$duplicate_auth\`" utf-8 2 synthetic-auth-value 'OAuth/auth JSON value'
fixture 'R3-A comments and literals with placeholders stay clean' clean.go 0 'package fixture
// stray " followed by safe JSON below
var auth = `{"id_token":"<token>"}`
/* {"access_token":"${AUTH_TOKEN}"} */'

for quote in '"' "'" '`'; do
  value='/custom/fixture/a '\\"$quote"'quoted'\\"$quote"' directory/'"signing.key"
  fixture 'R3-B escaped quote inside path' leak_test.go 1 "$quote$value$quote" utf-8 1 "$value" 'private home key or credential path'
done
value='/custom/fixture/space directory/'"client.pem.bak"
fixture 'R3-B source-escaped enclosing quotes' leak_test.go 1 "\\\"$value\\\"" utf-8 1 "$value" 'private home key or credential path'
fixture 'R3-B doubled Windows separators and escaped quotes' leak_test.go 1 "$(printf '%s' "${spaced_paths[2]}" | serialize)" utf-8 1 client.pem 'private home key or credential path'
for leaf in '.ssh/id_ed25519.old' 'id_rsa.save' 'my signing.key.20261014'; do
  value='/custom/fixture/space directory/'"$leaf"
  fixture 'R3-B unquoted sensitive leaf after spaces' leak.md 1 "$value" utf-8 1 "$value" 'private home key or credential path'
done
for value in '/home/<user>/Library/Application Support/client.pem' \
  '/Users/<user>/Library/Application Support/client.pem' \
  'C:/Users/<user>/App Data/client.pem' '/custom/space directory/example.txt'; do
  for quote in '"' "'" '`' ''; do
    fixture 'R3-B spaced documentation or ordinary path' clean.md 0 "$quote$value$quote"
  done
done
fixture 'R3-B adjacent public paths stay separate' clean.md 0 '/root/.ssh /root/.ssh/authorized_keys /etc/pve/pve-root-ca.pem'
fixture 'R3-B quoted adjacent public paths stay separate' clean.md 0 '"/root/.ssh /root/.ssh/authorized_keys /etc/pve/pve-root-ca.pem"'
value='/custom/fixture/space directory/'"client.pem"
fixture 'R3-B preceding placeholder cannot exempt second path' leak.md 1 "/home/<user>/space directory/client.pem $value" utf-8 1 "$value" 'private home key or credential path'
fixture 'R3-B preceding public file cannot exempt second path' leak.md 1 "/etc/pve/pve-root-ca.pem $value" utf-8 1 "$value" 'private home key or credential path'

# --cached scans the staged snapshot, not the working copy.
printf 'host %s\n' "$ip" > staged.md
setup git add staged.md
printf 'clean\n' > staged.md
out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "working-tree scan passes when only the index holds a value" '[ "$rc" -eq 0 ]'
out=$(bash scripts/check-public-hygiene.sh --cached 2>&1); rc=$?
assert "--cached scan fails when the index holds a value" '[ "$rc" -ne 0 ]'
setup git rm -q --cached -f staged.md
rm -f staged.md

# New rules must use the requested snapshot, including raw binary bytes.
for value in "$email" "$sshpath" "$provider" "$auth" "$pvetoken" "$secret"; do
  printf '\0%s\0\n' "$value" > snapshot.bin
  setup git add snapshot.bin
  printf 'clean\n' > snapshot.bin
  out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
  assert 'new-rule working tree excludes staged binary leak' '[ "$rc" -eq 0 ]'
  out=$(bash scripts/check-public-hygiene.sh --cached 2>&1); rc=$?
  assert 'new-rule index detects staged binary leak' '[ "$rc" -eq 1 ]'
  assert 'staged binary output hides value' '! printf "%s" "$out" | grep -qF -- "$value"'
  setup git add snapshot.bin
  printf '\0%s\0\n' "$value" > snapshot.bin
  out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
  assert 'new-rule working tree detects unstaged binary leak' '[ "$rc" -eq 1 ]'
  out=$(bash scripts/check-public-hygiene.sh --cached 2>&1); rc=$?
  assert 'new-rule index excludes unstaged binary leak' '[ "$rc" -eq 0 ]'
  setup git rm -q --cached -f snapshot.bin
  rm snapshot.bin
done

# A failing search must not be reported as OK.
mkdir "$tmp/bin-grep" "$tmp/bin-log"
cat > "$tmp/bin-grep/git" <<EOF
#!/usr/bin/env bash
if [ "\$1" = grep ]; then exit 2; fi
exec "$real_git" "\$@"
EOF
cat > "$tmp/bin-log/git" <<EOF
#!/usr/bin/env bash
for a in "\$@"; do [ "\$a" = "--format=%B" ] && exit 2; done
exec "$real_git" "\$@"
EOF
chmod +x "$tmp/bin-grep/git" "$tmp/bin-log/git"
out=$(PATH="$tmp/bin-grep:$PATH" bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "hygiene fails when git grep errors" '[ "$rc" -ne 0 ]'
assert "hygiene does not print OK when git grep errors" '! printf "%s" "$out" | grep -q "hygiene: OK"'

# Identity: non-noreply addresses fail and are never printed, even one-character ones.
short="a@""corp.example"
two="bc@""corp.example"
inmsg="zz@""corp.example"
echo one > one.txt
setup git add one.txt
GIT_AUTHOR_EMAIL="$short" GIT_COMMITTER_EMAIL="$two" commit "contact $inmsg"
out=$(bash scripts/check-commit-identity.sh HEAD~1..HEAD 2>&1); rc=$?
assert "identity fails on personal addresses" '[ "$rc" -ne 0 ]'
assert "identity output hides the addresses" \
  '! printf "%s" "$out" | grep -qF -e "$short" -e "$two" -e "$inmsg" -e "corp.example"'
assert "identity reports author, committer and message" \
  'printf "%s" "$out" | grep -q author && printf "%s" "$out" | grep -q committer && printf "%s" "$out" | grep -q message'

echo two > two.txt
setup git add two.txt
GIT_AUTHOR_EMAIL="123+someone@users.noreply.github.com" \
GIT_COMMITTER_EMAIL="noreply@github.com" commit "clean commit"
out=$(bash scripts/check-commit-identity.sh HEAD~1..HEAD 2>&1); rc=$?
assert "identity passes on noreply addresses" '[ "$rc" -eq 0 ]'

out=$(PATH="$tmp/bin-log:$PATH" bash scripts/check-commit-identity.sh HEAD~1..HEAD 2>&1); rc=$?
assert "identity fails when a commit message cannot be read" '[ "$rc" -ne 0 ]'
assert "identity does not print OK when a read fails" '! printf "%s" "$out" | grep -q "identity: OK"'

# The address extractor (grep -oE) failing must not look like "no addresses found".
real_grep=$(command -v grep)
mkdir "$tmp/bin-grepo"
cat > "$tmp/bin-grepo/grep" <<EOF
#!/usr/bin/env bash
[ "\$1" = "-oE" ] && exit 2
exec "$real_grep" "\$@"
EOF
chmod +x "$tmp/bin-grepo/grep"
out=$(PATH="$tmp/bin-grepo:$PATH" bash scripts/check-commit-identity.sh HEAD~1..HEAD 2>&1); rc=$?
assert "identity fails when the address extractor errors" '[ "$rc" -ne 0 ]'

out=$(bash scripts/check-commit-identity.sh no-such-ref..HEAD 2>&1); rc=$?
assert "identity fails on an unknown range" '[ "$rc" -ne 0 ]'

exit "$fail"
