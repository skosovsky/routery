#!/usr/bin/env bash
set -euo pipefail
export GOWORK=off
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp ext/mongo/go.mod ext/mongo/go.sum "$tmp/"
cp testdata/mongo-session/session_test.go "$tmp/"
(
 cd "$tmp"
 go mod edit -module=example.org/session -droprequire=github.com/skosovsky/routery -dropreplace=github.com/skosovsky/routery
 go mod edit -require=go.mongodb.org/mongo-driver@v1.17.10 -require=go.mongodb.org/mongo-driver/v2@v2.11.0
 go test -mod=mod -race -count=1 -v .
)

profile() (
 cd "$1"
 name=$2
 shift 2
 mod="$tmp/$name.mod"
 cp go.mod "$mod"
 cp go.sum "$tmp/$name.sum"
 for pin in "$@"; do
   go mod edit -modfile="$mod" -require="$pin"
 done
 go mod tidy -modfile="$mod"
 go list -mod=readonly -modfile="$mod" -m all > "$tmp/$name.graph"
 for pin in "$@"; do
   grep -Fx "${pin/@/ }" "$tmp/$name.graph"
 done
 go test -mod=readonly -modfile="$mod" -race -count=1 ./...
)

profile ext/s3 aws github.com/aws/aws-sdk-go-v2@v1.51.2 \
 github.com/aws/aws-sdk-go-v2/service/s3@v1.119.3 github.com/aws/smithy-go@v1.32.1

for version in v0.17.3 v0.18.3; do
 profile integration/prompty "adapter-$version" "github.com/skosovsky/prompty@$version"
done

cp -R testdata/prompty-consumer "$tmp/host"
(
 cd "$tmp/host"
 for module in github.com/skosovsky/routery github.com/skosovsky/routery/integration/prompty; do
   go mod edit -dropreplace="$module" -require="$module@v0.8.1"
 done
 go mod tidy
 go list -mod=readonly -m all > "$tmp/published.graph"
 if grep -F '=>' "$tmp/published.graph"; then exit 1; fi
 grep -Fx 'github.com/skosovsky/routery v0.8.1' "$tmp/published.graph"
 grep -Fx 'github.com/skosovsky/routery/integration/prompty v0.8.1' "$tmp/published.graph"
 grep '^github.com/skosovsky/prompty ' "$tmp/published.graph"
 go test -mod=readonly -race -count=1 ./...
)
