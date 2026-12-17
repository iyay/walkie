#!/bin/sh
# Tests release/gate.sh with stand-in programs, so no real gate runs. The gate runs in two
# made-up repos, one for each place walkie lives: as a folder of the private repo, and as the
# root of the public repo. The workflow check at the end is the one real program: it starts
# bun for every workflow copy. The whole test takes a few seconds.
#
# Usage:
#   sh walkie/release/gate.test.sh
#
# The gate script runs with a PATH that holds only the stand-ins and links to the few system
# tools it needs. A real go on this machine can never be picked up by mistake. The one other
# real run is test.test.sh, at the end: gate 5 only calls test.sh, so its own test sits here.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
walkie=$(cd "$here/.." && pwd -P)
# The repo this walkie sits in: the private one, with walkie as a folder, or the public one,
# with walkie as its root. The workflow checks at the end differ between the two.
root=$(git -C "$walkie" rev-parse --show-toplevel)

# The real path, so it reads the same as the paths that git and pwd -P give inside the gate.
t=$(cd "$(mktemp -d)" && pwd -P)
bin=$t/bin
calls=$t/calls
own=$t/own-gobin
real_sh=$(command -v sh)
mkdir "$bin" "$t/tmp"

# The tool folder the gate script must use: under the home folder, named after the two
# versions. Every run below gets $t as its home and another folder as its TMPDIR.
staticcheck_version=$(sed -n 's/^staticcheck_version=//p' "$here/gate.sh" 2>/dev/null || true)
govulncheck_version=$(sed -n 's/^govulncheck_version=//p' "$here/gate.sh" 2>/dev/null || true)
tools=$t/.cache/walkie-gate-tools-$staticcheck_version-$govulncheck_version

# One body for every stand-in. It writes down how it was called, and fails when the call
# matches the pattern in the "fail" file.
cat > "$t/fake.sh" <<'EOF'
#!/bin/sh
name=$1
shift
line="$name $* cwd=$(pwd) GOOS=${GOOS:-} GOBIN=${GOBIN:-} LEAK=${GATE_TEST_LEAK:-} TMPDIR=${TMPDIR:-}"
echo "$line" >> "@T@/calls"
if [ "$name" = gofmt ] && [ -f "@T@/gofmt-out" ]; then
  cat "@T@/gofmt-out"
fi
# uname tells the system the test made up: Linux or Darwin.
if [ "$name" = uname ]; then
  cat "@T@/uname-out"
fi
# "go install" leaves a stand-in tool behind, the way the real one leaves a binary.
if [ "$name" = go ] && [ "${1:-}" = install ]; then
  tool=${2##*/}
  tool=${tool%@*}
  mkdir -p "$GOBIN"
  printf '#!/bin/sh\nexec sh "@T@/fake.sh" %s "$@"\n' "$tool" > "$GOBIN/$tool"
  chmod +x "$GOBIN/$tool"
fi
if [ -f "@T@/fail" ]; then
  pattern=$(cat "@T@/fail")
  case "$line" in
    $pattern) exit 1 ;;
  esac
fi
exit 0
EOF
sed "s|@T@|$t|g" "$t/fake.sh" > "$t/fake.sh.new"
mv "$t/fake.sh.new" "$t/fake.sh"

programs="gofmt go bun jq uname"
system_tools="sh env dirname cat mkdir chmod git"

put_program() {
  printf '#!/bin/sh\nexec sh "%s/fake.sh" %s "$@"\n' "$t" "$1" > "$bin/$1"
  chmod +x "$bin/$1"
}
for p in $programs; do put_program "$p"; done
echo Linux > "$t/uname-out"
for s in $system_tools; do ln -s "$(command -v "$s")" "$bin/$s"; done

