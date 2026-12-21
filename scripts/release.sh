#!/bin/bash
# Isolated, exact-source releases. No caller files or refs are changed.
set -euo pipefail
export GOWORK=off GIT_ALLOW_PROTOCOL=https:file
for signing_key in commit.gpgSign tag.gpgSign push.gpgSign; do
  n=${GIT_CONFIG_COUNT:-0}
  export "GIT_CONFIG_KEY_$n=$signing_key" "GIT_CONFIG_VALUE_$n=false" GIT_CONFIG_COUNT=$((n+1))
done
unset n signing_key MAKEFLAGS MAKEOVERRIDES MODULES GOFLAGS MFLAGS MAKEFILES GNUMAKEFLAGS
git() { command git -c commit.gpgSign=false -c tag.gpgSign=false -c push.gpgSign=false "$@"; }
umask 077
fail() { echo "release: $*" >&2; exit 1; }
for key in GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE GIT_CONFIG; do
  [[ -z ${!key:-} ]] || fail "unsupported repository selector: $key"
done
repo=$(git rev-parse --show-toplevel)
cd "$repo"
common=$(git rev-parse --git-common-dir)
[[ "$common" = /* ]] || common="$repo/$common"
base="$common/library-releases"
[[ ! -L "$base" ]] || fail 'state directory must not be a symlink'
mkdir -p "$base"
for legacy in "$common"/*-releases; do
  [[ "$legacy" == "$base" ]] && continue
  [[ ! -e "$legacy/active" && ! -e "$legacy/shell-active" ]] || fail "legacy active release at $legacy; inspect/finish with the previous tooling revision"
done
active="$base/active"
lock="$base/lock"
mkdir "$lock" 2>/dev/null || fail "another release is running; inspect stale lock manually: $lock"
preflight=
cleanup() {
  if [[ -n "$preflight" && -d "$preflight" && ! -L "$preflight" ]]; then
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$preflight"
  fi
  rmdir "$lock" 2>/dev/null || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
put() {
  [[ ! -L "$active/$1" && ! -L "$active/$1.tmp" ]] || fail "record must not be a symlink: $1"
  printf '%s\n' "$2" > "$active/$1.tmp"; mv "$active/$1.tmp" "$active/$1"
}
get() { [[ -f "$active/$1" && ! -L "$active/$1" ]] || fail "invalid record $1"; cat "$active/$1"; }
clean() {
  local state
  state=$(git status --porcelain --untracked-files=no) || fail 'cannot read source status'
  [[ -z "$state" ]] || fail 'tracked files and index must be clean'
}
candidate_clean() {
  local state
  state=$(git -C "$checkout" status --porcelain --ignored --untracked-files=all) || fail 'cannot read candidate status'
  [[ -z "$state" ]] || fail 'candidate is dirty'
}
check_manifest() {
  local dir="$checkout/$1" file
  for file in "$dir/go.mod" "$dir/go.sum"; do
    [[ ! -L "$file" && ( ! -e "$file" || -f "$file" ) ]] || fail "invalid manifest: $file"
  done
  [[ -f "$dir/go.mod" ]] || fail 'missing go.mod'
}
local_tag_absent() {
  local rc=0
  git show-ref --verify --quiet "$1" || rc=$?
  [[ "$rc" == 1 ]] || fail "local tag collision or lookup failure: $1"
}
main_source() {
  [[ $(git symbolic-ref --quiet HEAD) == refs/heads/main ]] || fail 'release requires local main checkout'
  git merge-base --is-ancestor "$source" refs/heads/main || fail 'source must belong to local main'
}
destination() {
  local raw push url dir
  raw=$(git config --get-all remote.origin.url) || fail 'origin missing'
  push=$(git config --get-all remote.origin.pushurl || true)
  [[ -n "$raw" && "$raw" != *$'\n'* && (-z "$push" || "$push" == "$raw") ]] || fail 'one origin required'
  [[ $(git remote get-url --all origin) == "$raw" && $(git remote get-url --push --all origin) == "$raw" ]] || fail 'origin URL rewrite'
  case "$raw" in
    git@github.com:skosovsky/routery.git|ssh://git@github.com/skosovsky/routery.git|https://github.com/skosovsky/routery.git)
      url=https://github.com/skosovsky/routery.git;;
    /*) url="$raw"
      [[ ( ! -e "$url" && -d "$active" ) || $(git -C "$url" rev-parse --is-bare-repository) == true ]] || fail 'expected local bare repository';;
    *) fail 'unsupported origin';;
  esac
  for dir in "$repo" "${checkout:-$repo}"; do
    [[ $(git -C "$dir" ls-remote --get-url -- "$url") == "$url" ]] || fail 'release URL rewrite'
    local rules rc=0
    rules=$(git -C "$dir" config --null --get-regexp '^url\..*\.(pushinsteadof|insteadof)$' |
      python3 -c 'import os, sys
target = os.fsencode(sys.argv[1])
for entry in sys.stdin.buffer.read().split(b"\0"):
    if entry and target.startswith(entry.partition(b"\n")[2]):
        print("rewrite")' "$url") || rc=$?
    ((rc <= 1)) && [[ -z "$rules" ]] || fail 'release URL rewrite'
  done
  printf '%s' "$url"
}
remote=$(destination)
receiver_id() {
  if [[ "$remote" == https:* ]]; then printf '%s' "$remote"; return; fi
  python3 -c 'import os, sys
path = os.path.realpath(sys.argv[1])
info = os.stat(path)
print(info.st_dev, info.st_ino, os.fsencode(path).hex())' "$remote"
}
check_receiver() {
  local actual
  [[ $(destination) == "$remote" ]] || fail 'origin destination changed'
  actual=$(receiver_id) || fail 'origin unavailable'
  [[ -n "$actual" && "$actual" == "$receiver" ]] || fail 'origin repository changed'
}
remote_main() {
  local rows
  if [[ "$remote" == /* && ! -e "$remote" ]]; then return 1; fi
  check_receiver
  rows=$(git ls-remote --refs -- "$remote" refs/heads/main) || return 1
  remote_oid=$(printf '%s\n' "$rows" | awk '$2=="refs/heads/main" {print $1}')
  [[ "$remote_oid" =~ ^[0-9a-f]{40}$ ]] || return 1
  git -C "$checkout" fetch --quiet --no-tags -- "$remote" "$remote_oid" || return 1
}
fast_forward() {
  remote_main || fail 'cannot read existing remote main'
  git -C "$checkout" merge-base --is-ancestor "$remote_oid" "$source" || fail 'remote main cannot fast-forward to selected source'
  put remote-main "$remote_oid"
}
observe() {
  local rows ref oid found count=0 total=0 delivered=0
  if ! remote_main; then put status unknown; return 1; fi
  if git -C "$checkout" merge-base --is-ancestor "$source" "$remote_oid"; then delivered=1; fi
  if ! rows=$(git ls-remote --refs -- "$remote" 'refs/tags/*'); then put status unknown; return 1; fi
  while IFS=' ' read -r ref oid; do
    [[ -n "$ref" ]] || continue
    total=$((total+1))
    found=$(printf '%s\n' "$rows" | awk -v r="$ref" '$2==r {print $1}')
    if [[ -n "$found" && "$found" != "$oid" ]]; then put status collision; return 1; fi
    [[ -z "$found" ]] || count=$((count+1))
  done < "$active/refs"
  (( total > 0 )) || fail "empty publication inventory"
  if (( count == total && delivered == 1 )); then put status complete
  elif (( delivered && count == 0 )) && [[ -e "$active/attempted" && $(get remote-main) != "$source" ]]; then
    # The branch moved to source after an attempt, but no tag is visible.
    put status partial
  elif (( count == 0 )); then put status none
  else put status partial; fi
}
tracked_modules() {
  git -C "$checkout" ls-tree -rz --name-only "$source" |
    python3 -c '
import sys
dirs = []
for name in sys.stdin.buffer.read().split(b"\0"):
    parts = name.split(b"/")
    if parts[-1] != b"go.mod" or any(p.startswith(b".") or p in (b"vendor", b"testdata") for p in parts[:-1]):
        continue
    dirs.append(b"/".join(parts[:-1]) or b".")
for directory in sorted(dirs):
    sys.stdout.buffer.write(directory + b"\n")' |
    cmp -s - "$active/modules" || fail 'tracked inventory mismatch'
}
record_equals() {
  [[ -f "$active/$1" && ! -L "$active/$1" ]] &&
    printf '%s\n' "$2" | cmp -s - "$active/$1"
}
load() {
  [[ -d "$active" && ! -L "$active" ]] || fail 'no active shell release'
  for record in format branch remote receiver source kind version phase status initial-main identity modules module-paths; do
    get "$record" >/dev/null
  done
  case "$(get phase)" in preparing|prepared) ;; *) fail 'invalid release phase';; esac
  case "$(get status)" in unknown|partial|collision|complete|none) ;; *) fail 'invalid publication status';; esac
  [[ $(get format) == 4 ]] || fail 'unsupported active record format; recover using its original tooling revision'
  [[ $(get branch) == refs/heads/main ]] || fail 'release branch record changed'
  [[ $(get remote) == "$remote" ]] || fail 'origin destination changed'
  receiver=$(get receiver)
  if [[ "$remote" != /* || -e "$remote" ]]; then check_receiver; fi
  source=$(get source); version=$(get version); kind=$(get kind)
  [[ "$source" =~ ^[0-9a-f]{40}$ && "$version" =~ ^v[01]\.[0-9]+\.[0-9]+$ ]] || fail 'invalid source/version record'
  [[ "$kind" == patch || "$kind" == break ]] || fail 'invalid release kind'
  checkout="$active/checkout"
  [[ -d "$checkout/.git" && ! -L "$checkout" && ! -L "$checkout/.git" ]] || fail 'invalid candidate checkout'
  [[ $(destination) == "$remote" ]] || fail 'origin changed'
  tracked_modules
  record_equals identity "$(identity)" || fail 'preparation identity changed'
}
validate() {
  local candidate parent changed path expected module ref allowed
  [[ $(destination) == "$remote" ]] || fail 'origin changed'
  for path in modules refs files module-paths; do get "$path" >/dev/null; done
  tracked_modules
  candidate=$(get candidate)
  [[ "$candidate" =~ ^[0-9a-f]{40}$ && $(git -C "$checkout" rev-parse HEAD) == "$candidate" ]] || fail 'candidate identity changed'
  candidate_clean
  (cd "$checkout" && make --no-print-directory -s modules) | cmp -s - "$active/modules" || fail 'module inventory record changed'
  if [[ "$candidate" != "$source" ]]; then
    parent=$(git -C "$checkout" rev-list --parents -n 1 HEAD)
    [[ "$parent" == "$candidate $source" ]] || fail 'candidate ancestry changed'
  fi
  expected=$(while IFS= read -r module; do
    ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
    printf '%s %s\n' "$ref" "$candidate"
  done < "$active/modules")
  record_equals refs "$expected" || fail 'ref inventory record changed'
  allowed=$(while IFS= read -r module; do
    if [[ "$module" == . ]]; then printf 'go.mod\ngo.sum\n'; else printf '%s/go.mod\n%s/go.sum\n' "$module" "$module"; fi
  done < "$active/modules")
  record_equals files "$allowed" || fail 'manifest allowlist record changed'
  changed=$(git -C "$checkout" diff --name-only "$source" "$candidate")
  while IFS= read -r path; do
    [[ -z "$path" ]] || grep -Fxq -- "$path" "$active/files" || fail "unexpected candidate file: $path"
  done <<< "$changed"
  while IFS=' ' read -r ref oid; do
    [[ "$oid" == "$candidate" ]] || fail 'ref record changed'
    [[ $(git -C "$checkout" rev-parse "$ref") == "$candidate" ]] || fail 'candidate tag changed'
  done < "$active/refs"
}
seal() {
  local module ref oid existing
  : > "$active/refs.tmp"
  while IFS= read -r module; do
    ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
    oid=$(get candidate)
    existing=$(git -C "$checkout" show-ref --verify --hash "$ref" 2>/dev/null || true)
    [[ -z "$existing" || "$existing" == "$oid" ]] || fail "isolated tag collision: $ref"
    [[ -n "$existing" ]] || git -C "$checkout" update-ref "$ref" "$oid" "$(printf '%040d' 0)"
    printf '%s %s\n' "$ref" "$oid" >> "$active/refs.tmp"
  done < "$active/modules"
  mv "$active/refs.tmp" "$active/refs"
}
prepare() {
  local module modpath dependency canonical file
  # Rebuild incomplete preparation from the same immutable source in the owned checkout.
  git -C "$checkout" reset --hard --quiet "$source"
  git -C "$checkout" clean -fdq

  : > "$active/files"
  while IFS= read -r module; do
    [[ "$module" == . || "$module" =~ ^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$ ]] || fail "invalid module: $module"
    [[ "$module" != *..* ]] || fail 'invalid module traversal'
    check_manifest "$module"
    modpath="$checkout/$module/go.mod"
    [[ -f "$modpath" && ! -L "$modpath" ]] || fail "invalid manifest: $module"
    canonical=$(cd "$checkout/$module" && go mod edit -print)
    while IFS= read -r dependency; do
      [[ -n "$dependency" ]] || continue
      if printf '%s\n' "$canonical" | awk -v p="$dependency" '$1=="require" && $2==p {found=1} $1=="require" && $2=="(" {block=1;next} block && $1==")" {block=0} block && $1==p {found=1} END {exit !found}'; then
        (cd "$checkout/$module" && go mod edit "-require=$dependency@$version")
      fi
      (cd "$checkout/$module" && go mod edit "-dropreplace=$dependency")
    done < "$active/module-paths"
    file=go.mod; [[ "$module" == . ]] || file="$module/go.mod"
    printf '%s\n' "$file" >> "$active/files"
    if [[ "$module" == . ]]; then printf 'go.sum\n' >> "$active/files"; else printf '%s/go.sum\n' "$module" >> "$active/files"; fi
  done < "$active/modules"
  (cd "$checkout" && python3 "$repo/scripts/release_graph.py" "$active" "$version")
  while IFS= read -r file; do
    [[ ! -L "$checkout/$file" ]] || fail "manifest must not be a symlink: $file"
    if [[ -f "$checkout/$file" ]]; then git -C "$checkout" add -- "$file"; fi
  done < "$active/files"
  if ! git -C "$checkout" diff --cached --quiet; then git -C "$checkout" commit --no-gpg-sign --quiet -m "chore: release $version"; fi
  put candidate "$(git -C "$checkout" rev-parse HEAD)"
  seal
  put phase prepared
}
next_version() {
  check_receiver
  rows=$(git ls-remote --refs -- "$remote" 'refs/tags/*')
  next=$(printf '%s\n' "$rows" | python3 -c '
import re, sys
digit = r"(0|[1-9][0-9]*)"
root = re.compile(r"refs/tags/v" + r"\.".join([digit] * 3))
latest = (0, 0, 0)
for line in sys.stdin:
    match = root.fullmatch(line.rstrip("\n").partition("\t")[2])
    if match:
        latest = max(latest, tuple(map(int, match.groups())))
major, minor, patch = latest
if major > 1 or (major and sys.argv[1] == "break"):
    sys.exit("v2+ requires a semantic import-version migration")
if sys.argv[1] == "patch":
    patch += 1
else:
    minor, patch = minor + 1, 0
print(f"v{major}.{minor}.{patch}")' "$kind")
}
notice() {
  [[ "$kind" == break ]] || return 0
  local path="docs/releases/$version/NOTICE.md"
  local title
  [[ $(git ls-tree "$source" -- "$path" | awk '{print $1}') =~ ^100(644|755)$ &&
     -n $(git show "$source:$path") ]] || fail "missing tracked $path"
  title=$(git show "$source:$path" | sed -n '1p')
  [[ "$title" == "# routery $version" || "$title" == "# routery "*' → '"$version" ]] || fail "wrong NOTICE version"
}
fresh() {
  [[ $(destination) == "$remote" ]] || fail 'destination changed'
  next_version
  [[ "$next" == "$version" ]] || fail 'remote version changed'
  notice
  while read -r ref oid; do
    local_tag_absent "$ref"
    [[ -z $(printf '%s\n' "$rows" | awk -v r="$ref" '$2==r') ]] || fail 'remote tag collision'
  done < "$active/refs"
}
identity() {
  printf '%s\n' "$source" "$kind" "$version" "$remote" "$receiver" "$(get initial-main)"
  cat "$active/modules" "$active/module-paths"
}
proof() {
  printf '%s\n' "$source" "$(get candidate)" "$version" "$remote" "$receiver"
  cat "$active/modules" "$active/module-paths" "$active/refs"
}
verify_gate() {
  record_equals passed "$(proof)" || fail 'candidate gate evidence changed'
}
gate() {
  if [[ -e "$active/passed" ]]; then verify_gate; return; fi
  local target checked identity_before
  checked=$(get candidate)
  identity_before=$(proof)
  if [[ -e "$active/live-passed" ]]; then
    record_equals live-passed "$(proof)" || fail 'live gate evidence changed'
  fi
  for target in modules lint test test-integration test-e2e test-live vuln cover fuzz bench; do
    if [[ "$target" == test-live && -e "$active/live-passed" ]]; then
      record_equals live-passed "$(proof)" || fail 'live gate evidence changed'
      continue
    fi
    echo "Checking candidate $target"
    (cd "$checkout" && make "$target") >"$active/$target.log" 2>&1 || {
      tail -40 "$active/$target.log" >&2; fail "candidate failed $target"; }
    # Check the tree between targets. Revalidate all refs and the receiver
    # before issuing either receipt.
    [[ $(git -C "$checkout" rev-parse HEAD) == "$checked" ]] || fail 'candidate changed during gate'
    candidate_clean
    if [[ "$target" == test-live ]]; then
      validate
      [[ "$(proof)" == "$identity_before" ]] || fail 'candidate changed during live checks'
      put live-passed "$identity_before"
    fi
  done
  validate
  [[ "$(proof)" == "$identity_before" ]] || fail 'candidate changed during checks'
  put passed "$identity_before"
}
operation=${1:-}
case "$operation" in
 abandon)
  load
  [[ ! -e "$active/attempted" && $(get status) == none ]] || fail 'cannot abandon possible publication'
  remote_main && [[ "$remote_oid" == "$(get initial-main)" ]] || fail 'main changed or unavailable'
  rows=$(git ls-remote --refs -- "$remote" 'refs/tags/*')
  while read -r module; do
    ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
    [[ -z $(printf '%s\n' "$rows" | awk -v r="$ref" '$2==r') ]] || fail 'tag exists'
  done < "$active/modules"
  mkdir -p "$base/history"
  mv "$active" "$(mktemp -d "$base/history/abandoned.XXXXXXXX")/record"
  exit 0;;
 inspect)
  load
  if [[ $(get phase) == prepared ]]; then
    validate
    observe || true
  else
    printf 'preparation incomplete, no verified delivery\n'
  fi
  for field in format branch remote-main source version kind phase candidate status; do [[ ! -f "$active/$field" ]] || printf '%s: %s\n' "$field" "$(get "$field")"; done
  exit 0;;
 finish)
  load; clean; validate; verify_gate; observe || fail 'cannot confirm publication'
  [[ $(get status) == complete ]] || fail 'publication is not complete'
  mkdir -p "$base/history"; mv "$active" "$base/history/$version-$(get candidate)-shell"; exit 0;;
 resume)
  load; clean; main_source
  [[ $(get status) != unknown && $(get status) != collision ]] || fail 'run inspect before resuming an unknown/colliding publication';;
 patch|break)
  clean
  [[ -z ${2:-} || "$2" =~ ^[0-9a-f]{40}$ ]] || fail 'RELEASE_SOURCE must be a full commit SHA'
  requested=$(git rev-parse --verify "${2:-HEAD}^{commit}")
  source="$requested"; main_source
  if [[ -e "$active" ]]; then
    load
    [[ "$source" == "$requested" && "$kind" == "$operation" ]] || fail 'finish or resume the existing candidate first'
    [[ $(get status) != unknown && $(get status) != collision ]] || fail 'run inspect before retry'
  else
    kind=$operation
    receiver=$(receiver_id) || fail "cannot identify origin"
    next_version
    version=$next
    notice
    preflight=$(mktemp -d "$base/preflight.XXXXXXXX")
    active=$preflight

    put format 4; put branch refs/heads/main
    put source "$source"; put version "$version"; put kind "$kind"; put remote "$remote"; put receiver "$receiver"; put phase preparing; put status none
    checkout="$active/checkout"
    git init --quiet --template= "$checkout"
    [[ $(git -C "$checkout" ls-remote --get-url -- "$repo") == "$repo" ]] || fail 'checkout URL rewrite'
    [[ $(destination) == "$remote" ]] || fail 'origin changed'
    git -C "$checkout" fetch --quiet --no-tags "$repo" "$source"
    git -C "$checkout" checkout --quiet --detach "$source"
    git -C "$checkout" config core.hooksPath /dev/null
    for key in user.name user.email; do
      value=$(git config --get "$key" || true); [[ -z "$value" ]] || git -C "$checkout" config "$key" "$value"
    done
    (cd "$checkout" && unset MAKEFLAGS MAKEOVERRIDES MODULES && make --no-print-directory -s modules) > "$active/modules"
    [[ $(head -n 1 "$active/modules") == . && $(sort "$active/modules" | uniq -d | wc -l | tr -d ' ') == 0 ]] || fail 'invalid release module inventory'
    tracked_modules
    : > "$active/module-paths"
    while IFS= read -r module; do
      [[ "$module" == . || "$module" =~ ^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)*$ ]] || fail 'invalid module directory'
      [[ "$module" != *..* ]] || fail 'invalid module traversal'
      file=go.mod; [[ "$module" == . ]] || file="$module/go.mod"
      check_manifest "$module"
      mode=$(git -C "$checkout" ls-tree "$source" -- "$file" | awk '{print $1}')
      [[ "$mode" == 100644 || "$mode" == 100755 ]] || fail "manifest must be a tracked regular file: $file"
      path=$(cd "$checkout/$module" && go list -m -f '{{.Path}}')
      [[ "$remote" != https:* || "$module" != . || "$path" == github.com/skosovsky/routery ]] || fail 'invalid root module'
      [[ "$module" == . || "$path" == "$(head -n 1 "$active/module-paths")/$module" ]] || fail "unexpected module path: $path"
      printf '%s\n' "$path" >> "$active/module-paths"
      ref="refs/tags/$version"; [[ "$module" == . ]] || ref="refs/tags/$module/$version"
      local_tag_absent "$ref"
      [[ -z $(printf '%s\n' "$rows" | awk -v r="$ref" '$2==r') ]] || fail "remote tag collision: $ref"
    done < "$active/modules"
    fast_forward
    put initial-main "$remote_oid"
    put identity "$(identity)"
    mv "$active" "$base/active"
    preflight=
    active="$base/active"; checkout="$active/checkout"
  fi;;
 *) fail 'usage: release.sh patch|break [SOURCE] | inspect|resume|finish|abandon';;
esac
[[ $(destination) == "$remote" ]] || fail 'origin changed'
notice
toolchain=$(go env GOROOT)
export PATH="$toolchain/bin:$PATH" GOTOOLCHAIN=local GOFLAGS=-modcacherw
export GOPATH="$active/gopath" GOMODCACHE="$active/cache"
if [[ "$remote" == https:* ]]; then export GOCACHE="$active/build"; fi
proxy=$(python3 -c 'from pathlib import Path; import sys; print(Path(sys.argv[1]).as_uri())' "$active/proxy")
export GOPROXY="$proxy,https://proxy.golang.org" GONOPROXY=none GONOSUMDB="$(head -1 "$active/module-paths")" GOSUMDB=sum.golang.org
if [[ $(get phase) != prepared ]]; then
  if [[ -f "$active/candidate" ]]; then
    [[ $(git -C "$checkout" rev-parse HEAD) == "$(get candidate)" ]] || fail 'interrupted candidate identity changed'
    candidate_clean
    seal; validate; put phase prepared
  else prepare; fi
fi
validate
observe || fail "publication $(get status); inspect before retry"
if [[ $(get status) == complete ]]; then
  verify_gate
else
  [[ $(get status) == none ]] || fail 'partial publication: cannot fast-forward or retry missing refs'
  fast_forward
  fresh
  gate
  printf 'Source: %s\nCandidate: %s\nVersion: %s\nDestination: %s\n' "$source" "$(get candidate)" "$version" "$remote"
  printf 'refs/heads/main %s\n' "$source"
  cat "$active/refs"
  read -r -p 'Publish these exact refs? [y/N] ' answer
  [[ "$answer" == y || "$answer" == Y ]] || fail 'aborted; candidate retained'
  clean; main_source; validate; verify_gate; fresh; fast_forward
  refs=("$source:refs/heads/main")
  while IFS=' ' read -r ref oid; do refs+=("$oid:$ref"); done < "$active/refs"
  check_receiver
  put attempted yes
  put status unknown
  git -C "$checkout" push --atomic --no-signed --no-follow-tags -- "$remote" "${refs[@]}" || true
  observe || fail 'publication unknown/collision; run inspect'
  [[ $(get status) == complete ]] || fail "publication $(get status); candidate retained"
fi
printf 'Published and verified remote refs for %s (%s). Run release.sh finish to archive the record.\n' "$version" "$(get candidate)"
