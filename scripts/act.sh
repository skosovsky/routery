#!/usr/bin/env bash
set -euo pipefail
events=(pr main tag)
case "${1:-}" in
  --warm) events=(main) ;;
  "") ;;
  *) echo "Usage: bash scripts/act.sh [--warm]" >&2; exit 2 ;;
esac
git_unsigned() {
  git -c commit.gpgSign=false -c tag.gpgSign=false -c push.gpgSign=false "$@"
}
# Preserve the caller's Git overrides for host subprocesses only.
git_env=()
for ((i=0; i<${GIT_CONFIG_COUNT:-0}; i++)); do
  key=GIT_CONFIG_KEY_$i
  value=GIT_CONFIG_VALUE_$i
  git_env+=("$key=${!key}" "$value=${!value}")
done
for key in commit.gpgSign tag.gpgSign push.gpgSign; do
  git_env+=("GIT_CONFIG_KEY_$i=$key" "GIT_CONFIG_VALUE_$i=false")
  i=$((i+1))
done
git_env+=("GIT_CONFIG_COUNT=$i")
sha=$(git_unsigned rev-parse HEAD)
image=catthehacker/ubuntu@sha256:6a02a73c40afee2b08159858a4c57fc1977da4c6f53a2e9b807f7677f16616f1
arch=$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}')
case "$arch" in
  linux/amd64|linux/arm64) ;;
  *) echo "Unsupported Docker platform: $arch" >&2; exit 1 ;;
esac
socket=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
act --version
docker version --format '{{.Server.Version}}'
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/home"
# Go tools live in act-toolcache. Keep Linux downloads and compilation separate
# from the host, and reuse them across the three disposable checkouts.
cache="routery-${arch#linux/}"
options="-v $cache-mod:/root/go/pkg/mod -v $cache-build:/root/.cache/go-build"
args=(--rm --no-cache-server)
if [[ -n ${CODEX_PROXY_CERT:-} && -n ${HTTPS_PROXY:-} ]]; then
  # Never forward proxy credentials or mount the host Docker socket.
  if [[ $socket != unix://* || ! $HTTPS_PROXY =~ ^https?://[a-zA-Z0-9.-]+(:[0-9]+)?/?$ ]]; then
    echo "Cloud act requires local Docker and a proxy URL without credentials" >&2
    exit 1
  fi
  ca=/etc/ssl/certs/ca-certificates.crt
  [[ -s $ca ]] || { echo "Missing CA bundle: $ca" >&2; exit 1; }
  options+=" -v $ca:/tmp/routery-ca.crt:ro"
  args+=(--env "HTTPS_PROXY=$HTTPS_PROXY" --env "https_proxy=$HTTPS_PROXY"
         --env NO_PROXY=localhost,127.0.0.1,::1 --env NODE_EXTRA_CA_CERTS=/tmp/routery-ca.crt
         --env SSL_CERT_FILE=/tmp/routery-ca.crt --env GIT_SSL_CAINFO=/tmp/routery-ca.crt
         --env CURL_CA_BUNDLE=/tmp/routery-ca.crt)
fi
# Fetch once via Git's HTTPS transport and pass the exact action to all events.
setup_ref=actions/setup-go@v7.1.0
setup_sha=d8cbb8045d7f43706b9177cceb36c1f91a6644d5
git_unsigned show "$sha:.github/workflows/ci.yml" | grep -F "uses: $setup_ref"
action="${ACT_SETUP_GO:-$PWD/.tools/setup-go-$setup_sha}"
if [[ -z ${ACT_SETUP_GO:-} && ! -d $action ]]; then
  mkdir -p .tools
  git_unsigned clone -q --depth 1 --branch "${setup_ref#*@}" https://github.com/actions/setup-go.git "$action"
fi
[[ $(git_unsigned -C "$action" rev-parse HEAD) == "$setup_sha" ]]
mkdir "$tmp/action"
git_unsigned -C "$action" archive "$setup_sha" | tar -x -C "$tmp/action"
rc=0
for kind in "${events[@]}"; do
  dir="$tmp/$kind"
  git_unsigned clone -q --no-local . "$dir"
  git_unsigned -C "$dir" checkout -q --detach "$sha"
  git_unsigned -C "$dir" remote set-url origin https://github.com/skosovsky/routery.git
  if [[ ${1:-} == --warm ]]; then
    # Run the real CI prefix through make setup only, in the disposable clone.
    workflow="$dir/.github/workflows/ci.yml"
    awk '{print} /^ +run: make setup$/ {done=1; exit} END {exit !done}' "$workflow" > "$tmp/warm.yml"
    mv "$tmp/warm.yml" "$workflow"
  fi
  event=push
  ref=refs/heads/main
  case "$kind" in
    pr) event=pull_request; ref=refs/pull/35/merge ;;
    tag) ref=refs/tags/v0.8.2-local ;;
  esac
  printf '{"ref":"%s","after":"%s","repository":{"full_name":"skosovsky/routery"}}\n' "$ref" "$sha" > "$tmp/event.json"
  if [[ $kind == pr ]]; then
    printf '{"action":"synchronize","number":35,"pull_request":{"number":35,"base":{"ref":"main"},"head":{"ref":"task-0035","sha":"%s"}},"repository":{"full_name":"skosovsky/routery"}}\n' "$sha" > "$tmp/event.json"
  fi
  echo "check $sha $event $ref $image $arch"
  code=0
  (cd "$dir" && env -i PATH="$PATH" HOME="$tmp/home" DOCKER_HOST="$socket" GIT_ALLOW_PROTOCOL=https:file \
    "${git_env[@]}" \
    act "$event" --local-repository "$setup_ref=$tmp/action" -W .github/workflows/ci.yml -e "$tmp/event.json" --container-architecture "$arch" \
    "${args[@]}" --container-options "$options" --container-daemon-socket=- --pull=false -P "ubuntu-latest=$image" \
    --env-file /dev/null --input-file /dev/null --var-file /dev/null --secret-file /dev/null) || code=$?
  echo "check $kind exit $code"
  if ((code)); then rc=$code; fi
done
exit "$rc"
