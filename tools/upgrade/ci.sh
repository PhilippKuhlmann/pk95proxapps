#!/bin/sh
# From the last 1.x to 2.0, back and forward again with the real images. Needs Docker on Linux and port 8080.
#   sh tools/upgrade/ci.sh <image of 1.x> <image of 2.0>
set -eu
cd "$(dirname "$0")/../.."
docker pull -q "$1"
PK95_STATE=$(mktemp -d)
export PK95_STATE PK95_OLD="$1" PK95_NEW="$2"
PK95_UPGRADE="$PWD/tools/upgrade/docker.sh" PK95_UPGRADE_URL=http://127.0.0.1:8080 PK95_UPGRADE_DOCKER=1 \
    go test ./internal/web -run TestUpgradeAndBack -v -count=1 -timeout 15m || {
    tail -n 150 "$PK95_STATE/log"
    exit 1
}
