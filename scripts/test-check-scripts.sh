#!/usr/bin/env bash
# Regression tests for repository hygiene, commit identity, legacy guards and
# CI runner policy.
# Runs the scripts against a throwaway repository with synthetic values that are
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
setup cp "$here/check-public-hygiene.sh" "$here/check-commit-identity.sh" "$here/check-legacy-guard.sh" scripts/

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
for value in /root/.ssh /etc/ssl/certs/ssl-cert-snakeoil.pem /etc/pve/pve-root-ca.pem; do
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

# Public SSH files are classified by their final component, never by a word
# elsewhere in the line. Batch the root/suffix/quotation matrix, checking every
# physical line in both modes so one rejected path cannot mask another bypass.
python3 - <<'PY'
import json
import pathlib
import re
import subprocess

filename = 'public_key_paths_test.go'
failures = 0


def check_paths(name, lines, expected, category='private home key or credential path'):
    global failures
    pathlib.Path(filename).write_text('\n'.join(lines) + '\n')
    subprocess.run(['git', 'add', '--', filename], check=True)
    for mode in ('tree', 'index'):
        command = ['bash', 'scripts/check-public-hygiene.sh']
        if mode == 'index':
            command.append('--cached')
        result = subprocess.run(command, capture_output=True, text=True)
        starts = []
        number = 1
        for line in lines:
            starts.append(number)
            number += line.count('\n') + 1
        wanted = {f'FAIL: {category}\n  {filename}:{n}' for n in starts}
        diagnostics = re.findall(r'FAIL: [^\n]+\n  [^\n]+', result.stdout)
        found = set(diagnostics)
        valid = (result.returncode == expected and not result.stderr)
        if expected:
            # Exact diagnostic text also proves no synthetic value is printed.
            valid = valid and found == wanted and result.stdout == '\n'.join(diagnostics) + '\n'
        else:
            valid = valid and result.stdout == 'public hygiene: OK\n'
        print(f'{"ok  " if valid else "FAIL"} public SSH {name} ({mode}, {len(lines)} lines)')
        failures += not valid
    subprocess.run(['git', 'rm', '-q', '--cached', '--', filename], check=True)
    pathlib.Path(filename).unlink()


def spellings(value):
    return [value, "'" + value + "'", '"' + value + '"', '`' + value + '`',
            json.dumps(value), 'var path = ' + json.dumps(value), 'var path = `' + value + '`']


# All eight merged WP-5 shapes, with both separators and plain/quoted forms.
guest = 'guest/home/' + '.ssh/' + 'authorized_keys'
target = '/root/' + '.ssh/' + 'authorized_keys'
wp5 = [
    'backup=' + target + '.pre-codex-key-$stamp',
    'missing=' + target + '.missing-pre-codex-key-$stamp',
    'chown() { [ "$#" -eq 2 ] && [ "$2" = "$WP5_CASE/' + guest + '" ]; }',
    'chmod() { [ "$#" -eq 2 ] && [ "$1" = 600 ] && [ "$2" = "$WP5_CASE/' + guest + '" ]; }',
    '[ "$#" -eq 3 ] && [ "$1" = -c ] && [ "$2" = "%a" ] && [ "$3" = "$WP5_CASE/' + guest + '" ] || return 95',
    "Set-Content -LiteralPath (Join-Path $root '" + guest + "') -Value 'existing-synthetic-key'",
    "Assert ((Get-Content -LiteralPath (Join-Path $Case.Root '" + guest + "') -Raw).Trim() -eq 'existing-synthetic-key')",
    "$keys = @(Get-Content -LiteralPath (Join-Path $case.Root '" + guest + "'))",
]
check_paths('WP-5 expressions', [line for value in wp5 for line in (value, value.replace('/', '\\'))], 0)
check_paths('WP-5 path spellings', [line for value in (guest, '$WP5_CASE/' + guest,
            target + '.pre-codex-key-$stamp', target + '.missing-pre-codex-key-$stamp')
            for path in (value, value.replace('/', '\\')) for line in spellings(path)], 0)

roots = [
    '/home/fixture', '/root', '~', '/Users/fixture', '/uSeRs/fixture',
    '/var/lib/fixture', '/var/home/fixture', '/srv/fixture', '/export/home/fixture', '/custom/fixture',
    'C:\\' + 'uSeRs\\test', 'c:\\' + 'users\\test', 'C:/' + 'USERS/test', 'c:\\' + 'UsErS/test',
    'C:\\\\' + 'uSeRs\\\\test', r'C:\Windows\ServiceProfiles\LocalService',
    'd:/WINDOWS/system32/config/systemprofile', r'E:\custom\fixture',
    r'\\fixture-server\share\fixture', '//fixture-server/share/fixture', r'\\fixture-server/share\fixture',
    r'\\?\C:\custom\fixture', r'\\?\UNC\fixture-server\share\fixture',
    '/Users/fixture/Library/Application Support', '/custom/fixture/archive folder',
    'C:\\' + 'Users\\test\\App Data', r'C:\Windows\ServiceProfiles\LocalService\App Data',
    r'\\fixture-server\shared folder', 'D:/custom/fixture/archive folder',
]
suffixes = ['', '.bak', '.old', '~', '.orig', '.save', '.20261014', '.20261014T120000Z']
public_names = ['authorized_keys', 'authorized_keys2', 'known_hosts']
public_suffixes = suffixes + ['.pre-codex-key-$stamp', '.missing-pre-codex-key-$stamp',
                             '.pre-codex-key-__STAMP__', '.missing-pre-codex-key-__STAMP__']
ssh_directory = '/' + '.ssh/'
check_paths('public leaf matrix', [line for root in roots for leaf in public_names
            for suffix in public_suffixes for line in spellings(root + ssh_directory + leaf + suffix)], 0)