# The made-up repos: $t/private holds walkie as a folder next to publish/, and $t/public is
# walkie itself. Each has a copy of gate.sh and stand-ins for test.sh of gate 5 and the test
# scripts of gate 8, so no real test script runs either. A stand-in script writes down its
# call like a program.
put_script() {
  mkdir -p "$(dirname "$1")"
  printf '#!/bin/sh\nexec sh "%s/fake.sh" %s "$@"\n' "$t" "${1##*/}" > "$1"
}
make_layout() {
  mkdir -p "$2/release" "$2/meow"
  cp "$here/gate.sh" "$2/release/gate.sh"
  put_script "$2/release/test.sh"
  put_script "$2/release/lint-commits.test.sh"
  git init -q "$1"
}
make_layout "$t/private" "$t/private/walkie"
# Only the private repo has the collector. The public export leaves it out.
mkdir "$t/private/walkie/collector"
put_script "$t/private/publish/export.test.sh"
put_script "$t/private/publish/hooks/commit-msg.test.sh"
put_script "$t/private/publish/private-check.test.sh"
put_script "$t/private/publish/public-text.test.sh"
put_script "$t/private/publish/stable-release.test.sh"
make_layout "$t/public" "$t/public"
private_walkie=$t/private/walkie
gate=$private_walkie/release/gate.sh
meow=$private_walkie/meow

# forget_tools empties the tool folder, so the next run has to install again.
forget_tools() {
  rm -f "$tools/staticcheck" "$tools/govulncheck"
  if [ -d "$tools" ]; then rmdir "$tools"; fi
}

# cleanup removes what this test made, file by file.
cleanup() {
  forget_tools
  for p in $programs $system_tools; do rm -f "$bin/$p"; done
  rm -f "$calls" "$t/out" "$t/fail" "$t/gofmt-out" "$t/uname-out" "$t/fake.sh" "$t/expected"
  # The made-up repos hold git folders, so each goes as a whole.
  rm -rf "$t/private" "$t/public"
  if [ -d "$t/.cache" ]; then rmdir "$t/.cache"; fi
  rmdir "$bin" "$t/tmp" "$t"
}

count=0
ok() {
  count=$((count + 1))
  echo "ok $count - $1"
}
not_ok() {
  echo "not ok - $1" >&2
  echo "--- gate output" >&2
  cat "$t/out" >&2 || true
  echo "--- calls" >&2
  cat "$calls" >&2 || true
  echo "the test folder is left at $t" >&2
  exit 1
}

# run_gate starts the gate script from the folder $1, with only the stand-ins on PATH. The
# caller's own GOBIN and one extra variable are set, to prove where they do and do not go.
home=$t
run_gate() {
  : > "$calls"
  set +e
  (cd "$1" && PATH="$bin" TMPDIR="$t/tmp" HOME="$home" GOBIN="$own" GATE_TEST_LEAK=yes "$real_sh" "$gate") > "$t/out" 2>&1
  status=$?
  set -e
}

last_call() { tail -n 1 "$calls"; }

# 1. Every gate passes: all eight run, in order, each from the right folder. On Linux gate 5
# passes --race to test.sh. In the private repo gate 8 also runs the five publish tests,
# which sit next to walkie.
cat > "$t/expected" <<EOF
gofmt -l . cwd=$meow GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
go vet ./... cwd=$meow GOOS=darwin GOBIN=$own LEAK=yes TMPDIR=$t/tmp
go vet ./... cwd=$meow GOOS=linux GOBIN=$own LEAK=yes TMPDIR=$t/tmp
go install honnef.co/go/tools/cmd/staticcheck@$staticcheck_version cwd=$meow GOOS= GOBIN=$tools LEAK=yes TMPDIR=$t/tmp
staticcheck ./... cwd=$meow GOOS=darwin GOBIN=$own LEAK=yes TMPDIR=$t/tmp
staticcheck ./... cwd=$meow GOOS=linux GOBIN=$own LEAK=yes TMPDIR=$t/tmp
go install golang.org/x/vuln/cmd/govulncheck@$govulncheck_version cwd=$meow GOOS= GOBIN=$tools LEAK=yes TMPDIR=$t/tmp
govulncheck ./... cwd=$meow GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
uname -s cwd=$meow GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
test.sh --race cwd=$meow GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
bun test integrations cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
bun test ./collector/ cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
lint-commits.test.sh  cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
export.test.sh  cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
commit-msg.test.sh  cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
private-check.test.sh  cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
public-text.test.sh  cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
stable-release.test.sh  cwd=$private_walkie GOOS= GOBIN=$own LEAK=yes TMPDIR=$t/tmp
EOF
run_gate "$t/private"
[ "$status" -eq 0 ] || not_ok "all gates pass: exit $status, want 0"
cmp -s "$calls" "$t/expected" || not_ok "all gates pass: the calls differ from the eight gates in order"
grep -q 'all eight gates passed' "$t/out" || not_ok "all gates pass: the last line does not say so"
ok "all eight gates run in order and the run exits 0"

