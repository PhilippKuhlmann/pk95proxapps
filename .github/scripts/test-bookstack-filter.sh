#!/usr/bin/env bash
# Tests the LDAP settings of catalog/bookstack: the filter line install.sh writes, and the repairs in update.sh
# of the filter (up to 2.0.0) and of the password (up to 2.0.1).
set -euo pipefail
cd "$(dirname "$0")/../.."
eval "$(sed -n '/^# >>> env quoting/,/^# <<< env quoting/p' catalog/bookstack/update.sh)"
eval "$(sed -n '/^# >>> user filter/,/^# <<< user filter/p' catalog/bookstack/update.sh)"
declare -F repair_filter quote_password envq >/dev/null || { echo "FAIL Funktionen nicht in update.sh gefunden"; exit 1; }

fail=0
check() {
  if [[ "$2" == "$3" ]]; then
    echo "ok   $1"
  else
    echo "FAIL $1: erwartet '$3', erhalten '$2'"
    fail=1
  fi
}

# install.sh: the lines that write the filter, as they stand in the script
written() {
  (
    eval "$(grep -E "^ +(default_filter=|echo \"LDAP_USER_FILTER=)" catalog/bookstack/install.sh)"
  )
}
check 'install: no filter given' "$(unset LDAP_USER_FILTER; written)" 'LDAP_USER_FILTER=(&(sAMAccountName={user}))'
check 'install: the default of app.yaml' "$(LDAP_USER_FILTER='(&(sAMAccountName={user}))' written)" 'LDAP_USER_FILTER=(&(sAMAccountName={user}))'
check 'install: an own filter' "$(LDAP_USER_FILTER='(&(objectClass=user)(sAMAccountName={user}))' written)" \
  'LDAP_USER_FILTER=(&(objectClass=user)(sAMAccountName={user}))'

# update.sh: repairs what 2.0.0 and older wrote, leaves everything else alone
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
repaired() {
  umask 077
  printf 'APP_URL=http://192.0.2.10:6875\nAUTH_METHOD=ldap\nLDAP_USER_FILTER=%s\nLDAP_VERSION=3\n' "$1" > "$dir/bookstack.env"
  repair_filter "$dir/bookstack.env" >/dev/null
  grep '^LDAP_USER_FILTER=' "$dir/bookstack.env"
}
check 'update: broken default' "$(repaired '(&(sAMAccountName={user))}')" 'LDAP_USER_FILTER=(&(sAMAccountName={user}))'
repaired '(&(sAMAccountName={user))}' >/dev/null
check 'update: repaired asks for new containers' "$env_changed" 1
env_changed=
repaired '(&(sAMAccountName={user}))' >/dev/null
check 'update: nothing to repair, containers stay' "$env_changed" ''
check 'update: broken default of app.yaml' "$(repaired '(&(sAMAccountName={user}))))}')" 'LDAP_USER_FILTER=(&(sAMAccountName={user}))'
check 'update: broken own filter' "$(repaired '(&(objectClass=user)(uid={user}))))}')" 'LDAP_USER_FILTER=(&(objectClass=user)(uid={user}))'
check 'update: filter changed by hand stays' "$(repaired '(&(objectClass=person)(sAMAccountName={user}))')" \
  'LDAP_USER_FILTER=(&(objectClass=person)(sAMAccountName={user}))'
repaired '(&(sAMAccountName={user))}' >/dev/null
check 'update: other lines stay' "$(tr '\n' ' ' < "$dir/bookstack.env")" \
  'APP_URL=http://192.0.2.10:6875 AUTH_METHOD=ldap LDAP_USER_FILTER=(&(sAMAccountName={user})) LDAP_VERSION=3 '
check 'update: file stays private' "$(stat -c %a "$dir/bookstack.env" 2>/dev/null || stat -f %Lp "$dir/bookstack.env")" '600'
printf 'APP_URL=http://192.0.2.10:6875\n' > "$dir/bookstack.env"
check 'update: without LDAP nothing changes' "$(repair_filter "$dir/bookstack.env"; cat "$dir/bookstack.env")" 'APP_URL=http://192.0.2.10:6875'

# update.sh: the LDAP password in quotes, where Compose would change it
quoted() {
  printf 'AUTH_METHOD=ldap\nLDAP_PASS=%s\nLDAP_VERSION=3\n' "$1" > "$dir/bookstack.env"
  env_changed=
  quote_password "$dir/bookstack.env" >/dev/null
  echo "$(grep '^LDAP_PASS=' "$dir/bookstack.env") $env_changed"
}
check 'update: password with $' "$(quoted 'ab$cd')" "LDAP_PASS='ab\$cd' 1"
check 'update: password with " #"' "$(quoted 'ab #cd')" "LDAP_PASS='ab #cd' 1"
check "update: password with ' and \$" "$(quoted "it's\$x")" 'LDAP_PASS="it'"'"'s$$x" 1'
check 'update: plain password stays' "$(quoted 'Abc123-x')" 'LDAP_PASS=Abc123-x '
check 'update: no bind user stays' "$(quoted 'false')" 'LDAP_PASS=false '
check 'update: quoted password stays' "$(quoted "'ab\$cd'")" "LDAP_PASS='ab\$cd' "
check 'update: twice is like once' "$(quoted 'ab$cd' >/dev/null; quote_password "$dir/bookstack.env"; grep '^LDAP_PASS=' "$dir/bookstack.env")" "LDAP_PASS='ab\$cd'"
exit "$fail"
