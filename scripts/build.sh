#!/bin/sh
set -eu
go test -race ./...
go vet ./...
mkdir -p dist/bin
CGO_ENABLED=0 go build -trimpath -o dist/bin/server ./cmd/server
python3 scripts/package.py