# The tools went to the tool folder, and the caller's own GOBIN was never made. The clean
# environment of the Go tests is test.sh's own job, and test.test.sh checks it.
[ ! -e "$own" ] || not_ok "the caller's own GOBIN was written to"
ok "the caller's GOBIN stays untouched"

# A temp folder can be one every user of the machine may write, and the gate runs what it
# finds in its tool folder. So nothing of the gate's own may land under TMPDIR.
[ -z "$(ls -A "$t/tmp")" ] || not_ok "the gate wrote under TMPDIR: $(ls -A "$t/tmp")"
ok "the tools go under the home folder and nothing is written under TMPDIR"

# 2. A second run, started from another folder, finds the tools and installs nothing.
grep -v '^go install ' "$t/expected" > "$t/expected.new"
mv "$t/expected.new" "$t/expected"
run_gate "$t"
[ "$status" -eq 0 ] || not_ok "second run from another folder: exit $status, want 0"
cmp -s "$calls" "$t/expected" || not_ok "second run from another folder: the calls differ"
ok "a run from another folder works and skips the tool install"

# 2a. On a Mac gate 5 passes nothing to test.sh, so the race detector stays off.
sed 's/^test\.sh --race /test.sh  /' "$t/expected" > "$t/expected.mac"
echo Darwin > "$t/uname-out"
run_gate "$t/private"
echo Linux > "$t/uname-out"
[ "$status" -eq 0 ] || not_ok "a Mac: exit $status, want 0"
cmp -s "$calls" "$t/expected.mac" || not_ok "a Mac: the calls differ, test.sh must get no flag"
rm -f "$t/expected.mac"
ok "on Darwin gate 5 runs test.sh with no --race"

# 2b. In the public repo walkie is the root and there is no publish/ or collector/: gate 7
# skips the collector tests, gate 8 runs only the lint test, and each says what it left out.
sed -e "s|$private_walkie|$t/public|g" -e '/^bun test \.\/collector\/ /d' -e '/^export\.test\.sh /d' -e '/^commit-msg\.test\.sh /d' \
  -e '/^private-check\.test\.sh /d' -e '/^public-text\.test\.sh /d' -e '/^stable-release\.test\.sh /d' \
  "$t/expected" > "$t/expected.new"
mv "$t/expected.new" "$t/expected"
gate=$t/public/release/gate.sh
run_gate "$t/public"
gate=$private_walkie/release/gate.sh
[ "$status" -eq 0 ] || not_ok "the public repo: exit $status, want 0"
cmp -s "$calls" "$t/expected" || not_ok "the public repo: the calls differ"
grep -q 'publish tests' "$t/out" || not_ok "the public repo: no line says the publish tests were left out"
grep -q 'no collector folder' "$t/out" || not_ok "the public repo: no line says the collector tests were left out"
ok "in the public repo the gate runs from the root and leaves the collector and publish tests out"

# 3. Each gate fails in turn: the run exits non-zero and nothing starts after it.
fails_at() {
  if [ "$2" = "fresh tools" ]; then forget_tools; fi
  printf '%s\n' "$1" > "$t/fail"
  run_gate "$t/private"
  rm -f "$t/fail"
  [ "$status" -ne 0 ] || not_ok "a failing '$1' still exits 0"
  case "$(last_call)" in
    $1) ;;
    *) not_ok "after a failing '$1' the last call was: $(last_call)" ;;
  esac
  ok "a failing '$1' stops the run"
}
fails_at 'gofmt *' ""
fails_at 'go vet *GOOS=darwin*' ""
fails_at 'go vet *GOOS=linux*' ""
fails_at 'go install *staticcheck*' "fresh tools"
fails_at 'staticcheck *GOOS=darwin*' ""
fails_at 'staticcheck *GOOS=linux*' ""
fails_at 'go install *govulncheck*' "fresh tools"
fails_at 'govulncheck *' ""
fails_at 'test.sh *' ""
fails_at 'bun *' ""
fails_at 'bun test ./collector/ *' ""
fails_at 'lint-commits.test.sh *' ""
fails_at 'export.test.sh *' ""
fails_at 'commit-msg.test.sh *' ""
fails_at 'private-check.test.sh *' ""
fails_at 'public-text.test.sh *' ""
fails_at 'stable-release.test.sh *' ""

