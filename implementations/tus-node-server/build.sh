#!/bin/sh
# usage: build.sh SOURCE
cd "$1" && npm ci --ignore-scripts --no-audit --no-fund && npx --no-install tsc --build packages/server packages/file-store
