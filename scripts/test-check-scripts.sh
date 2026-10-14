#!/usr/bin/env bash
# Regression tests for repository guards and administrative key-injection preflight.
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

exit "$fail"
