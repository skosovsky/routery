#!/usr/bin/env bash
# Run from any directory. Bootstrap Debian/Ubuntu or use existing build tools.
set -euo pipefail
cd "$(dirname "$0")/.."
version=$(awk '$1=="go" {print $2}' go.mod)
tools="$PWD/.tools"
export PATH="$tools/go/bin:$tools/bin:$PATH" GOTOOLCHAIN=local GOWORK=off
if [[ $(uname -s) == Linux ]]; then
  for cmd in curl git make gcc python3 tar gzip sha256sum; do
    if ! command -v "$cmd" >/dev/null; then
      if [[ $EUID != 0 ]] || ! command -v apt-get >/dev/null; then
        echo "Missing $cmd. Install build-essential, git, curl, ca-certificates, tar, gzip and python3." >&2
        exit 1
      fi
      export DEBIAN_FRONTEND=noninteractive
      apt-get update
      apt-get install -y --no-install-recommends build-essential git curl ca-certificates python3 tar gzip
      break
    fi
  done
fi
mkdir -p "$tools/bin"
if [[ $(go env GOVERSION 2>/dev/null || true) != "go$version" ]]; then
  case "$(uname -s)" in
    Linux) os=linux; checksum=(sha256sum) ;;
    Darwin) os=darwin; checksum=(shasum -a 256) ;;
    *) echo "Install Go $version on this platform first" >&2; exit 1 ;;
  esac
  case "$os-$(uname -m)-$version" in
    darwin-x86_64-1.27.5) arch=amd64; sha=830cfc7aa9cac957f03908131bee2a0e0e5d5b22f1596e2b5dcdd8740e1ee597 ;;
    darwin-arm64-1.27.5) arch=arm64; sha=fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0 ;;
    linux-x86_64-1.27.5) arch=amd64; sha=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 ;;
    linux-aarch64-1.27.5) arch=arm64; sha=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb ;;
    *) echo "Install Go $version on this platform first" >&2; exit 1 ;;
  esac
  tmp=$(mktemp -d "$tools/bootstrap.XXXXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  curl --retry 3 -fsSL "https://dl.google.com/go/go$version.$os-$arch.tar.gz" -o "$tmp/go.tgz"
  echo "$sha  $tmp/go.tgz" | "${checksum[@]}" -c -
  tar -C "$tmp" -xzf "$tmp/go.tgz"
  mv "$tmp/go" "$tools/go-$version"
  ln -sfn "go-$version" "$tools/go"
fi
go version
python3 -c 'import sys; sys.exit(0 if sys.version_info >= (3,9) else "Python 3.9+ required")'
export GOBIN="$tools/bin"
# Versioned go install normally queries the proxy even on a warm cache.
cache_proxy=$(python3 -c 'from pathlib import Path; import sys; print((Path(sys.argv[1]) / "cache/download").as_uri())' "$(go env GOMODCACHE)")
for tool in github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 golang.org/x/vuln/cmd/govulncheck@v1.11.0; do
  if ! GOPROXY="$cache_proxy" go install "$tool" 2>"$tools/install.log"; then
    echo "[download] $tool"
    go install "$tool"
  fi
done
modules=$(make --no-print-directory -s modules)
for module in $modules testdata/prompty-consumer; do
  echo "[dependencies] $module"
  (cd "$module" && go mod download && go mod verify)
done