private_names = ['id_rsa', 'id_ed25519', 'client.pem', 'signing.key']
check_paths('private backup matrix', [line for root in roots for leaf in private_names
            for suffix in suffixes for line in spellings(root + ssh_directory + leaf + suffix)], 1)
decoys = ['authorized_keys/id_rsa', 'authorized_keys2/id_ed25519.old', 'known_hosts/client.pem',
          'authorized_keys.pre-copy/id_rsa.bak', 'id_rsa.authorized_keys?', 'id_ed25519.authorized_keys2',
          'id_rsa.known_hosts', 'authorized_keys.pem', 'authorized_keys2.key', 'known_hosts.p12',
          'authorized_keys-extra', 'authorized_keys.pre-', 'authorized_keys.missing-',
          'authorized_keys.pre-copy.pem', 'known_hosts.old.key',
          'id_rsa/authorized_keys', 'client.pem/known_hosts', '.codex-accounts/authorized_keys',
          'secret-material/known_hosts', 'token-store/authorized_keys2']
check_paths('public-name decoys', [line for root in roots for leaf in decoys
            for line in spellings(root + ssh_directory + leaf)], 1)
check_paths('Unix case remains exact', [target.upper(), target.replace('authorized_keys', 'AUTHORIZED_KEYS')], 1)
check_paths('Windows public case', [r'E:\custom' + r'\.SSH\AUTHORIZED_KEYS.OLD',
                                  r'\\fixture-server\share' + r'\.SSH\KNOWN_HOSTS'], 0)

# R5-A: each expression is one shell word, not a public quoted fragment. Pair
# every spelling with its complete literal; check Bash's lexical result without
# reading files or expanding any variables. Windows paths use forward slashes
# here, and quoted backslashes below, so the expressions also have Bash semantics.
word_pairs = []
public_words = []
filename = 'shell_words.sh'
for root in ('/root', '/home/fixture', '/Users/fixture', '/custom/fixture',
             'E:/custom/fixture', '//fixture-server/share/fixture'):
    directory = root + ssh_directory
    for leaf in public_names:
        public = directory + leaf
        for tail in ('.pem', '_id_ed25519', '.old.key'):
            literal = public + tail
            for word in ("'" + public + "'" + tail,
                         '"' + public + '"' + tail,
                         public + "''" + tail, public + '""' + tail,
                         "'" + public + "''" + tail + "'",
                         '"' + public + '"' + "'" + tail + "'",
                         "'" + public + "'\\" + tail,
                         "'" + public + "'\\\n" + tail,
                         '"' + public + '\\\n' + tail + '"'):
                word_pairs.append((word, literal))
        for prefix, tail in (('PRIVATE_', ''), ('id_rsa_', '.pem')):
            literal = directory + prefix + leaf + tail
            word_pairs.extend([
                ("'" + directory + prefix + "'" + leaf + tail, literal),
                ('"' + directory + prefix + '"' + "'" + leaf + "'" + tail, literal),
                (directory + "'" + prefix + "'" + leaf + "''" + tail, literal),
            ])
        # Split inside the public name, with both harmless and private endings.
        for join in ("''", '""', "'" + leaf[:4] + "'", '"' + leaf[:4] + '"'):
            head = public if join in ("''", '""') else directory
            rest = '' if join in ("''", '""') else leaf[4:]
            public_words.append(head + join + rest)
            word_pairs.append((head + join + rest + '.pem', public + '.pem'))
        public_words.extend(["'" + directory + leaf[:4] + "''" + leaf[4:] + "'",
                             '"' + directory + leaf[:4] + '""' + leaf[4:] + '"',
                             directory + leaf[:4] + '\\\n' + leaf[4:],
                             '"' + public + '"' + "'.bak'"])
for root in (r'E:\custom\fixture', r'\\fixture-server\share\fixture'):
    for leaf in public_names:
        public = root + '\\' + '.ssh' + '\\' + leaf
        for tail in ('.pem', '_id_ed25519'):
            word_pairs.append(("'" + public + "'" + tail, public + tail))
        public_words.append("'" + public[:-4] + "''" + public[-4:] + "'")

# The root can itself cross a quote boundary, leaving no complete raw path.
for public in (target, 'E:/custom/fixture' + ssh_directory + 'known_hosts'):
    for cut in (1, 2, 3):
        word = "'" + public[:cut] + "'" + public[cut:]
        public_words.append(word)
        word_pairs.append((word + '.pem', public + '.pem'))
for char in ('\u00a0', '\u2003', '\v', '\f', '\r'):
    # These are filename characters, not shell word separators.
    word_pairs.append(("'" + target + "'" + char + '.pem', target + char + '.pem'))

script = '\n'.join("printf '%s\\0' " + word for word, _ in word_pairs)
resolved = subprocess.run(['bash', '--noprofile', '--norc', '-c', script],
                          capture_output=True, check=True)
assert not resolved.stderr
assert resolved.stdout.decode().split('\0')[:-1] == [literal for _, literal in word_pairs]
check_paths('R5-A concatenated private words', [word for word, _ in word_pairs], 1)
check_paths('R5-A equivalent complete literals', ["'" + literal + "'" for _, literal in word_pairs], 1)
check_paths('R5-A complete public words', public_words, 0)
check_paths('R5-A undetermined words fail closed',
            ["'" + target, '"' + target, target + '\\',
             "'" + target + "'${SUFFIX}", "'" + target + "'$(suffix)",
             "'" + target + "'.pre-$(suffix)", "'" + target + "'*.pem",
             "'" + target + "'.bak{.pem,}", "'" + target + "'.bak[ab]",
             "'" + target + "'$''", "'" + target + "'`suffix`"], 1)

