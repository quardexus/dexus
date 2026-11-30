#!/bin/sh
set -e

echo "mode: set" > coverage.out

PACKAGES=$(go list ./... | grep -v /tests | tr '\n' ',')
if [ -z "$PACKAGES" ]; then
    echo "No packages found to cover."
    exit 1
fi

for d in $(go list ./tests/...); do
    go test -coverprofile=profile.out -covermode=atomic "$d" -coverpkg="$PACKAGES"
    if [ -f profile.out ]; then
        grep -v "mode: set" profile.out >> coverage.out
        rm profile.out
    fi
done
set -e

echo "mode: set" > coverage.out

PACKAGES=$(go list ./... | grep -v /tests | tr '\n' ',')
if [ -z "$PACKAGES" ]; then
    echo "No packages found to cover."
    exit 1
fi

for d in $(go list ./tests/...); do
    go test -coverprofile=profile.out -covermode=atomic "$d" -coverpkg="$PACKAGES"
    if [ -f profile.out ]; then
        grep -v "mode: set" profile.out >> coverage.out
        rm profile.out
    fi
done
