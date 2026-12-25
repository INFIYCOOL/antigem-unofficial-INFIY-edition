#!/bin/sh
# go test -exec invokes this from pkg/devicelink with a temporary test binary.
set -eu
export DL03_GO_TEST="$1"
"$@"
cd ../../..
./gradlew -p desktop :desktopApp:compileKotlin test --console=plain
