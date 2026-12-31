#!/usr/bin/env bash
# Developer bootstrap for Cloud and macOS. CI itself runs only scripts/setup.sh.
set -euo pipefail
cd "$(dirname "$0")/.."
export GOWORK=off CGO_ENABLED=1 GIT_ALLOW_PROTOCOL=https:file
export PATH="$PWD/.tools/go/bin:$PWD/.tools/bin:$PATH"
bash scripts/setup.sh

version=0.2.97
os=$(uname -s)
arch=$(uname -m)
case "$arch" in aarch64) arch=arm64 ;; esac
case "$os-$arch" in
  Linux-x86_64) sha=67b4976a56f33ea7870b798912e738ec44eef38e7578ae7b532f2def1c73a5ad ;;
  Linux-arm64) sha=44d48e3d4a6409053fdec6fc6518322467d79a2d5be8f72c021b0421e2ac113d ;;
  Darwin-x86_64) sha=cba9cf071f69c47b2fef60a4c735002b6cbd416533920406f72eac0cf7ffec3a ;;
  Darwin-arm64) sha=6dbb1ef34a7e34bb1ee0db188d1682ea35b82d9d9012626497f6c659e55a7cb5 ;;
  *) echo "Unsupported act host: $os-$arch" >&2; exit 1 ;;
esac
tmp=$(mktemp -d .tools/act.XXXXXXXX)
trap 'rm -rf "$tmp"' EXIT
archive=".tools/act-$version-$os-$arch.tar.gz"
verify() {
  if [[ $os == Darwin ]]; then
    echo "$sha  $1" | shasum -a 256 -c -
  else
    echo "$sha  $1" | sha256sum -c -
  fi
}
if [[ ! -f $archive ]] || ! verify "$archive"; then
  curl -fsSL --retry 3 "https://github.com/nektos/act/releases/download/v$version/act_${os}_${arch}.tar.gz" -o "$tmp/act.tgz"
  verify "$tmp/act.tgz"
  mv "$tmp/act.tgz" "$archive"
fi
tar -xzf "$archive" -C "$tmp" act
install -m 0755 "$tmp/act" .tools/bin/act
.tools/bin/act --version
if ! docker info >/dev/null 2>&1; then
  echo "WARNING: Docker unavailable. Start Docker and rerun bash scripts/install.sh to warm act." >&2
  exit 0
fi
bash scripts/act.sh --warm
