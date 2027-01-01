#!/usr/bin/env bash
# Proves the Let's Encrypt setup end to end against the STAGING CA, with a throwaway Traefik on
# 127.0.0.1:18443 (the real dockworks_traefik_3-8 is not touched). Needs the owner's Cloudflare token
# file (never printed) and the internet; it creates and removes _acme-challenge TXT records in the
# real ivoplas.com zone. Staging certificates are logged in public *test* CT logs (some sites index them), so only
# wildcard names are requested here too.
#
#   tests/acme-staging/run.sh [project-slug ...]     (default: heimdall)
#
# Checks: (1) a certificate is issued for each wildcard within the time limit, (2) its SAN list holds
# wildcard names only, (3) the key is EC P-384, (4) the issuer is the staging CA, (5) a container routed by a docker
# label (Host rule, tls=true, no certificate resolver of its own) is served over HTTPS with that wildcard certificate,
# (6) the token value appears nowhere in `docker inspect`, `docker compose config` or the container logs, (7) the vendored
# Sablier plugin loads from the image without contacting the plugin catalog.
set -euo pipefail
cd "$(dirname "$0")/../.."
slugs=("${@:-heimdall}")
export ACME_CA_SERVER="https://acme-staging-v02.api.letsencrypt.org/directory"
tokenfile="${CLOUDFLARE_DNS_ENV_FILE:-$HOME/.config/agent-team/cloudflare-dns.env}"
export CLOUDFLARE_DNS_ENV_FILE="$tokenfile"  # docker-compose.yaml requires it
[[ -r "$tokenfile" ]] || { echo "FAIL: no token file at $tokenfile" >&2; exit 2; }
dyn="$(mktemp -d)"; export ACMETEST_DYNAMIC="$dyn"
cp services/traefik/3-8/dynamic/certs-dev.yml "$dyn/"
for s in "${slugs[@]}"; do
  sed -e "s/cert-anchor-dev/cert-anchor-$s/" -e "s/cert-anchor\.dev\.ivoplas\.com/cert-anchor.$s.dev.ivoplas.com/" \
      -e "s/\*\.dev\.ivoplas\.com/*.$s.dev.ivoplas.com/" services/traefik/3-8/dynamic/certs-dev.yml > "$dyn/certs-$s.yml"
done
dc=(docker compose -p acmetest -f docker-compose.yaml -f tests/acme-staging/compose.override.yml)
cleanup() { "${dc[@]}" down -v --remove-orphans >/dev/null 2>&1 || true; rm -rf "$dyn"; }
trap cleanup EXIT
"${dc[@]}" up -d --build traefik_3-8 >/dev/null
fail=0
token="$(sed -n 's/^CF_DNS_API_TOKEN=//p' "$tokenfile" | tr -d "\"'")"
probe() { # host -> prints "issuer|sans|keyinfo" once a non-default certificate is served
  echo | openssl s_client -connect 127.0.0.1:18443 -servername "$1" 2>/dev/null | openssl x509 -noout -issuer -ext subjectAltName -text 2>/dev/null
}
for name in "test.dev.ivoplas.com" $(for s in "${slugs[@]}"; do echo "7.$s.dev.ivoplas.com"; done); do
  ok=0
  for _ in $(seq 1 60); do
    out="$(probe "$name" || true)"
    if grep -q "STAGING\|Staging\|(STAGING)" <<<"$out"; then ok=1; break; fi
    sleep 5
  done
  if [[ $ok -ne 1 ]]; then echo "FAIL: no staging certificate for $name within 5 minutes"; fail=1; continue; fi
  sans="$(grep -o 'DNS:[^,[:space:]]*' <<<"$out" | tr '\n' ' ')"
  echo "ok: $name -> issuer $(grep -m1 '^issuer' <<<"$out" | sed 's/issuer=//'), SANs: $sans"
  if grep -o 'DNS:[^,[:space:]]*' <<<"$out" | grep -qv 'DNS:\*\.'; then echo "FAIL: non-wildcard SAN for $name"; fail=1; fi
  grep -q 'secp384r1\|P-384' <<<"$out" || { echo "FAIL: key of $name is not EC P-384"; fail=1; }
