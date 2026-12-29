#!/usr/bin/env bash
# A Keycloak in a container for the test of internal/serve/web that signs in at
# a real provider, on the loopback address:
#
#   test/lab/signin/keycloak.sh test   start it, run the test, remove it
#   test/lab/signin/keycloak.sh up     start it, and print what the test needs
#   test/lab/signin/keycloak.sh down   remove it
#
# It is also the broker for a provider of SAML, which is its realm "partner". The
# passwords of the people are in the two realms, those of the administrator and
# of the client are random.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
image="${KEYCLOAK_IMAGE:-quay.io/keycloak/keycloak:26.8.4}"
name=sidera-signin-keycloak port=55780

down() { docker rm -f "$name" >/dev/null 2>&1 || true; }

up() {
	down
	admin="$(openssl rand -hex 16)" secret="$(openssl rand -hex 16)"
	# on the host's network: it calls the test's server when a session ends
	docker create --name "$name" --network host -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD="$admin" \
		"$image" start-dev --import-realm --http-host 127.0.0.1 --http-port "$port" --hostname "http://127.0.0.1:$port" --http-management-port 55782 >/dev/null
	realm="$(mktemp -d)"
	mkdir "$realm/import"
	sed "s/@SECRET@/$secret/" "$here/realm.json" >"$realm/import/main.json"
	cp "$here/partner.json" "$realm/import/"
	chmod -R a+rX "$realm"
	docker cp "$realm/import" "$name:/opt/keycloak/data/" >/dev/null
	rm -r "${realm:?}"
	docker start "$name" >/dev/null
	export SERVE_TEST_KEYCLOAK="http://127.0.0.1:$port" SERVE_TEST_KEYCLOAK_ADMIN="$admin" SERVE_TEST_KEYCLOAK_SECRET="$secret"
	for _ in $(seq 90); do
		curl -fs "$SERVE_TEST_KEYCLOAK/realms/main" "$SERVE_TEST_KEYCLOAK/realms/partner" >/dev/null && return
		sleep 1
	done
	docker logs --tail 20 "$name" >&2
	echo "keycloak.sh: it does not start" >&2
	exit 1
}

case "${1:-}" in
up)
	up
	declare -p SERVE_TEST_KEYCLOAK SERVE_TEST_KEYCLOAK_ADMIN SERVE_TEST_KEYCLOAK_SECRET
	;;
down) down ;;
test)
	trap down EXIT
	up
	(cd "$here/../../.." && go test -count=1 -v -run TestKeycloak ./internal/serve/web)
	;;
*)
	sed -n '2,11s/^# \{0,1\}//p' "$0"
	exit 2
	;;
esac
