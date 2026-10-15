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
short="a@corp.example"
two="bc@corp.example"
inmsg="zz@corp.example"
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
