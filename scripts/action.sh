#!/usr/bin/env bash
# SPDX-License-Identifier: BSD-3-Clause
#
# action.sh files|outputs
#
# What action.yml does itself: it makes the files that tyto starts with, and the outputs once tyto is ready.
set -euo pipefail
umask 077

fail() { # fail TEXT
	echo "::error::${1//%/%25}"
	exit 1
}
put() { printf '%s=%s\n' "$1" "$2" >>"$GITHUB_OUTPUT"; }
random() { od -An -v -tx1 -N "$1" /dev/urandom | tr -d ' \n'; }

files() {
	local flag secret token dir
	# A secret often ends with a newline, which $() leaves out.
	secret=$(printf %s "$PASSWORD")
	# A line of the accounts and a command to the runner, as the mask below, end where it would break.
	[[ $secret != *[$'\r\n']* ]] || fail 'password: it has a line break'
	secret=${secret:-$(random 8)}
	token=$(random 24)
	echo "::add-mask::${secret//%/%25}"
	echo "::add-mask::$token"

	[[ $LOGIN != *:* ]] || fail "username: it has a colon, which ends the name in a file of accounts"
	[[ $REDFISH_PORT =~ ^[0-9]{1,5}$ ]] || fail "redfish-port: '$REDFISH_PORT' is no port"
	[[ $IPMI_PORT =~ ^[0-9]{1,5}$ ]] || fail "ipmi-port: '$IPMI_PORT' is no port"
	while read -r flag; do
		[[ -z $flag || $flag =~ ^--([a-z0-9-]+)(=.*)?$ ]] || fail "args: '$flag' is not one flag, as --name=value"
		case ${BASH_REMATCH[1]:-} in
		accounts | addr | admin-addr | admin-cert | admin-key | admin-token-file | count | ipmi-addr | platform | roost)
			fail "args: --${BASH_REMATCH[1]} is for the action itself to give"
			;;
		esac
	done <<<"$ARGS"

	if [ -z "$PLATFORM" ] && [ -z "$ROOST" ]; then PLATFORM=boot; fi
	dir=$(mktemp -d "$RUNNER_TEMP/tyto-XXXXXX")
	printf '%s:%s:Administrator\n' "$LOGIN" "$secret" >"$dir/accounts"
	printf %s "$token" >"$dir/token"
	put dir "$dir"
	put roost "${ROOST:-$GITHUB_ACTION_PATH/testing/roost}"
	put platform "${PLATFORM:+--platform=$PLATFORM}"
	put username "$LOGIN"
	put password "$secret"
	put token "$token"
}

outputs() {
	local redfish ipmi operator
	at() { sed -n "s/^$1 //p" "$DIR/stdout"; }
	redfish=$(at redfish) ipmi=$(at ipmi) operator=http://$(at admin)/admin/v1
	printf 'Authorization: Bearer %s' "$(<"$DIR/token")" >"$DIR/header"
	cat >"$DIR/act" <<END
#!/bin/sh
exec curl -sS --fail-with-body --noproxy '*' -H '@$DIR/header' \${2+--data-binary "\$2"} "$operator/\$1"
END
	chmod u+x "$DIR/act"
	put redfish "https://$redfish"
	put address "${redfish%:*}"
	put redfish-port "${redfish##*:}"
	put ipmi-port "${ipmi##*:}"
	put act "$DIR/act"
	put operator "$operator"
	echo "Redfish answers at https://$redfish${ipmi:+, and IPMI at UDP $ipmi}"
}

"$1"