# 4. gofmt exits 0 but names a file: that is a failed gate too.
echo "bad.go" > "$t/gofmt-out"
run_gate "$t/private"
rm -f "$t/gofmt-out"
[ "$status" -ne 0 ] || not_ok "gofmt named a file and the run still exits 0"
case "$(last_call)" in
  gofmt\ *) ;;
  *) not_ok "after gofmt named a file the last call was: $(last_call)" ;;
esac
grep -q 'bad.go' "$t/out" || not_ok "the output does not name the file gofmt wants to change"
ok "a file gofmt wants to change stops the run and is named"

# 5. A missing program fails the run before any gate starts, and its line names it.
for p in $programs; do
  rm -f "$bin/$p"
  run_gate "$t/private"
  put_program "$p"
  [ "$status" -ne 0 ] || not_ok "$p is missing and the run still exits 0"
  [ ! -s "$calls" ] || not_ok "$p is missing and a gate still started"
  grep -q "$p is missing" "$t/out" || not_ok "$p is missing and no line names it"
  ok "a missing $p fails the run and is named"
done
# git is the real one, not a stand-in: the gate asks it where the repo root is.
rm -f "$bin/git"
run_gate "$t/private"
ln -s "$(command -v git)" "$bin/git"
[ "$status" -ne 0 ] || not_ok "git is missing and the run still exits 0"
[ ! -s "$calls" ] || not_ok "git is missing and a gate still started"
grep -q "git is missing" "$t/out" || not_ok "git is missing and no line names it"
ok "a missing git fails the run and is named"

# 6. With no home folder there is no safe place for the tools: the run fails before any
# gate starts, and its line names HOME.
home=
run_gate "$t/private"
home=$t
[ "$status" -ne 0 ] || not_ok "HOME is empty and the run still exits 0"
[ ! -s "$calls" ] || not_ok "HOME is empty and a gate still started"
grep -q 'HOME' "$t/out" || not_ok "HOME is empty and no line names it"
ok "an empty HOME fails the run and is named"

# 7. The public repo's workflow sits in the walkie folder and keeps the public rules. In the
# public repo that folder is the root, so this is the workflow GitHub runs there.
public=$walkie/.github/workflows/walkie.yml

# check_workflow prints why a workflow file breaks a rule and returns 1, or returns 0. The
# rules live in check-workflow.ts, which reads the file as YAML, so a rule holds however the
# file is written. It runs with the real bun of this machine, not with a stand-in.
check_workflow() {
  command -v bun >/dev/null 2>&1 || { echo "bun is missing, so the workflow cannot be checked"; return 1; }
  bun "$here/check-workflow.ts" "$@"
}

check_workflow --public "$public" > "$t/out" || not_ok "the public workflow breaks a rule: $(cat "$t/out")"
# --no-index asks about the ignore rules alone. Without it git never reports a tracked file.
if git -C "$root" check-ignore -q --no-index "${public#"$root"/}"; then
  not_ok "git ignores the public workflow file, so it would never reach GitHub"
fi
ok "the public workflow is tracked and keeps every public rule"

# Without bun nothing can read the file. That must be a failure with a reason, never a pass.
if (PATH=$t/no-bun-here && check_workflow --public "$public") > "$t/out"; then
  not_ok "bun is missing and the workflow still passed"
fi
grep -q 'bun is missing' "$t/out" || not_ok "bun is missing and no line names it"
ok "a missing bun fails the workflow check and is named"

# A bun too old to read YAML must fail with a reason too.
printf 'Object.defineProperty(Bun, "YAML", { value: undefined });\n' > "$t/no-yaml.ts"
if bun --preload "$t/no-yaml.ts" "$here/check-workflow.ts" --public "$public" > "$t/out"; then
  not_ok "bun has no YAML parser and the workflow still passed"
fi
grep -q 'no YAML parser' "$t/out" || not_ok "bun has no YAML parser and no line names it"
rm -f "$t/no-yaml.ts"
ok "a bun with no YAML parser fails the workflow check and is named"

