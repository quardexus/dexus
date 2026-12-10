#!/bin/sh
set -e

PACKAGES=$(go list ./... | grep -v -E '/tests|/cmd/dexus' | paste -sd, -)
if [ -z "$PACKAGES" ]; then
    echo "No packages found to cover."
    exit 1
fi

go test -coverprofile=coverage.out -covermode=atomic -coverpkg="$PACKAGES" ./...
