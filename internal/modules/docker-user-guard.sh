#!/bin/sh
# Managed by keelbox. Guard system Docker bridges and forwarded DNAT.
set -efu
export LC_ALL=C
umask 077
cache=@CACHE@

if [ "${1-}" = remove ]; then
	for ipt in iptables ip6tables; do
		$ipt -w 10 -D DOCKER-USER -j KEELBOX-DOCKER 2>/dev/null || :
		$ipt -w 10 -F KEELBOX-DOCKER 2>/dev/null || :
		$ipt -w 10 -X KEELBOX-DOCKER 2>/dev/null || :
		# -X alone refuses a referenced or non-empty chain. Never flush it.
		marker=/run/keelbox-$ipt-docker-user
		if [ -f "$marker" ]; then
			$ipt -w 10 -X DOCKER-USER 2>/dev/null || :
			rm -f "$marker"
		fi
	done
	rm -f "$cache"
	exit 0
fi

discover() {
	ids=$(timeout 20 docker -H unix:///var/run/docker.sock network ls -q --no-trunc --filter driver=bridge) || return 1
	[ -n "$ids" ] || return 0
	# Split Docker's IDs, never its interface names. Globbing is off.
	# shellcheck disable=SC2086
	timeout 20 docker -H unix:///var/run/docker.sock network inspect --format '@BRIDGE_FORMAT@' $ids
}

custom_bridges() {
	while IFS= read -r bridge; do
		case "$bridge" in
			''|*[!A-Za-z0-9_.-]*|docker*|br-*) continue ;;
		esac
		[ "${#bridge}" -le 15 ] || continue
		printf '%s\n' "$bridge"
	done
}

# Never activate docker.socket from the early unit. On a partial or failed
# inspection keep the last complete list, including on a guard restart.
save=no
names=
if [ "${1-}" != early ] && raw=$(discover); then
	names=$(printf '%s\n' "$raw" | custom_bridges)
	save=yes
elif [ -r "$cache" ]; then
	names=$(custom_bridges < "$cache")
fi

guard() {
	# Only a successful table read can establish that the chain is missing.
	# Exit 4 includes a lock timeout, even on a box with IPv6 enabled.
	rules=$($ipt -w 10 -S 2>/dev/null) || {
		rc=$?
		if [ "$ipt" = ip6tables ] && [ "$rc" -ne 4 ]; then
			echo "keelbox: cannot read the ip6tables filter table, skipping IPv6" >&2
			return 0
		fi
		echo "keelbox: cannot read the $ipt filter table (exit $rc)" >&2
		return 1
	}
	chain=no
	first=yes
	jumps=0
	while IFS= read -r rule; do
		case "$rule" in
			'-N DOCKER-USER') chain=yes ;;
			'-A DOCKER-USER -j KEELBOX-DOCKER')
				jumps=$((jumps + 1)) ;;
			'-A DOCKER-USER '*) [ "$jumps" -gt 0 ] || first=no ;;
		esac
	done <<RULES
$rules
RULES
	if [ "$chain" = no ]; then
		$ipt -w 10 -N DOCKER-USER || return 1
		printf '%s\n' '# Managed by keelbox.' > "/run/keelbox-$ipt-docker-user" || return 1
	fi
	# Restore only our chain. Move a displaced jump in the same commit.
	{
		printf '%s\n' '*filter' ':KEELBOX-DOCKER - [0:0]' \
			'-A KEELBOX-DOCKER -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN' \
			'-A KEELBOX-DOCKER -i tailscale0 -j RETURN' \
			'-A KEELBOX-DOCKER -i docker0 -j RETURN' \
			'-A KEELBOX-DOCKER -i br-+ -j RETURN'
		if [ "$ipt" = iptables ]; then
			printf '%s\n' '@ALLOW4@'
		else
			printf '%s\n' '@ALLOW6@'
		fi
		printf '%s\n' '-A KEELBOX-DOCKER -o docker+ -m conntrack --ctstate NEW -j DROP' \
			'-A KEELBOX-DOCKER -o br-+ -m conntrack --ctstate NEW -j DROP'
		for bridge in $names; do
			printf '%s\n' "-A KEELBOX-DOCKER -i $bridge -o $bridge -j RETURN"
			printf '%s\n' "-A KEELBOX-DOCKER -o $bridge -m conntrack --ctstate NEW -j DROP"
		done
		interfaces='@INTERFACES@'
		for dev in $interfaces; do
			printf '%s\n' "-A KEELBOX-DOCKER -o $dev -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j RETURN"
		done
		printf '%s\n' '-A KEELBOX-DOCKER -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j DROP'
		if [ "$first" = no ] || [ "$jumps" -ne 1 ]; then
			while [ "$jumps" -gt 0 ]; do
				printf '%s\n' '-D DOCKER-USER -j KEELBOX-DOCKER'
				jumps=$((jumps - 1))
			done
			printf '%s\n' '-I DOCKER-USER 1 -j KEELBOX-DOCKER'
		fi
		printf '%s\n' COMMIT
	} | "${ipt}-restore" -w 10 --noflush
}

status=0
for ipt in iptables ip6tables; do
	guard || status=1
done

if [ "$save" = yes ]; then
	tmp=$(mktemp "$cache.XXXXXXXX")
	trap 'rm -f "$tmp"' EXIT
	{
		printf '%s\n' '# Managed by keelbox.'
		for bridge in $names; do printf '%s\n' "$bridge"; done
	} > "$tmp"
	mv -f "$tmp" "$cache"
fi
exit "$status"
