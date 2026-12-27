#!/bin/sh
# usage: run.sh SOURCE DIR (@tus/server with @tus/file-store)
exec node "$(dirname "$0")/server.mjs" "$@"