# Each unsafe copy of the public workflow must be refused.
refuses_public() {
  if check_workflow --public "$t/wf.yml" > "$t/out"; then
    not_ok "an unsafe public workflow passed: $1"
  fi
  ok "refused in public: $1"
}
grep -v 'if: \${{ !github.event.repository.private }}' "$public" > "$t/wf.yml"
refuses_public "a macOS job with no condition"
sed 's/if: \${{ !github.event.repository.private }}/if: true/' "$public" > "$t/wf.yml"
refuses_public "a macOS job that runs while the repo is private"
sed 's|run: sh release/lint-commits.sh|run: echo ok|' "$public" > "$t/wf.yml"
refuses_public "a commits job with another command"
awk '{ print } /^      - run: sh release\/lint-commits\.sh$/ { print "      - run: echo more" }' "$public" > "$t/wf.yml"
refuses_public "a commits job with one more command"
awk '/^  commits:$/ { skip = 1 } !skip { print }' "$public" > "$t/wf.yml"
refuses_public "a workflow with no commits job"
sed 's|run: release/gate.sh|run: walkie/release/gate.sh|' "$public" > "$t/wf.yml"
refuses_public "gate commands with the walkie/ prefix"
grep -v 'cache-dependency-path: meow/go.sum' "$public" > "$t/wf.yml"
refuses_public "a setup-go step with no cache-dependency-path"
sed 's|cache-dependency-path: meow/go.sum|cache-dependency-path: walkie/meow/go.sum|' "$public" > "$t/wf.yml"
refuses_public "a setup-go step with the private go.sum path"
sed 's|actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1|someone/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1|' "$public" > "$t/wf.yml"
refuses_public "an action from an owner that is not trusted"
awk '!done && sub(/@[0-9a-f]+/, "@v7") { done = 1 } { print }' "$public" > "$t/wf.yml"
refuses_public "an action named by a tag"
sed 's/contents: read/contents: write/' "$public" > "$t/wf.yml"
refuses_public "a token that can write"
rm -f "$t/wf.yml"

# Everything below checks the private repo's own workflow, which the public repo does not have.
if [ "$root" = "$walkie" ]; then
  cleanup
  echo "all $count gate.sh checks passed"
  exit 0
fi

# 8. The private repo's workflow keeps its own rules.
workflow=$root/.github/workflows/walkie.yml
check_workflow "$workflow" > "$t/out" || not_ok "the workflow breaks a rule: $(cat "$t/out")"
# --no-index asks about the ignore rules alone. Without it git never reports a tracked file.
if git -C "$root" check-ignore -q --no-index .github/workflows/walkie.yml; then
  not_ok "git ignores the workflow file, so it would never reach GitHub"
fi
ok "the workflow is tracked and keeps every rule"

if check_workflow "$public" > "$t/out"; then
  not_ok "the public workflow passed the private rules"
fi
ok "the public workflow fails the private rules"
if check_workflow --public "$workflow" > "$t/out"; then
  not_ok "the private workflow passed the public rules"
fi
ok "the private workflow fails the public rules"

# Each unsafe copy of the workflow must be refused.
refuses() {
  if check_workflow "$t/wf.yml" > "$t/out"; then
    not_ok "an unsafe workflow passed: $1"
  fi
  ok "refused: $1"
}
awk '!done && sub(/@[0-9a-f]+/, "@v7") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "an action named by a tag"
awk '!done && sub(/@[0-9a-f]+/, "@main") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "an action named by a branch"
awk '!done && sub(/@[0-9a-f]+/, "@3d3c42e") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "an action named by a short SHA"
awk '{ print } /^  linux:$/ { print "    permissions: write-all" }' "$workflow" > "$t/wf.yml"
refuses "a job with its own write token"
grep -v 'if: github.event_name' "$workflow" > "$t/wf.yml"
refuses "a macOS job with no manual-only condition"
grep -v 'if: github.event_name' "$workflow" | sed 's/runs-on: macos-latest/runs-on: macOS-latest/' > "$t/wf.yml"
refuses "a macOS job in other letters with no manual-only condition"
grep -v 'if: github.event_name' "$workflow" | sed 's/runs-on: macos-latest/runs-on: ${{ matrix.os }}/' > "$t/wf.yml"
refuses "a job on a runner picked by a matrix with no manual-only condition"
awk '!done && /^      - run: walkie\/release\/gate\.sh$/ { done = 1; next } { print }' "$workflow" > "$t/wf.yml"
refuses "a Linux job without the gate.sh step"
awk '{ print } /^  linux:$/ { print "    if: github.event_name == '"'"'workflow_dispatch'"'"'" }' "$workflow" > "$t/wf.yml"
refuses "a Linux job that only starts by hand"
awk '{ print } !done && /^      - run: walkie\/release\/gate\.sh$/ { print "        continue-on-error: true"; done = 1 }' "$workflow" > "$t/wf.yml"
refuses "a gate step that may fail"

