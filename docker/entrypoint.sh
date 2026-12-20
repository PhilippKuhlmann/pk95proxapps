#!/bin/sh
# Hands the volume to www-data (a new bind mount belongs to root) and starts the program without root.
# Started with another user ("docker run --user"), the program runs as that one.
set -e
[ "$(id -u)" = 0 ] || exec pk95proxapps
chown -R www-data:www-data /app/storage
exec su-exec www-data:www-data pk95proxapps
