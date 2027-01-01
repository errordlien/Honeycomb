#!/usr/bin/env bash
# Runs internal/browser's tests against real Docker: two people's browsers, their
# sign-ins, and what they shouldn't be able to reach. The tests run in a
# container, because Honeycomb joins the browsers' networks itself.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'docker rm -f honeycomb-browser-test >/dev/null 2>&1 || true; docker run --rm -v "$work:/w" --entrypoint sh "$image" -c "rm -rf /w/*" || true; rm -rf "$work"' EXIT
image=$(sed -n 's/^ *image: \(chromedp.*\)/\1/p' internal/images/docker-compose.yml)
CGO_ENABLED=0 go test -c -o "$work/browser.test" ./internal/browser
mkdir "$work/data"
docker rm -f honeycomb-browser-test >/dev/null 2>&1 || true
docker run --rm --name honeycomb-browser-test -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$work/browser.test:/browser.test:ro" -v "$work/data:/data" \
  -e HONEYCOMB_BROWSER_SELF=honeycomb-browser-test -e HONEYCOMB_BROWSER_HOST="$work/data" \
  --entrypoint /browser.test "$image" -test.v -test.timeout 5m
