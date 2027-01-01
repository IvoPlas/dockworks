#!/bin/sh
# Hands the Cloudflare DNS token to Traefik's ACME DNS-01 provider without putting it in the
# container environment definition: the owner's env file is mounted read-only and only its
# CF_DNS_API_TOKEN line is read here, so the value never shows up in `docker compose config`
# or `docker inspect`. Nothing is printed. Then Traefik's own entrypoint takes over.
set -eu
file="${CLOUDFLARE_DNS_ENV_FILE:-/run/secrets/cloudflare-dns.env}"
if [ -r "$file" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      CF_DNS_API_TOKEN=*)
        value="${line#CF_DNS_API_TOKEN=}"
        value="${value#\"}"; value="${value%\"}"; value="${value#\'}"; value="${value%\'}"
        CF_DNS_API_TOKEN="$value"; export CF_DNS_API_TOKEN ;;
    esac
  done < "$file"
fi
if [ -z "${CF_DNS_API_TOKEN:-}" ]; then
  echo "dockworks-traefik: no CF_DNS_API_TOKEN in $file; Let's Encrypt DNS-01 will fail" >&2
fi
exec /entrypoint.sh "$@"
