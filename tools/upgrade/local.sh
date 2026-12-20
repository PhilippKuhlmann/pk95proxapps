#!/bin/sh
# Runs PK95 ProxApps 1.7 (PHP, from a checkout) and 2.0 (a built program) for the upgrade test, without Docker:
#   git worktree add ../proxapps-1.7 v1.7.0   there: composer install, npm ci, npm run build
#   go build -o /tmp/pk95proxapps .
#   PK95_OLD=../proxapps-1.7 PK95_NEW=/tmp/pk95proxapps PK95_STATE=$(mktemp -d) PK95_UPGRADE_URL=http://127.0.0.1:8097 \
#       PK95_UPGRADE=$PWD/tools/upgrade/local.sh go test ./internal/web -run TestUpgradeAndBack -v
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
OLD=$(cd "$PK95_OLD" && pwd)
V=$PK95_STATE/storage
PORT=${PK95_UPGRADE_URL##*:}

environment() {
    export APP_URL=https://proxapps.example.com
    [ "$1" = php ] || return 0
    APP_KEY=$(cat "$V/app/private/app.key")
    export APP_KEY APP_ENV=production APP_DEBUG=false LOG_CHANNEL=stderr DB_CONNECTION=sqlite DB_DATABASE="$V/database.sqlite" \
        SESSION_DRIVER=database QUEUE_CONNECTION=database DB_QUEUE_RETRY_AFTER=7600 CACHE_STORE=database SESSION_LIFETIME=720 \
        LARAVEL_STORAGE_PATH="$V" PK95_ROOT="$OLD" PHP_CLI_SERVER_WORKERS=4
}
halt() { # signal
    [ -f "$PK95_STATE/pids" ] || return 0
    while read -r pid; do
        pkill "-$1" -P "$pid" 2>/dev/null || true
        kill "-$1" "$pid" 2>/dev/null || true
    done < "$PK95_STATE/pids"
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
        alive=
        while read -r pid; do kill -0 "$pid" 2>/dev/null && alive=1; done < "$PK95_STATE/pids"
        [ -n "$alive" ] || break
        sleep 1
    done
    rm -f "$PK95_STATE/pids"
}
run() { # in the background, its output in a file
    nohup "$@" >> "$PK95_STATE/log" 2>&1 < /dev/null &
    echo $! >> "$PK95_STATE/pids"
}

case $1 in
old)
    halt TERM
    (umask 022; mkdir -p "$V/app/private" "$V/app/public" "$V/framework/cache/data" "$V/framework/sessions" "$V/framework/views" "$V/logs")
    [ -s "$V/app/private/app.key" ] || (umask 077; php -r 'echo "base64:".base64_encode(random_bytes(32));' > "$V/app/private/app.key")
    [ -f "$V/database.sqlite" ] || (umask 022; : > "$V/database.sqlite")
    environment php
    cd "$OLD"
    php artisan migrate --force >&2
    php artisan pk95proxapps:recover >&2
    run php artisan queue:work --sleep=1 --tries=1 --timeout=7300
    run php artisan queue:work --sleep=1 --tries=1 --timeout=7300
    cd public
    run php -S "127.0.0.1:$PORT" ../vendor/laravel/framework/src/Illuminate/Foundation/resources/server.php ;;
new)
    halt KILL # a worker in the middle of something does not stop by itself
    environment go
    export PK95PROXAPPS_STORAGE="$V" PK95PROXAPPS_LISTEN="127.0.0.1:$PORT"
    run "$PK95_NEW" ;;
stop) halt TERM ;;
php)
    shift
    environment php
    cd "$OLD"
    php "$HERE/old.php" "$@" ;;
file) stat -c '%a %u' "$V/$2" 2>/dev/null || stat -f '%Lp %u' "$V/$2" ;;
sum) cksum < "$V/$2" ;;
esac
