#!/bin/sh
# Builds dist/Tandem.exe. Works on Windows (Git Bash), Linux and macOS.
set -e
cd "$(dirname "$0")"
go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" -o dist/Tandem.exe .
echo "Built dist/Tandem.exe"