# The same rules must hold however the file is written. Each copy below is valid YAML that a
# check reading line by line would not see.
awk '{ print } /^    branches: \[main\]$/ { print "    paths: [walkie/**]" }' "$workflow" > "$t/wf.yml"
refuses "a paths filter under push"
awk '{ print } /^  pull_request:$/ { print "    branches: [release]" }' "$workflow" > "$t/wf.yml"
refuses "a branch list under pull_request"
awk '!done && sub(/@[0-9a-f]+ # v[0-9.]+$/, "@v7 # uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "an action named by a tag, with a pinned one in its comment"
awk '{ print } /^  linux:$/ { print "    \"permissions\": write-all" }' "$workflow" > "$t/wf.yml"
refuses "a job with a quoted permissions key and a write token"
grep -v 'if: github.event_name' "$workflow" | sed 's/runs-on: macos-latest/runs-on : macos-latest/' > "$t/wf.yml"
refuses "a macOS job with no manual-only condition and a space before the colon of runs-on"
grep -v 'if: github.event_name' "$workflow" |
  awk '/^  macos:$/ { body = 1; print; next } body && /^    / { print "  " $0; next } { print }' > "$t/wf.yml"
refuses "a macOS job with no manual-only condition and a body indented by six spaces"
grep -v 'if: github.event_name' "$workflow" | sed 's/^  macos:$/  macos: # by hand/' > "$t/wf.yml"
refuses "a macOS job with no manual-only condition and a comment on its job line"
awk '/^  linux:$/ { print "  linux: # the main job"; print "    if: github.event_name == '"'"'workflow_dispatch'"'"'"; next } { print }' "$workflow" > "$t/wf.yml"
refuses "a Linux job that only starts by hand, with a comment on its job line"
printf 'jobs: [\n' > "$t/wf.yml"
refuses "a file that is not YAML"

# One unsafe copy for each rule that no copy above breaks.
sed 's/^  contents: read$/  contents: write/' "$workflow" > "$t/wf.yml"
refuses "a token that can write"
awk '!done && sub(/ # v[0-9.]+$/, "") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "a pinned action with no version after it"
grep -Ev 'uses:|^ {8}' "$workflow" > "$t/wf.yml"
refuses "a workflow that uses no action"
awk '{ print } !done && /^      - run: walkie\/release\/gate\.sh$/ { print "        if: github.ref == '"'"'refs/heads/main'"'"'"; done = 1 }' "$workflow" > "$t/wf.yml"
refuses "a gate step with a condition"
awk '{ print } /^  linux:$/ { print "    continue-on-error: true" }' "$workflow" > "$t/wf.yml"
refuses "a Linux job that may fail"
{
  cat "$workflow"
  printf '  other:\n    if: github.event_name == %s\n' "'workflow_dispatch'"
  printf '    uses: actions/checkout/.github/workflows/x.yml@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1\n'
} > "$t/wf.yml"
refuses "a job that calls another workflow"
awk '!swapped && /^      - run: sh walkie\/release\/gate\.test\.sh$/ { held = $0; next }
  !swapped && held != "" { print; print held; swapped = 1; next } { print }' "$workflow" > "$t/wf.yml"
refuses "a Linux job that runs gate.sh before its test"
printf 'name: walkie\n' > "$t/wf.yml"
refuses "a file with no jobs"

# Two more ways to weaken the run that keep every rule above.
awk '!done && sub(/actions\/checkout@/, "someone-else/checkout@") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "an action of an unknown owner, pinned by a SHA"
awk '{ print } /^  linux:$/ { print "    needs: macos" }' "$workflow" > "$t/wf.yml"
refuses "a Linux job that waits for the macOS job"

