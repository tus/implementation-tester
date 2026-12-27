#!/bin/sh
# usage: build.sh SOURCE
cd "$1" && CGO_ENABLED=0 GOTOOLCHAIN=auto go build -p 4 -o tusd-server ./cmd/tusd
