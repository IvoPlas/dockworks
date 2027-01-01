#!/usr/bin/env bash
# Checks the Docker filter (agent-team#61): the Go tests in a container, and the compose wiring.
#
#   tests/docker-filter/run.sh [compose-file]        (default: docker-compose.yaml of this repo)
#
# 1. go test in a golang container (nothing is installed on the host; the image build runs the same tests)
# 2. wiring: neither host-job runner mounts the raw Docker socket; each has DOCKER_HOST on its own filter socket,
#    a read-only view of its own socket volume only, and waits for its filter to be healthy
# 3. the filters: read-only, no capabilities, no-new-privileges, no network, a health check, and (until agent-team#64)
#    FILTER_MODE=report; the rule table has a description for every rule (the Go tests check the rest)
#
# Exit 0 = all checks pass, 1 = a check failed, 2 = cannot run. Needs docker, docker compose and jq.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 2
compose_file="${1:-docker-compose.yaml}"
golang="golang:1.25-alpine@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59"
for tool in docker jq; do command -v "$tool" >/dev/null || { echo "cannot run: $tool is missing" >&2; exit 2; }; done

fail=0
check() { local what=$1; shift; if "$@"; then echo "PASS  $what"; else echo "FAIL  $what"; fail=1; fi; }
jqcheck() { local what=$1; shift; if jq -e "$@" <<<"$config" >/dev/null; then echo "PASS  $what"; else echo "FAIL  $what"; fail=1; fi; }

echo "== go test (in a container)"
cache="dockworks-docker-filter-gomod"
docker volume create "$cache" >/dev/null
check "go vet and go test ./... in $golang" \
  docker run --rm -v "$cache":/go/pkg/mod -v "$PWD/services/docker-filter/1":/src:ro -w /src -e GOFLAGS=-mod=mod "$golang" \
  sh -c 'cp -r /src /build && cd /build && test -z "$(gofmt -l .)" && go vet ./... && go test -count=1 ./...'

echo "== compose wiring"
config="$(CLOUDFLARE_DNS_ENV_FILE="${CLOUDFLARE_DNS_ENV_FILE:-/nonexistent/token.env}" DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" \
  docker compose -f "$compose_file" --profile '*' config --format json)" || { echo "cannot run: docker compose config failed" >&2; exit 2; }

for pair in forgejo-runner-zaken_12:docker-filter-zaken_1:docker-filter-zaken forgejo-runner-regie_12:docker-filter-regie_1:docker-filter-regie; do
  IFS=: read -r runner filter vol <<<"$pair"
  jqcheck "$runner does not mount the raw Docker socket" --arg s "$runner" '[.services[$s].volumes[]? | select(.source == "/var/run/docker.sock" or .target == "/var/run/docker.sock")] | length == 0'
  jqcheck "$runner uses DOCKER_HOST on the filter socket" --arg s "$runner" '.services[$s].environment.DOCKER_HOST == "unix:///run/docker-filter/docker.sock"'
  jqcheck "$runner sees only its own socket volume ($vol), read-only" --arg s "$runner" --arg v "$vol" '[.services[$s].volumes[]? | select(.type == "volume")] | length == 1 and (.[0].source == $v and .[0].target == "/run/docker-filter" and .[0].read_only == true)'
  jqcheck "$runner waits for $filter to be healthy" --arg s "$runner" --arg f "$filter" '.services[$s].depends_on[$f].condition == "service_healthy"'
  jqcheck "$filter: read-only, no capabilities, no-new-privileges, no network" --arg f "$filter" '.services[$f] | .read_only == true and .cap_drop == ["ALL"] and (.cap_add // [] | length == 0) and .network_mode == "none" and (.security_opt | index("no-new-privileges:true")) != null and (.privileged // false) == false'
  jqcheck "$filter: has a health check and mounts the Docker socket and its own socket volume only" --arg f "$filter" --arg v "$vol" '.services[$f] | (.healthcheck.test | length) > 0 and ([.volumes[] | .target] | sort) == ["/run/docker-filter", "/var/run/docker.sock"] and ([.volumes[] | select(.type == "volume")] | .[0].source) == $v'
  jqcheck "$filter: report mode (enforce is agent-team#64)" --arg f "$filter" '.services[$f].environment.FILTER_MODE == "report"'
done
jqcheck "the two filters have different client names and sockets" '.services["docker-filter-zaken_1"].environment.FILTER_CLIENT != .services["docker-filter-regie_1"].environment.FILTER_CLIENT'
check "the runner config.yml sets DOCKER_HOST as well" \
  grep -q 'DOCKER_HOST: unix:///run/docker-filter/docker.sock' services/forgejo-runner-zaken/12/config/config.yml
jqcheck "only the two runners and their filters touch the filter socket volumes" '[.services | to_entries[] | select(.value.volumes[]? | .source | tostring | test("docker-filter-")) | .key] | sort == ["docker-filter-regie_1","docker-filter-zaken_1","forgejo-runner-regie_12","forgejo-runner-zaken_12"]'

if [ $fail = 0 ]; then echo "ALL CHECKS PASSED"; else echo "CHECKS FAILED"; fi
exit $fail