# R5-B: Unicode case folding must never widen the documented ASCII grammar.
check_paths('R5-B non-ASCII backup suffixes',
            [root + ssh_directory + leaf + suffix + char
             for root in ('/root', 'E:/custom/fixture', r'E:\custom\fixture')
             for leaf in public_names for suffix in ('.pre-copy-', '.missing-copy-')
             for char in ('\u0130', '\u0131', '\u017f', '\u212a')], 1)
check_paths('R5-B non-ASCII public names',
            ['E:/custom/fixture' + ssh_directory + leaf
             for leaf in ('author\u0130zed_keys', 'author\u0131zed_keys', 'authorized_key\u017f',
                          'authorized_\u212aeys', 'known_ho\u017fts', '\u212anown_hosts')], 1)
filename = 'public_key_paths_test.go'
for suffix in ('', '.bak'):
    public = target + suffix
    private = '/root/' + '.ssh/' + 'id_rsa.old'
    check_paths('adjacent private paths', [public + ' ' + private, private + ' ' + public,
                '"' + public + ' ' + private + '"', '"' + private + ' ' + public + '"'], 1)
    for material, category in [('-----BEGIN ' + 'OPENSSH PRIVATE KEY-----', 'private key block'),
                               ('ghp_' + '7' * 36, 'credential-shaped token'),
                               ('{"access_' + 'token":"synthetic-auth-value"}', 'OAuth/auth JSON value')]:
        check_paths('adjacent credentials', [public + ' ' + material, material + ' ' + public], 1, category)

raise SystemExit(bool(failures))
PY
rc=$?
assert 'public SSH path component regressions' '[ "$rc" -eq 0 ]'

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

