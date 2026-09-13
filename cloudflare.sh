#!/usr/bin/env bash
set -euo pipefail

FILE="${FILE:-/etc/caddy/cloudflare_ips.txt}"
RELOAD="${RELOAD:-caddy}"
EXTRA_TRUSTED="${EXTRA_TRUSTED:-127.0.0.0/8 ::1/128}"
[[ -r /etc/caddy/cloudflare-ips ]] && source /etc/caddy/cloudflare-ips

NEW_FILE="${FILE}.new"

IPV4="$(curl --fail --silent --show-error --location \
	https://www.cloudflare.com/ips-v4)"
IPV6="$(curl --fail --silent --show-error --location \
	https://www.cloudflare.com/ips-v6)"

validate_list() {
	local list="$1"
	local cidr

	[[ -n "$list" ]] || return 1

	while IFS= read -r cidr; do
		[[ "$cidr" =~ ^[0-9A-Fa-f:.]+/[0-9]{1,3}$ ]] || return 1
	done <<< "$list"
}

validate_list "$IPV4"
validate_list "$IPV6"

{
	printf 'trusted_proxies static %s' "$EXTRA_TRUSTED"

	while IFS= read -r cidr; do
		[[ -n "$cidr" ]] && printf ' %s' "$cidr"
	done <<< "$IPV4"

	while IFS= read -r cidr; do
		[[ -n "$cidr" ]] && printf ' %s' "$cidr"
	done <<< "$IPV6"

	printf '\n'
} > "$NEW_FILE"

chmod 0644 "$NEW_FILE"

if [[ -f "$FILE" ]] && cmp --silent "$NEW_FILE" "$FILE"; then
	echo "No changes to Cloudflare IP ranges. Exiting without changes."
	exit 0
fi

mv -- "$NEW_FILE" "$FILE"
echo "Cloudflare IP ranges updated. Reloading $RELOAD."
systemctl reload "$RELOAD"