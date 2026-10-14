#!/usr/bin/env bash
# Regression tests for repository hygiene, commit identity and CI runner policy.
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
