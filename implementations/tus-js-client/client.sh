#!/bin/sh
# usage: client.sh SOURCE (the Node.js build)
exec node --max-old-space-size=256 "$(dirname "$0")/client.mjs" "$@"
