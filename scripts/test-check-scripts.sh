#!/usr/bin/env bash
# Regression tests for check-public-hygiene.sh and check-commit-identity.sh.
# Runs both scripts against a throwaway repository with synthetic values that are
# assembled at run time, so this file itself stays clean. Usage:
#   bash scripts/test-check-scripts.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
real_git=$(command -v git)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0
assert() { # name, shell condition
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi
}

repo="$tmp/repo"
"$real_git" init -q "$repo"
cd "$repo" || exit 2
git config user.name test
git config user.email test@example.invalid
git config core.autocrlf false
mkdir scripts
cp "$here/check-public-hygiene.sh" "$here/check-commit-identity.sh" scripts/

# Synthetic sensitive values (built so no regex matches this source file).
ip="10.$((1 + 1)).3.4"
cgnat="100.$((60 + 4)).9.9"
keypath="/root/demo_""key"
ula="fd$((10 + 2)):3456:789a::1"
printf 'host %s\nnode %s\npath %s\nv6 %s\n' "$ip" "$cgnat" "$keypath" "$ula" > leak.md
git add -A
git commit -qm "add synthetic leak"

out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "hygiene fails on synthetic values" '[ "$rc" -ne 0 ]'
assert "hygiene output hides the matched values" \
  '! printf "%s" "$out" | grep -qF -e "$ip" -e "$cgnat" -e "$keypath" -e "$ula"'
assert "hygiene output names file and line" 'printf "%s" "$out" | grep -q "leak.md:1"'
assert "hygiene catches every synthetic class" \
  '(for n in 1 2 3 4; do printf "%s" "$out" | grep -q "leak.md:$n" || exit 1; done)'

git rm -q leak.md
git commit -qm "remove synthetic leak"
out=$(bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "hygiene passes on a clean tree" '[ "$rc" -eq 0 ]'

# A failing search must not be reported as OK.
mkdir "$tmp/bin"
cat > "$tmp/bin/git" <<EOF
#!/usr/bin/env bash
if [ "\$1" = grep ]; then exit 2; fi
exec "$real_git" "\$@"
EOF
chmod +x "$tmp/bin/git"
out=$(PATH="$tmp/bin:$PATH" bash scripts/check-public-hygiene.sh 2>&1); rc=$?
assert "hygiene fails when git grep errors" '[ "$rc" -ne 0 ]'
assert "hygiene does not print OK when git grep errors" '! printf "%s" "$out" | grep -q "hygiene: OK"'

# Identity: non-noreply addresses fail and are never printed, even one-character ones.
short="a@corp.example"
two="bc@corp.example"
inmsg="zz@corp.example"
echo one > one.txt; git add one.txt
GIT_AUTHOR_EMAIL="$short" GIT_COMMITTER_EMAIL="$two" git commit -qm "contact $inmsg"
out=$(bash scripts/check-commit-identity.sh HEAD~1..HEAD 2>&1); rc=$?
assert "identity fails on personal addresses" '[ "$rc" -ne 0 ]'
assert "identity output hides the addresses" \
  '! printf "%s" "$out" | grep -qF -e "$short" -e "$two" -e "$inmsg" -e "corp.example"'
assert "identity reports author, committer and message" \
  'printf "%s" "$out" | grep -q author && printf "%s" "$out" | grep -q committer && printf "%s" "$out" | grep -q message'

echo two > two.txt; git add two.txt
GIT_AUTHOR_EMAIL="123+someone@users.noreply.github.com" \
GIT_COMMITTER_EMAIL="noreply@github.com" git commit -qm "clean commit"
out=$(bash scripts/check-commit-identity.sh HEAD~1..HEAD 2>&1); rc=$?
assert "identity passes on noreply addresses" '[ "$rc" -eq 0 ]'

out=$(bash scripts/check-commit-identity.sh no-such-ref..HEAD 2>&1); rc=$?
assert "identity fails on an unknown range" '[ "$rc" -ne 0 ]'

exit "$fail"
