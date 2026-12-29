#!/bin/sh
# Starts a voyage of sidera and waits for its run. It fails if the run does.
#
#   voyage.sh VOYAGE PARAMS      voyage.sh 12 '{"version": "1.4.2"}'
#
# SIDERA_URL is the address of the server, SIDERA_TOKEN the token of a
# program, and SIDERA_KEY says which job asks: the same key never starts a
# second run.
set -eu

api=${SIDERA_URL:?}/api/v1
params=${2:-"{}"}

# A server that restarts, or a lost answer, is asked again: the key makes
# that safe.
call() {
	echo "Authorization: Bearer ${SIDERA_TOKEN:?}" |
		curl -fsS -H @- --max-time 90 --retry 8 --retry-all-errors "$@"
}

run=$(call "$api/voyages/${1:?}/runs" -H "Idempotency-Key: ${SIDERA_KEY:?}" \
	--json "{\"mode\": \"apply\", \"params\": $params}")
id=$(printf '%s' "$run" | jq .id)
printf '%s' "$run" | jq -r '"The run is at \(.url)"'

while :; do
	run=$(call "$api/runs/$id?wait=50")
	state=$(printf '%s' "$run" | jq -r .state)
	case $state in queued | running) ;; *) break ;; esac
done

printf '%s' "$run" | jq -r '"\(.state), \(.changes) changes. \(.message // "")"'
[ "$state" = succeeded ]
