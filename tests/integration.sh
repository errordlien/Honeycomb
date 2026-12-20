#!/usr/bin/env bash
# End-to-end test: run the Honeycomb image behind a socket proxy, do a fresh
# install, then exercise Advanced apply and automatic rollback.
#
#   tests/integration.sh honeycomb:test
set -euo pipefail

IMAGE=${1:-honeycomb:test}
PORT=${HC_PORT:-18080}
SYNAPSE_PORT=${HC_SYNAPSE_PORT:-18008}
DATA=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-it.XXXXXX")
NET=honeycomb-it
B="http://127.0.0.1:$PORT"
JAR="$DATA.cookies"

cleanup() {
  status=$?
  if [ $status -ne 0 ]; then
    echo "::group::honeycomb logs"; docker logs honeycomb-it 2>&1 | tail -100 || true; echo "::endgroup::"
    echo "::group::synapse logs"; docker logs honeycomb-synapse 2>&1 | tail -100 || true; echo "::endgroup::"
  fi
  docker rm -f honeycomb-it honeycomb-it-proxy honeycomb-synapse honeycomb-postgres >/dev/null 2>&1 || true
  docker network rm "$NET" honeycomb >/dev/null 2>&1 || true
  exit $status
}
trap cleanup EXIT

step() { echo; echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
api() { curl -sS -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' "$@"; }
job_wait() {
  local id; id=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["id"])')
  for _ in $(seq 1 200); do
    out=$(api "$B/api/jobs/$id")
    state=$(echo "$out" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])')
    [ "$state" != running ] && break
    sleep 3
  done
  echo "$out" | python3 -c 'import json,sys; j=json.load(sys.stdin); print("\n".join("   " + l for l in (j["lines"] or []))); print("   error:", j.get("error", "")[:400])'
  echo "$state"
}

step "Starting socket proxy and Honeycomb"
docker network create "$NET" >/dev/null
docker run -d --name honeycomb-it-proxy --network "$NET" \
  -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e POST=1 -e ALLOW_START=1 -e ALLOW_STOP=1 -e ALLOW_RESTARTS=1 -e ALLOW_LOGS=1 -e DISABLE_IPV6=1 \
  -v /var/run/docker.sock:/var/run/docker.sock:ro --read-only --tmpfs /run \
  linuxserver/socket-proxy:latest >/dev/null
docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" \
  -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -e HONEYCOMB_HOST_DATA_DIR="$DATA" \
  -v "$DATA:/data" "$IMAGE" >/dev/null
for _ in $(seq 1 30); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
api "$B/api/state"; echo

step "Creating the admin with the setup token from the log"
TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
[ -n "$TOKEN" ] || fail "no setup token in the log"
api -X POST "$B/api/setup/admin" -d '{"token":"wrong","password":"integration-test-pw"}' | grep -q error || fail "wrong token accepted"
api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"integration-test-pw\"}" | grep -q '"ok":true' || fail "admin setup failed"

step "Saving settings and installing"
api -X PUT "$B/api/settings" -d "{\"serverName\":\"honeycomb.test\",\"publicBaseUrl\":\"https://matrix.honeycomb.test/\",\"synapse\":{\"image\":\"matrixdotorg/synapse:v1.167.1\",\"hostPort\":$SYNAPSE_PORT,\"maxUploadMb\":100,\"federation\":true,\"urlPreviews\":true,\"presence\":true,\"scheduledSend\":true},\"proxy\":{\"kind\":\"caddy\"},\"host\":{\"uid\":991,\"gid\":991}}" >/dev/null
result=$(api -X POST "$B/api/install" -d '{}' | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "install failed"
curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/versions" | grep -q '"versions"' || fail "Synapse client API not answering"
curl -fsS "$B/.well-known/matrix/server" | grep -q "matrix.honeycomb.test:443" || fail "server well-known wrong"
curl -fsS "$B/.well-known/matrix/client" | grep -q "https://matrix.honeycomb.test" || fail "client well-known wrong"

CFG=$(api "$B/api/config/synapse" | python3 -c 'import json,sys; print(json.load(sys.stdin)["yaml"])')
payload() { python3 -c 'import json,sys; print(json.dumps({"yaml": sys.argv[1], "reason": sys.argv[2]}))' "$1" "$2"; }

step "Validation rejects a bad value"
BAD=$(echo "$CFG" | sed 's/^max_upload_size: .*/max_upload_size: banana/')
api -X POST "$B/api/config/synapse/validate" -d "$(payload "$BAD" x)" | grep -q '"ok":false' || fail "bad value passed validation"

step "Applying an override"
GOOD=$(echo "$CFG" | sed 's/^max_upload_size: .*/max_upload_size: 250M/')
result=$(api -X POST "$B/api/config/synapse/apply" -d "$(payload "$GOOD" 'bigger uploads')" | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "apply failed"
api "$B/api/config/synapse" | grep -q max_upload_size || fail "override not listed"

step "A config that breaks Synapse at runtime is rolled back"
BROKEN=$(echo "$GOOD" | sed 's/    host: honeycomb-postgres/    host: no-such-db/')
result=$(api -X POST "$B/api/config/synapse/apply" -d "$(payload "$BROKEN" 'break it')" | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = failed ] || fail "broken config should fail"
echo "$result" | grep -q "Rolled back" || fail "no rollback happened"
curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/versions" >/dev/null || fail "Synapse down after rollback"
grep -q 'host: honeycomb-postgres' "$DATA/synapse/homeserver.yaml" 2>/dev/null || sudo grep -q 'host: honeycomb-postgres' "$DATA/synapse/homeserver.yaml" || fail "config not restored"

step "History has both changes"
n=$(api "$B/api/config/synapse/history" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["history"]))')
[ "$n" -ge 2 ] || fail "expected 2+ history entries, got $n"

echo
echo "All integration checks passed."
