#!/bin/sh
# usage: build.sh SOURCE
# Uses javac, because Gradle would leave a daemon running. The only dependency has annotations for the compiler.
set -e
here=$(cd "$(dirname "$0")" && pwd)
cd "$1"
version=26.1.0
sum=ebc7aec252ed0c7d2d04c039d7f00e69f7b86b1f493c741d67b3ef31b986b054 # as published by Maven Central
curl -fsS --retry 2 -o annotations.jar "https://repo1.maven.org/maven2/org/jetbrains/annotations/$version/annotations-$version.jar"
command -v sha256sum > /dev/null || sha256sum() { shasum -a 256 "$@"; } # macOS
echo "$sum  annotations.jar" | sha256sum -c - > /dev/null
mkdir -p tester
find src/main/java -name '*.java' > sources
# Without -proc:none, javac would run what it finds in the jar.
javac -proc:none -nowarn -encoding UTF-8 --release 8 -cp annotations.jar -d tester @sources
javac -proc:none -nowarn -encoding UTF-8 -cp tester:annotations.jar -d tester "$here/Client.java"