done
# (5) a routed container: the way story instances and Zaken stacks are exposed
probe_host_name="7.${slugs[0]}.dev.ivoplas.com"
docker rm -f acmetest_whoami >/dev/null 2>&1 || true
docker run -d --name acmetest_whoami --network acmetest_acmetest \
  -l traefik.enable=true -l traefik.docker.network=acmetest_acmetest \
  -l "traefik.http.routers.acmetest-whoami.rule=Host(\`$probe_host_name\`)" -l traefik.http.routers.acmetest-whoami.tls=true \
  -l traefik.http.services.acmetest-whoami.loadbalancer.server.port=80 \
  -l "traefik.http.routers.acmetest-sablier.rule=Host(\`sablier.${slugs[0]}.dev.ivoplas.com\`)" -l traefik.http.routers.acmetest-sablier.tls=true \
  -l traefik.http.routers.acmetest-sablier.middlewares=acmetest-slaap -l traefik.http.routers.acmetest-sablier.service=acmetest-whoami \
  -l traefik.http.middlewares.acmetest-slaap.plugin.sablier.sablierUrl=http://127.0.0.1:1 \
  -l traefik.http.middlewares.acmetest-slaap.plugin.sablier.group=acmetest \
  -l traefik.http.middlewares.acmetest-slaap.plugin.sablier.dialTimeout=1s \
  -l traefik.http.middlewares.acmetest-slaap.plugin.sablier.blocking.timeout=1s traefik/whoami:v1.10.3 >/dev/null
trap 'docker rm -f acmetest_whoami >/dev/null 2>&1 || true; cleanup' EXIT
routed=0
for _ in $(seq 1 20); do
  body="$(curl -sk --max-time 5 --resolve "$probe_host_name:18443:127.0.0.1" "https://$probe_host_name:18443/" 2>/dev/null || true)"
  if grep -q "^Host: $probe_host_name" <<<"$body"; then routed=1; break; fi
  sleep 2
done
# (certificate identity is checked with openssl above; -k here only because the staging root is not in a trust store)
if [[ $routed -eq 1 ]]; then echo "ok: a label-routed container answers over HTTPS on $probe_host_name"; else echo "FAIL: the routed probe container did not answer"; fail=1; fi
out="$(probe "$probe_host_name" || true)"
grep -q "DNS:\*\.${slugs[0]}\.dev\.ivoplas\.com" <<<"$out" && echo "ok: it is served with the wildcard certificate" || { echo "FAIL: routed host is not served with the wildcard certificate"; fail=1; }
# (7) the vendored Sablier plugin is loaded from the image (/plugins-local) and the middleware works: with no Sablier
# behind it the plugin answers itself (not 404, which is what a router with a broken middleware gives)
plugin_host="sablier.${slugs[0]}.dev.ivoplas.com"; code=000
for _ in $(seq 1 10); do
  code="$(curl -sk -o /dev/null -w '%{http_code}' --max-time 8 --resolve "$plugin_host:18443:127.0.0.1" "https://$plugin_host:18443/" 2>/dev/null || true)"
  [[ "$code" != "404" && "$code" != "000" ]] && break; sleep 2
done
if docker exec acmetest_traefik test -f /plugins-local/src/github.com/sablierapp/sablier-traefik-plugin/.traefik.yml \
   && [[ "$code" != "404" && "$code" != "000" ]] && ! docker logs acmetest_traefik 2>&1 | grep -qi 'plugin.*\(error\|unable\|failed\)'; then
  echo "ok: the vendored Sablier plugin is loaded (middleware answered HTTP $code) and nothing was downloaded"
else
  echo "FAIL: vendored Sablier plugin (HTTP $code from $plugin_host, or a plugin error in the log)"; fail=1
fi
docker logs acmetest_traefik 2>&1 | grep -qi 'plugins.traefik.io\|downloading plugin' && { echo "FAIL: Traefik contacted the plugin catalog"; fail=1; }
leak=0
{ docker inspect acmetest_traefik; "${dc[@]}" config; docker logs acmetest_traefik 2>&1; } | grep -qF -- "$token" && leak=1
if [[ $leak -eq 1 ]]; then echo "FAIL: token value found in inspect/config/logs"; fail=1; else echo "ok: token value not in docker inspect, compose config or logs"; fi
[[ $fail -eq 0 ]] && echo "PASS" || { echo "FAILED"; docker logs --tail 40 acmetest_traefik 2>&1 | sed "s/$token/<redacted>/g"; }
exit $fail