# A name that starts with a trusted owner must stay inside that owner.
awk '!done && sub(/actions\/checkout@/, "actions/../someone-else/checkout@") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "an action whose path climbs out of its trusted owner"
# swap names the first checkout action $1 instead. It cuts and joins the line by hand, so a
# backslash in the name stays as it is written.
swap() {
  N="$1" awk '!done && (i = index($0, "actions/checkout@")) { $0 = substr($0, 1, i - 1) ENVIRON["N"] substr($0, i + 16); done = 1 } { print }' "$workflow" > "$t/wf.yml"
}
# The other ways a name can point out of its owner, or hide that it does.
for name in actions/checkout/../../someone-else/checkout actions/./checkout actions//checkout \
  actions/checkout/ actions/checkout/.. /actions/checkout actions/%2e%2e/someone-else/checkout \
  actions%2fsomeone-else/checkout 'actions\..\someone-else/checkout' Actions/checkout; do
  swap "$name"
  refuses "an action named $name"
done
swap actions/checkout/sub-dir
check_workflow "$t/wf.yml" > "$t/out" || not_ok "an action with a path inside its repository was refused: $(cat "$t/out")"
ok "an action with a path inside its repository passes"

# A key can hide behind a line break that only some YAML readers know. bun reads the three
# Unicode breaks as part of the comment. The reader GitHub uses starts a new line there and
# finds the key. Both end the comment at a lone carriage return; it is refused all the same.
for hidden in '\342\200\250=U+2028' '\342\200\251=U+2029' '\302\205=U+0085' '\r=a lone carriage return'; do
  # shellcheck disable=SC2059 # the format is one of the four fixed strings above
  awk -v note="    # the main job$(printf "${hidden%%=*}")    permissions: write-all" \
    '{ print } /^  linux:$/ { print note }' "$workflow" > "$t/wf.yml"
  refuses "a job token hidden behind ${hidden#*=}"
done

# The rule is wider than those four breaks, so nobody has to know every YAML reader: any
# character but plain ASCII and a line feed is refused. One copy for each edge of the rule.
for odd in '\t=a tab' '\177=a delete character' '\303\251=a letter outside ASCII'; do
  # shellcheck disable=SC2059 # the format is one of the three fixed strings above
  awk -v note="    # the main job$(printf "${odd%%=*}")" '{ print } /^  linux:$/ { print note }' "$workflow" > "$t/wf.yml"
  refuses "a comment with ${odd#*=}"
done

# One unsafe copy for each part of a rule that no copy above breaks.
awk '!done && / # v[0-9.]+$/ { line = $0; sub(/^ *- /, "", line); print "      # " line; sub(/ # v[0-9.]+$/, ""); done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "a pinned action with its version only in the comment line above"
awk '!done && sub(/ # v[0-9.]+$/, " # vnext") { done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "a pinned action with a word for its version"
awk '{ print } /^on:$/ { print "  pull_request_target:" }' "$workflow" > "$t/wf.yml"
refuses "one more trigger"
sed 's/^    branches: \[main\]$/    branches: [main, release]/' "$workflow" > "$t/wf.yml"
refuses "a push trigger for two branches"
sed 's/^    branches: \[main\]$/    branches: [release]/' "$workflow" > "$t/wf.yml"
refuses "a push trigger for another branch only"
awk '{ print } /^  workflow_dispatch:$/ { print "    inputs:"; print "      quick:"; print "        type: boolean" }' "$workflow" > "$t/wf.yml"
refuses "a manual start that takes inputs"
awk '{ print } /^  contents: read$/ { print "  id-token: write" }' "$workflow" > "$t/wf.yml"
refuses "a token with one more right"
sed 's/^    runs-on: ubuntu-latest$/    runs-on: [ubuntu-latest, self-hosted]/' "$workflow" > "$t/wf.yml"
refuses "a job on a list of runners with no manual-only condition"
sed "s/^    if: github.event_name == 'workflow_dispatch'\$/    if: github.event_name != 'pull_request'/" "$workflow" > "$t/wf.yml"
refuses "a macOS job with another condition"

