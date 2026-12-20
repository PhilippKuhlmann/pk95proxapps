#!/bin/sh
# Runs the images of PK95 ProxApps 1.7 and 2.0 for the upgrade test (internal/web/upgrade_test.go) one after the
# other on the same volume, prepared by tools/upgrade/ci.sh. They share the network of the machine, so that both
# reach the Proxmox the test makes up.
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
NAME=pk95proxapps-upgrade

halt() {
    docker stop -t "$1" $NAME >/dev/null 2>&1 || true
    docker logs $NAME >> "$PK95_STATE/log" 2>&1 || true
    docker rm -f $NAME >/dev/null 2>&1 || true
}
up() { # seconds to end in, image
    halt "$1"
    docker run -d --name $NAME --network host -v $NAME:/app/storage -e APP_URL=https://proxapps.example.com "$2" >&2
}

case $1 in
old) up 15 "$PK95_OLD" ;;
new) up 3 "$PK95_NEW" ;; # a worker of 1.7 in the middle of something does not stop by itself
stop) halt 15; docker volume rm -f $NAME >&2 ;;
php)
    shift
    docker cp -q "$HERE/old.php" $NAME:/tmp/old.php >&2
    docker exec -u www-data $NAME php /tmp/old.php "$@" ;;
file) docker exec $NAME stat -c '%a %u' "/app/storage/$2" ;;
sum) docker exec $NAME cksum "/app/storage/$2" ;;
esac
