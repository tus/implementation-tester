#!/bin/sh
# usage: client.sh SOURCE
exec java -XX:TieredStopAtLevel=1 -XX:+UseSerialGC -Xmx256m -cp "$1/tester" Client