# A key the check does not know can stop the gate from running while every rule above still
# holds. So each level may hold only the keys the workflow uses today.
awk '{ print } !done && /^      - run: walkie\/release\/gate\.sh$/ { print "        shell: '"'"'true {0}'"'"'"; done = 1 }' "$workflow" > "$t/wf.yml"
refuses "a gate step with a shell that runs nothing"
{
  cat "$workflow"
  printf 'defaults:\n  run:\n    shell: %s\n' "'true {0}'"
} > "$t/wf.yml"
refuses "a default shell that runs nothing"
awk '{ print } /^  linux:$/ { print "    strategy:"; print "      matrix:"; print "        os: []" }' "$workflow" > "$t/wf.yml"
refuses "a Linux job with an empty matrix"
awk '{ print } /^  linux:$/ { print "    env:"; print "      BASH_ENV: /dev/null" }' "$workflow" > "$t/wf.yml"
refuses "a job with its own environment"
awk '{ print } !done && /^      - run: walkie\/release\/gate\.sh$/ { print "        env:"; print "          PATH: /tmp"; done = 1 }' "$workflow" > "$t/wf.yml"
refuses "a gate step with its own environment"
awk '{ print } /^  linux:$/ { print "    container: alpine:3" }' "$workflow" > "$t/wf.yml"
refuses "a job that runs in a container"
{
  cat "$workflow"
  printf 'concurrency:\n  group: one\n  cancel-in-progress: true\n'
} > "$t/wf.yml"
refuses "a workflow that cancels its own runs"
awk '{ print } /^  linux:$/ { print "    Permissions: write-all" }' "$workflow" > "$t/wf.yml"
refuses "a job token under a key in other letters"
{
  cat "$workflow"
  printf 'true:\n  schedule: []\n'
} > "$t/wf.yml"
refuses "a top key GitHub does not know"

# What goes into an action can change what the gate tests, even for an action that is trusted.
awk '{ print } !done && /actions\/checkout@/ { print "        with:"; print "          ref: an-old-commit"; done = 1 }' "$workflow" > "$t/wf.yml"
refuses "a checkout of another commit"
awk '!done && held != "" && /^          node-version: 22$/ { print "        with: 22"; held = ""; done = 1; next }
  held != "" { print held; held = "" }
  /^        with:$/ { held = $0; next } { print }' "$workflow" > "$t/wf.yml"
refuses "an action input that is a bare value"

# A job runs the two gate commands and no other command. One more command could change the
# gate script before it runs. The macOS job keeps the same rule for the day it is started.
awk '!done && /^      - run: sh walkie\/release\/gate\.test\.sh$/ { print "      - run: echo true > walkie/release/gate.sh"; done = 1 } { print }' "$workflow" > "$t/wf.yml"
refuses "one more run step before the gate"
awk '{ print } !done && /^      - run: walkie\/release\/gate\.sh$/ { print "      - run: echo done"; done = 1 }' "$workflow" > "$t/wf.yml"
refuses "one more run step after the gate"
awk '/^  macos:$/ { macos = 1 } macos && /^      - run: sh walkie\/release\/gate\.test\.sh$/ { next } { print }' "$workflow" > "$t/wf.yml"
refuses "a macOS job that does not run the gate test"
awk '/^  linux:$/ { linux = 1 } /^  macos:$/ { linux = 0 }
  linux && /^    runs-on: ubuntu-latest$/ { print "    if: github.event_name == '"'"'workflow_dispatch'"'"'"; print "    runs-on: macos-latest"; next } { print }' "$workflow" > "$t/wf.yml"
refuses "a workflow with no job on Linux"
awk '!done && /^      - run: walkie\/release\/gate\.sh$/ { print "      - run: [walkie/release/gate.sh]"; done = 1; next } { print }' "$workflow" > "$t/wf.yml"
refuses "a gate step whose command is a list"
awk '!done && /^      - run: sh walkie\/release\/gate\.test\.sh$/ { print "      - run: echo true > walkie/release/gate.sh"; done = 1; next } { print }' "$workflow" > "$t/wf.yml"
refuses "a Linux job that runs another command in place of the gate test"
awk '/^  macos:$/ { macos = 1 } macos && /^      - run: walkie\/release\/gate\.sh$/ { next } { print }' "$workflow" > "$t/wf.yml"
refuses "a macOS job without the gate.sh step"
rm -f "$t/wf.yml"
refuses "a file that does not exist"

# 8. test.sh has its own test. It runs the real go and jq, so it takes a few seconds.
sh "$here/test.test.sh" > "$t/out" 2>&1 || not_ok "test.test.sh fails"
ok "test.test.sh passes"

cleanup
echo "all $count gate.sh checks passed"
