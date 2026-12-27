#!/bin/sh
# usage: run.sh SOURCE DIR
exec "$1/tusd-server" -host 127.0.0.1 -port 0 -base-path /files -upload-dir "$2" -max-size "$MAX_SIZE"
