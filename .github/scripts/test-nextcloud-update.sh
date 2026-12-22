#!/usr/bin/env bash
# Runs catalog/nextcloud-aio/update.sh against a made-up docker: the update must fail while Nextcloud itself
# does not work, even though the AIO interface answers.
set -euo pipefail
cd "$(dirname "$0")/../.."
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
mkdir "$dir/bin"
cat > "$dir/bin/docker" <<'SH'
#!/usr/bin/env bash
# docker as update.sh uses it; $STATUS is what "occ status" says, empty = the container does not answer.
case "$*" in
  "ps -a --format {{.Names}}" | "ps --format {{.Names}}") printf '%s\n' nextcloud-aio-mastercontainer nextcloud-aio-nextcloud ;;
  *occ\ status*) [[ -n "$STATUS" ]] && echo "$STATUS" || exit 1 ;;
  *aio-version.twig*) echo "v11.1.0" ;;
  logs*) echo "log of nextcloud" ;;
esac
exit 0
SH
printf '#!/bin/sh\nexit 0\n' > "$dir/bin/sleep"
chmod +x "$dir/bin/docker" "$dir/bin/sleep"

fail=0
run() {
  local want=$1 name=$2
  if STATUS=$3 PATH="$dir/bin:$PATH" bash -euo pipefail catalog/nextcloud-aio/update.sh >"$dir/out" 2>&1; then got=0; else got=1; fi
  if [[ "$got" == "$want" ]]; then
    echo "ok   $name"
  else
    echo "FAIL $name: Exit $got statt $want"
    cat "$dir/out"
    fail=1
  fi
}
run 0 'Nextcloud works' '{"installed":true,"maintenance":false,"needsDbUpgrade":false,"versionstring":"31.0.0"}'
run 1 'maintenance mode' '{"installed":true,"maintenance":true,"needsDbUpgrade":false}'
run 1 'database upgrade pending' '{"installed":true,"maintenance":false,"needsDbUpgrade":true}'
run 1 'Nextcloud does not answer' ''
grep -q 'Nextcloud 31.0.0 läuft' <(STATUS='{"installed":true,"maintenance":false,"needsDbUpgrade":false,"versionstring":"31.0.0"}' \
  PATH="$dir/bin:$PATH" bash -euo pipefail catalog/nextcloud-aio/update.sh 2>&1) && echo "ok   version shown" || { echo "FAIL version"; fail=1; }
exit "$fail"