# Static fallback only: the behavioral suite still requires PowerShell and bash.
# Check executable guard text and call ordering, not just a matching comment.
inject="$here/../deploy/proxmox/Inject-AuthorizedKey.ps1"
out=$(awk '
  /^if \(\$VmUser -cnotmatch / && index($0, "\\A[a-z_][a-z0-9_-]{0,31}\\z") && /throw/ { guard = NR }
  /^function / && !first_function { first_function = NR }
  END { exit !(guard && first_function && guard < first_function) }
' "$inject"); rc=$?
assert "key injection validates username grammar before any target contact" '[ "$rc" -eq 0 ]'
check_lxc_template_preflight() {
  awk '
    # Strip line and block comments, preserving quoted text on each source line.
    function uncomment(line, result, i, c, pair, quote) {
      for (i = 1; i <= length(line); i++) {
        c = substr(line, i, 1); pair = substr(line, i, 2)
        if (block) {
          if (pair == "<#") { block++; i++ }
          else if (pair == "#>") { block--; i++ }
        } else if (quote != "") {
          result = result c
          if (c == "`" && quote == "\"") { result = result substr(line, ++i, 1) }
          else if (c == quote) { quote = "" }
        } else if (pair == "<#") {
          block++; i++; result = result " "
        } else if (c == "#") {
          break
        } else {
          result = result c
          if (c == "\"" || c == sprintf("%c", 39)) quote = c
        }
      }
      return result
    }
    {
      $0 = uncomment($0)
      sub(/[[:space:]]+$/, "")
    }
    /^[[:space:]]*function[[:space:]]+Assert-LxcInjectionTarget[[:space:](]/ {
      definitions++; in_guard = 1; body = ""; depth = 0
    }
    in_guard {
      body = body " " $0
      braces = $0
      depth += gsub(/\{/, "", braces) - gsub(/\}/, "", braces)
      if (depth == 0) {
        # Deliberately accept only this small, direct body. Extra statements,
        # early returns or nested conditions require a fresh behavioral review.
        gsub(/[[:space:]]+/, " ", body)
        if (body ~ /^ function Assert-LxcInjectionTarget\(\[int\]\$Id\) \{ if \(Test-LxcTemplate \$Id\) \{ throw "raw-image injection is disabled for LXC templates" \} \}$/) refusal = NR
        in_guard = 0
      }
      next
    }
    /^foreach \(\$id in \$LxcId\) \{ Assert-LxcInjectionTarget \$id \}$/ { calls++; preflight = NR }
    /^if \(\$WhatIf\)/ && !preview { preview = NR }
    /^Invoke-Pve "install / && !staging { staging = NR }
    END {
      exit !(definitions == 1 && !in_guard && !block && refusal && calls == 1 &&
        preflight && preview && staging && refusal < preflight &&
        preflight < preview && preview < staging)
    }
  ' "$1"
}
check_lxc_template_preflight "$inject"; rc=$?
assert "key injection refuses raw templates during preflight before staging" '[ "$rc" -eq 0 ]'

# Mutate copies of the actual utility: the batch call stays intact when its callee
# is disabled. Negative fixtures must fail the same check used above; the final
# positive control keeps the active guard with multiline formatting and comments.
for mutation in comment-return noop-return return-only early-return wrong-condition \
  detached-refusal block-comment inline-block duplicate-callee missing-preflight \
  late-preflight commented-active; do
  fixture="$tmp/$mutation.ps1"
  if ! awk -v mutation="$mutation" '
    /^  if \(Test-LxcTemplate \$Id\) \{ throw / {
      guards++
      if (mutation == "comment-return") {
        print "  # throw \"raw-image injection is disabled for LXC templates\""
        print "  return"
      } else if (mutation == "noop-return") {
        print "  if (Test-LxcTemplate $Id) { return } # throw \"raw-image injection is disabled for LXC templates\""
      } else if (mutation == "return-only") {
        print "  return"
      } else if (mutation == "early-return") {
        print "  return"; print
      } else if (mutation == "wrong-condition") {
        sub(/Test-LxcTemplate \$Id/, "$false"); print
      } else if (mutation == "detached-refusal") {
        print "  if (Test-LxcTemplate $Id) { return }"
        print "  throw \"raw-image injection is disabled for LXC templates\""
      } else if (mutation == "block-comment") {
        print "  <#"; print; print "  #>"; print "  return"
      } else if (mutation == "inline-block") {
        print "  if (Test-LxcTemplate $Id) { <# throw \"raw-image injection is disabled for LXC templates\" #> return }"
      } else if (mutation == "commented-active") {
        print "  <# return; <# nested comment #> } #>"
        print "  if (Test-LxcTemplate $Id) { # return"
        print "    throw \"raw-image injection is disabled for LXC templates\" # }"
        print "  }"
      } else {
        print
      }
      next
    }
    /^foreach \(\$id in \$LxcId\) \{ Assert-LxcInjectionTarget \$id \}$/ {
      calls++
      if (mutation == "missing-preflight") { print "# " $0; next }
      if (mutation == "late-preflight") { call = $0; next }
      if (mutation == "duplicate-callee") {
        print "function Assert-LxcInjectionTarget([int]$Id) { return }"
      }
    }
    { print }
    /^Invoke-Pve "install / && mutation == "late-preflight" { print call }
    END { if (guards != 1 || calls != 1) exit 2 }
  ' "$inject" > "$fixture"; then
    echo "SETUP FAILED: key injection mutation $mutation"; exit 2
  fi
  check_lxc_template_preflight "$fixture"; rc=$?
  if [ "$mutation" = commented-active ]; then
    assert "key injection fallback accepts an active multiline guard with comments" '[ "$rc" -eq 0 ]'
  else
    assert "key injection fallback rejects $mutation" '[ "$rc" -eq 1 ]'
  fi
done
out=$(grep -nE 'Invoke-LxcRawTemplateInjection|qemu-nbd|pvesm path|mount "\$dev"' "$inject"); rc=$?
assert "key injection has no raw-image writer" '[ "$rc" -eq 1 ]'
# Legacy-guard: the real tree checked into this repo must pass, and a
# synthetic unguarded entry point in a scratch tree must fail.
top=$(cd "$here/.." && pwd)
out=$(LEGACY_GUARD_ROOT="$top" bash scripts/check-legacy-guard.sh 2>&1); rc=$?
assert "legacy guard passes on the repository tree" '[ "$rc" -eq 0 ]'
assert "legacy guard reports the checked entry points" 'printf "%s" "$out" | grep -q "legacy guard: OK"'
guardrepo="$tmp/guardrepo"
setup "$real_git" init -q "$guardrepo"
mkdir -p "$guardrepo/deploy/bootstrap/stages" "$guardrepo/deploy/worker" "$guardrepo/scripts"
setup cp "$here/check-legacy-guard.sh" "$guardrepo/scripts/"
printf 'throw "Legacy V2 bootstrap is retired and frozen and refuses to run."\n' > "$guardrepo/deploy/bootstrap/Assert-LegacyRetired.ps1"
printf 'throw "Legacy V2 bootstrap is retired and frozen and refuses to run."\n' > "$guardrepo/deploy/worker/Prepare-AgentRuntime.ps1"
printf '. "$PSScriptRoot\\..\\Common.ps1"\n' > "$guardrepo/deploy/bootstrap/stages/20-destroy.ps1"
(cd "$guardrepo" && setup git add -A && setup git -c commit.gpgsign=false -c core.hooksPath="$tmp/nohooks" -c user.name=test -c user.email=test@example.invalid commit -q -m "synthetic unguarded stage")
out=$(LEGACY_GUARD_ROOT="$guardrepo" bash "$guardrepo/scripts/check-legacy-guard.sh" 2>&1); rc=$?
assert "legacy guard fails on a synthetic unguarded stage" '[ "$rc" -ne 0 ]'
assert "legacy guard names the synthetic stage" 'printf "%s" "$out" | grep -q "20-destroy.ps1"'

# All fixtures below are source text only; never run a bootstrap script.
guard='throw "Legacy V2 bootstrap is retired and frozen and refuses to run."'
stage="$guardrepo/deploy/bootstrap/stages/20-destroy.ps1"
helper="$guardrepo/deploy/bootstrap/Assert-LegacyRetired.ps1"
guard_check() { # name, expected exit (zero/nonzero), expected diagnostic path
  out=$(LEGACY_GUARD_ROOT="$guardrepo" bash "$guardrepo/scripts/check-legacy-guard.sh" 2>&1); rc=$?
  if [ "$2" = zero ]; then
    assert "$1" '[ "$rc" -eq 0 ]'
  else
    # Require the named file to fail: an unrelated bad file cannot mask a bypass.
    bad_path="$3"
    assert "$1" '[ "$rc" -ne 0 ] && printf "%s" "$out" | grep -qF "$bad_path"'
  fi
}
stage_rejected() { guard_check "$1" nonzero 'deploy/bootstrap/stages/20-destroy.ps1'; }
printf '%s\n' "$guard" > "$stage"
guard_check "legacy guard accepts an inline literal throw" zero
printf '\357\273\277# ordinary comment\r\n\r\n%s\r\n' "$guard" > "$stage"
guard_check "legacy guard accepts a leading BOM, comments and CRLF" zero

printf '# %s\nWrite-Output "synthetic body"\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a throw hidden in a line comment"
printf '# comment\rWrite-Output "synthetic body"\n%s\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a bare CR hiding code after a comment"
printf '<#\n%s\n#>\nWrite-Output "synthetic body"\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a throw hidden in a block comment"
printf '\044text = @\047\n%s\n\047@\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a throw hidden in a here-string"
printf "'%s'\n" "$guard" > "$stage"
stage_rejected "legacy guard rejects a quoted throw"
printf '. "$PSScriptRoot\\..\\Common.ps1" # Assert-LegacyRetired.ps1\n' > "$stage"
stage_rejected "legacy guard rejects a guard filename in a comment"
printf '. "$PSScriptRoot\\missing\\Assert-LegacyRetired.ps1"\n' > "$stage"
stage_rejected "legacy guard rejects a nonexistent helper lookup"
printf '. "$PSScriptRoot\\..\\Assert-LegacyRetired.ps1"\n' > "$stage"
stage_rejected "legacy guard rejects even an existing helper lookup"
printf 'Write-Output "synthetic body"\n%s\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a throw after other code"
printf 'param()\n%s\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a param block before the throw"
printf 'param($Value = (Write-Output "synthetic default"))\n. "$PSScriptRoot\\..\\Assert-LegacyRetired.ps1"\n' > "$stage"
stage_rejected "legacy guard rejects executable parameter defaults"
printf 'param(); Write-Output "synthetic body"\n. "$PSScriptRoot\\..\\Assert-LegacyRetired.ps1"\n' > "$stage"
stage_rejected "legacy guard rejects statements on the param line"
printf '[CmdletBinding()]\nparam()\n. "$PSScriptRoot\\..\\Assert-LegacyRetired.ps1"\n' > "$stage"
stage_rejected "legacy guard rejects attributes before the throw"
printf 'return\n%s\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a return before the throw"
printf 'if ($false) {\n%s\n}\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a conditional throw"
printf 'try {\n%s\n} catch {}\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a caught throw"
printf '%s # trailing text\n' "$guard" > "$stage"
stage_rejected "legacy guard requires the exact literal statement"
printf '#ReQuIrEs -Modules SyntheticModule\n%s\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects pre-execution module requirements"
printf '%s\n#requires -Modules SyntheticModule\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects requirements even below the throw"
printf '%s `\n+ (Write-Output "synthetic operand")\n' "$guard" > "$stage"
stage_rejected "legacy guard rejects a continued throw expression"

# A later trap applies to the whole script scope, including the first throw.
# Keep both independent review probes verbatim as source-only negative controls.
printf '%s\n' "$guard" 'trap { continue }' 'Write-Output "synthetic body reached"' > "$stage"
stage_rejected "legacy guard rejects the review trap-continue bypass"
printf '%s\n' "$guard" 'trap { New-Item -ItemType Directory "synthetic-output"; continue }' > "$stage"
stage_rejected "legacy guard rejects the review trap-side-effect bypass"

# The archival format permits comments only after the guard, not a denylist of
# commands. These cases must each fail even though the first line is exact.
for later in \
  'TrAp [System.Exception] { continue }' \
  'exit 0' \
  'return' \
  '$ErrorActionPreference = "SilentlyContinue"' \
  'Set-Variable ErrorActionPreference Ignore' \
  'Set-StrictMode -Off' \
  'Remove-Item Function:\throw' \
  'Remove-Item Function:\Assert-LegacyRetired' \
  'function throw { return }' \
  'function Assert-LegacyRetired { return }' \
  'Set-Alias throw Write-Output' \
  'Write-Output "synthetic body reached"' \
  '. "synthetic-helper.ps1"' \
  '& { Write-Output "synthetic body reached" }' \
  '{ Write-Output "synthetic body reached" }.Invoke()' \
  '{ exit 0 }' \
  'using module SyntheticModule'; do
  printf '%s\n%s\n' "$guard" "$later" > "$stage"
  stage_rejected "legacy guard rejects executable archive content: $later"
done

printf '%s\n' "$guard" '<#' 'trap { continue }' 'exit 0' 'return' \
  '$ErrorActionPreference = "Ignore"' '#>' '# ordinary final comment' > "$stage"
guard_check "legacy guard accepts inert archival block comments" zero
printf '\357\273\277# ordinary comment\r\n%s\r\n<#\r\nreturn\r\n#>\r\n' "$guard" > "$stage"
guard_check "legacy guard accepts a BOM and CRLF with archival comments" zero

printf '%s\n' "$guard" '<#' 'archived source' '#> trap { continue }' > "$stage"
stage_rejected "legacy guard rejects code on the archive closing line"
printf '%s\n' "$guard" '<#' 'archived source' '#>' 'trap { continue }' > "$stage"
stage_rejected "legacy guard rejects code after the archive"
printf '%s\n' "$guard" '<# trap { continue } #>' > "$stage"
stage_rejected "legacy guard requires a standalone archive opening delimiter"
printf '%s\n' "$guard" '<#' 'archived source' > "$stage"
stage_rejected "legacy guard rejects an unterminated archive"
printf '%s\n' "$guard" '<#' '<# nested comment #>' '#>' > "$stage"
stage_rejected "legacy guard rejects nested archive delimiters"
printf '%s\n' "$guard" '<#' '"#>"' 'trap { continue }' '#>' > "$stage"
stage_rejected "legacy guard rejects a quoted archive closing delimiter"
printf '%s\n' "$guard" '<#' '#requires -Modules SyntheticModule' '#>' > "$stage"
stage_rejected "legacy guard still rejects requirements inside an archive"
printf '%s\n<#\n' "$guard" > "$stage"
printf '\000#>\n' >> "$stage"
stage_rejected "legacy guard rejects NUL in an archive"
printf '%s\n<#\n' "$guard" > "$stage"
printf '\357\273\277#>\n' >> "$stage"
stage_rejected "legacy guard rejects a misplaced BOM in an archive"

rm "$stage"
stage_rejected "legacy guard rejects a missing tracked entry point"
printf '%s\n' "$guard" > "$stage"

# The worker installer is required independently of Git enumeration, just like
# the compatibility helper. Reuse the actual checker for every negative control.
installer="$guardrepo/deploy/worker/Prepare-AgentRuntime.ps1"
installer_rejected() { guard_check "$1" nonzero 'deploy/worker/Prepare-AgentRuntime.ps1'; }
for prefix in \
  'param($RepoRoot = (Resolve-Path "."))' \
  '[CmdletBinding()]' \
  'return' \
  'go build ./cmd/agentd'; do
  printf '%s\n%s\n' "$prefix" "$guard" > "$installer"
  installer_rejected "legacy installer rejects code before refusal: $prefix"
done
printf '# %s\ngo build ./cmd/agentd\n' "$guard" > "$installer"
installer_rejected "legacy installer rejects a commented refusal"
printf 'if ($Apply) {\n%s\n}\n' "$guard" > "$installer"
installer_rejected "legacy installer rejects a switch-dependent refusal"
printf 'if (!$env:SYNTHETIC_BYPASS) {\n%s\n}\n' "$guard" > "$installer"
installer_rejected "legacy installer rejects an environment bypass"
printf '. "$PSScriptRoot/../bootstrap/Assert-LegacyRetired.ps1"\n' > "$installer"
installer_rejected "legacy installer cannot delegate refusal to a helper"
for later in 'trap { continue }' 'go build ./cmd/agentd' 'exit 0'; do
  printf '%s\n%s\n' "$guard" "$later" > "$installer"
  installer_rejected "legacy installer rejects executable archive content: $later"
done
printf '%s\n' "$guard" '<#' 'param([switch]$Apply)' 'go build ./cmd/agentd' '#>' > "$installer"
guard_check "legacy installer accepts only an inert archived body" zero
rm "$installer"
installer_rejected "legacy installer rejects a missing tracked file"
setup git -C "$guardrepo" rm --cached deploy/worker/Prepare-AgentRuntime.ps1
installer_rejected "legacy installer remains mandatory when absent from the index"
setup ln -s ../bootstrap/Assert-LegacyRetired.ps1 "$installer"
installer_rejected "legacy installer rejects a symlink to a guarded helper"
rm "$installer"
printf 'go build ./cmd/agentd\n' > "$installer"
installer_rejected "legacy installer rejects an untracked unguarded file"
printf '%s\n' "$guard" > "$installer"
guard_check "legacy installer accepts a guarded untracked file" zero
setup git -C "$guardrepo" add deploy/worker/Prepare-AgentRuntime.ps1

for prefix in 'return' 'if ($false) {' 'Write-Output "synthetic mutation"'; do
  printf '%s\n%s\n' "$prefix" "$guard" > "$helper"
  [ "$prefix" != 'if ($false) {' ] || printf '}\n' >> "$helper"
  guard_check "legacy guard rejects an ineffective helper: $prefix" nonzero 'deploy/bootstrap/Assert-LegacyRetired.ps1'
done
rm "$helper"
guard_check "legacy guard detects a missing tracked helper" nonzero 'deploy/bootstrap/Assert-LegacyRetired.ps1'
printf '%s\n' "$guard" > "$helper"

common="$guardrepo/deploy/bootstrap/Common.ps1"
printf 'New-Item -ItemType Directory "synthetic-output"\n' > "$common"
setup git -C "$guardrepo" add deploy/bootstrap/Common.ps1
guard_check "legacy guard rejects unguarded Common.ps1" nonzero 'deploy/bootstrap/Common.ps1'
printf '%s\n' "$guard" > "$common"

mkdir -p "$guardrepo/deploy/bootstrap/v3"
manifest="$guardrepo/deploy/bootstrap/v3/Invoke-V3Migration.ps1"
setup cp "$top/deploy/bootstrap/v3/Invoke-V3Migration.ps1" "$manifest"
setup git -C "$guardrepo" add deploy/bootstrap/v3/Invoke-V3Migration.ps1
guard_check "legacy guard allows the audited read-only V3 manifest" zero
extra="$guardrepo/deploy/bootstrap/v3/Synthetic-Mutation.ps1"
printf 'New-Item -ItemType Directory "synthetic-output"\n' > "$extra"
setup git -C "$guardrepo" add deploy/bootstrap/v3/Synthetic-Mutation.ps1
guard_check "legacy guard rejects new unguarded V3 entry points" nonzero 'deploy/bootstrap/v3/Synthetic-Mutation.ps1'
printf '%s\n' "$guard" > "$extra"
guard_check "legacy guard accepts all guarded synthetic entry points" zero

untracked="$guardrepo/deploy/bootstrap/Synthetic-New.PS1"
printf 'Write-Output "synthetic body"\n' > "$untracked"
guard_check "legacy guard checks untracked scripts and uppercase extensions" nonzero 'deploy/bootstrap/Synthetic-New.PS1'
printf '%s\n' "$guard" > "$untracked"
rm "$stage"
setup ln -s ../Assert-LegacyRetired.ps1 "$stage"
stage_rejected "legacy guard rejects a symlink instead of an inline script"
rm "$stage"
printf '%s\n' "$guard" > "$stage"

mkdir "$tmp/bin-list"
cat > "$tmp/bin-list/git" <<EOF
#!/usr/bin/env bash
[ "\$1" = ls-files ] && exit 2
exec "$real_git" "\$@"
EOF
chmod +x "$tmp/bin-list/git"
out=$(PATH="$tmp/bin-list:$PATH" LEGACY_GUARD_ROOT="$guardrepo" bash "$guardrepo/scripts/check-legacy-guard.sh" 2>&1); rc=$?
assert "legacy guard fails when file enumeration fails" '[ "$rc" -ne 0 ]'
assert "legacy guard does not report OK after enumeration failure" '! printf "%s" "$out" | grep -q "legacy guard: OK"'

# Runner policy: check the real workflow and independent synthetic workflows.
policy="$here/check-ci-runner-policy.sh"
out=$(bash "$policy" 2>&1); rc=$?
assert "CI workflow guards every self-hosted job" '[ "$rc" -eq 0 ]'

guard="github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository"
workflow="$tmp/workflow.yml"
cat > "$workflow" <<EOF
jobs:
  guarded:
    if: $guard
    runs-on: [self-hosted, Linux, X64]
  deferred:
    runs-on: self-hosted
    if: \${{ false && ($guard) }}
EOF
out=$(bash "$policy" "$workflow" 2>&1); rc=$?
assert "runner policy accepts guarded and deferred jobs" '[ "$rc" -eq 0 ]'

# A second job must not inherit the first job guard, even if a comment or step
# contains the expected expression. Cover inline and block runner labels.
for runner in '[self-hosted, Linux, X64]' self-hosted $'\n      - self-hosted\n      - Linux'; do
  cat > "$workflow" <<EOF
jobs:
  guarded:
    if: $guard
    runs-on: self-hosted
  unguarded:
    # if: $guard
    runs-on: $runner
    steps:
      - if: $guard
        run: echo synthetic
EOF
  out=$(bash "$policy" "$workflow" 2>&1); rc=$?
  assert "runner policy rejects an unguarded job with inline or block labels" '[ "$rc" -eq 1 ]'
done

for condition in 'false' "$guard || true" "github.event_name != 'pull_ request' || github.event.pull_request.head.repo.full_name == github.repository"; do
  cat > "$workflow" <<EOF
jobs:
  unsafe:
    if: \${{ $condition }}
    runs-on: self-hosted
EOF
  out=$(bash "$policy" "$workflow" 2>&1); rc=$?
  assert "runner policy rejects a missing or weakened fork guard" '[ "$rc" -eq 1 ]'
done

cat > "$workflow" <<EOF
jobs:
  multiline:
    if: >-
      \${{ $guard }}
    runs-on:
      - self-hosted
      - Linux
  hosted:
    runs-on: ubuntu-latest
EOF
out=$(bash "$policy" "$workflow" 2>&1); rc=$?
assert "runner policy accepts a folded guard and hosted jobs" '[ "$rc" -eq 0 ]'

# Review probes: equivalent YAML and unresolved routing must never imply hosted.
reject_policy() {
  out=$(bash "$policy" "$workflow" 2>&1); rc=$?
  assert "runner policy rejects $1" '[ "$rc" -eq 1 ]'
  assert "runner policy explains rejection of $1" \
    '[[ "$out" == *FAIL:* && "$out" != *"policy: OK"* ]]'
}
for runner in \
  '"runs-on": [self-hosted, Linux, X64]' \
  "'runs-on': [self-hosted, Linux, X64]" \
  'runs-on: ["self-\u0068osted", Linux, X64]' \
  '{runs-on: [self-hosted, Linux, X64], steps: [{run: echo synthetic}]}' \
  'runs-on: ${{ matrix.runner }}' \
  'runs-on: ${{ inputs.runner }}' \
  'runs-on: custom-linux' \
  'runs-on: "ubuntu-latest"' \
  'runs-on: [ubuntu-latest, custom-linux]' \
  'uses: ./.github/workflows/worker.yml'; do
  cat > "$workflow" <<EOF
jobs:
  unsafe:
    $runner
EOF
  reject_policy "$runner without a guard"
done

# Recreate the complete-workflow mutation, not just a miniature YAML example.
awk '
  /^  go:$/ { gojob = 1 }
  gojob && /^    if:/ { next }
  gojob && /^    runs-on:/ { sub(/runs-on:/, "\"runs-on\":"); gojob = 0 }
  { print }
' "$here/../.github/workflows/ci.yml" > "$workflow"
reject_policy "the real workflow with an unguarded quoted Go runner key"

cat > "$workflow" <<'EOF'
jobs:
  unsafe:
    runs-on: ${{ matrix.runner }}
    strategy:
      matrix:
        runner: [self-hosted]
    steps:
      - run: echo synthetic
EOF
reject_policy "a matrix-derived self-hosted runner"

mkdir -p "$tmp/reusable/.github/workflows"
cat > "$tmp/reusable/.github/workflows/worker.yml" <<'EOF'
on: workflow_call
jobs:
  worker:
    runs-on: self-hosted
    steps:
      - run: echo synthetic
EOF
cat > "$workflow" <<'EOF'
on: pull_request
jobs:
  unsafe:
    uses: ./.github/workflows/worker.yml
EOF
setup cp "$workflow" "$tmp/reusable/.github/workflows/caller.yml"
out=$(cd "$tmp/reusable" && bash "$policy" .github/workflows/caller.yml 2>&1); rc=$?
assert "runner policy rejects the local reusable caller/callee probe" '[ "$rc" -eq 1 ]'
out=$(bash "$policy" "$tmp/reusable/.github/workflows/worker.yml" 2>&1); rc=$?
assert "runner policy rejects the unguarded reusable callee" '[ "$rc" -eq 1 ]'

for trigger in 'on: pull_request_target' 'on: [push, workflow_run]' \
  $'on:\n  workflow_run:\n    workflows: [CI]' \
  $'"on":\n  pull_request_target:' \
  'on: ["pull_request_\u0074arget"]'; do
  cat > "$workflow" <<EOF
$trigger
jobs:
  guarded:
    if: $guard
    runs-on: self-hosted
EOF
  reject_policy "an unsafe or unsupported trigger"
done

# Ambiguous syntax, duplicates and inherited fields must fail closed too.
for fields in \
  $'runs-on:\n      group: synthetic\n      labels: ubuntu-latest' \
  $'runs-on:\n      labels: self-hosted' \
  'runs-on: {labels: self-hosted}' \
  'runs-on: *runner' \
  'runs-on: &runner ubuntu-latest' \
  'runs-on: !!str ubuntu-latest' \
  $'<<: *template\n    runs-on: ubuntu-latest' \
  $'runs-on: ubuntu-latest\n    runs-on: self-hosted' \
  $'runs-on: self-hosted\n    if: false\n    if: true' \
  'name: missing runner' \
  $'runs-on: ubuntu-latest\n      self-hosted' \
  'runs-on: []'; do
  cat > "$workflow" <<EOF
jobs:
  unsafe:
    $fields
EOF
  reject_policy "ambiguous, inherited or unresolved job fields"
done

for mapping in 'unsafe: &template' 'unsafe: *template' \
  'unsafe: {runs-on: self-hosted}' '"unsafe":' "'unsafe':"; do
  cat > "$workflow" <<EOF
jobs:
  $mapping
    runs-on: self-hosted
EOF
  reject_policy "an unsupported job mapping"
done

for document in \
  $'on: push\non: workflow_run\njobs:\n  unsafe:\n    runs-on: ubuntu-latest' \
  $'jobs:\n  safe:\n    runs-on: ubuntu-latest\njobs:\n  unsafe:\n    runs-on: self-hosted' \
  $'jobs:\n  unsafe:\n    runs-on: ubuntu-latest\n  unsafe:\n    runs-on: self-hosted' \
  $'env:\n  RUNNER: &runner self-hosted\njobs:\n  unsafe:\n    runs-on: *runner' \
  $'jobs:\n  template: &template\n    runs-on: self-hosted\n  unsafe:\n    <<: *template' \
  $'jobs: &jobs\n  unsafe:\n    runs-on: ubuntu-latest' \
  $'jobs: {unsafe: {runs-on: self-hosted}}' \
  $'jobs:\n  unsafe:\n    runs-on: ubuntu-latest\n---\njobs:\n  unsafe:\n    runs-on: self-hosted' \
  $'on: push\n# decoy\302\205on: workflow_run\njobs:\n  unsafe:\n    runs-on: ubuntu-latest' \
  $'jobs:\n  unsafe:\n    runs-on: ubuntu-latest\n    steps:\n      - run: |\n          echo synthetic\342\200\250    uses: ./.github/workflows/worker.yml'; do
  printf '%s\n' "$document" > "$workflow"
  reject_policy "duplicate documents/keys or syntax hidden in comments and blocks"
done

# A guard never makes unsupported syntax acceptable.
cat > "$workflow" <<EOF
jobs:
  unsafe:
    if: $guard
    "runs-on": self-hosted
EOF
reject_policy "unsupported syntax even with the guard"

# Quoted and genuinely folded guards remain exact; a trailing OR stays unsafe.
cat > "$workflow" <<EOF
on: [push, pull_request, workflow_dispatch]
jobs:
  quoted:
    if: "$guard"
    runs-on: self-hosted
  folded:
    if: >-
      \${{ github.event_name != 'pull_request' ||
      github.event.pull_request.head.repo.full_name == github.repository }}
    runs-on:
      labels: [self-hosted, Linux]
  dynamic:
    if: $guard
    runs-on: \${{ matrix.runner }}
  reusable:
    if: $guard
    uses: ./.github/workflows/worker.yml
  grouped:
    if: $guard
    runs-on:
      group: synthetic
      labels: ubuntu-latest
  quoted_label:
    if: $guard
    runs-on: "ubuntu-latest"
  hosted_list:
    runs-on: [ubuntu-latest]
EOF
out=$(bash "$policy" "$workflow" 2>&1); rc=$?
assert "runner policy accepts exact quoted/folded guards and guarded indirect routing" '[ "$rc" -eq 0 ]'

# Literal/folded shell contents are data, never job fields or trigger declarations.
cat > "$workflow" <<'EOF'
jobs:
  hosted:
    runs-on:
      labels:
        - ubuntu-latest
    steps:
      - run: |
          jobs:
            decoy:
              runs-on: self-hosted
          on: pull_request_target
EOF
out=$(bash "$policy" "$workflow" 2>&1); rc=$?
assert "runner policy accepts hosted label mappings and ignores shell block decoys" '[ "$rc" -eq 0 ]'
sed 's/$/\r/' "$workflow" > "$tmp/crlf.yml"
out=$(bash "$policy" "$tmp/crlf.yml" 2>&1); rc=$?
assert "runner policy accepts the same workflow with CRLF lines" '[ "$rc" -eq 0 ]'

for condition in "\"$guard || true\"" "$guard || true" \
  "false && ($guard) || true"; do
  cat > "$workflow" <<EOF
jobs:
  unsafe:
    if: $condition
    runs-on: self-hosted
EOF
  reject_policy "a weakened guard after decoding"
done

: > "$workflow"
out=$(bash "$policy" "$workflow" 2>&1); rc=$?
assert "runner policy rejects an empty workflow" '[ "$rc" -ne 0 ]'
out=$(bash "$policy" "$tmp/missing.yml" 2>&1); rc=$?
assert "runner policy rejects a missing workflow" '[ "$rc" -ne 0 ]'

mkdir "$tmp/no-python"
bash_path=$(command -v bash)
out=$(PATH="$tmp/no-python" "$bash_path" "$policy" "$workflow" 2>&1); rc=$?
assert "runner policy fails closed when python3 is unavailable" \
  '[ "$rc" -eq 2 ] && [[ "$out" == *"requires python3"* ]]'

exit "$fail"
