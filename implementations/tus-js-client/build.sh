#!/bin/sh
# usage: build.sh SOURCE
cd "$1" && npm ci --ignore-scripts --no-audit --no-fund && npm run build-transpile-esm
