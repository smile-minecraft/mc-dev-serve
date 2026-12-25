#!/usr/bin/env bash
set -euo pipefail

unformatted="$(gofmt -l .)"
if [ -n "$unformatted" ]; then
  echo "Files not formatted with gofmt:"
  echo "$unformatted"
  exit 1
fi

go vet ./...
go test -race ./...
go build ./...
