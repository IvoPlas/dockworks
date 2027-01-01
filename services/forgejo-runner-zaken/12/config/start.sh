#!/bin/sh
# Starts a host runner (RUNNER_NAME, default zaken-host). Registers once (offline,
# secret in /data/secret; server side: forgejo forgejo-cli actions register
# --scope <repo>): zaken-host for ivoplas/zaken-config, regie-host for ivoplas/regie.
set -e
# Trust the system CAs (Let's Encrypt covers *.dev.ivoplas.com) plus the mkcert root (still used by the Zaken stacks' own certificates)
cat /etc/ssl/certs/ca-certificates.crt "$HOME/Library/Application Support/mkcert/rootCA.pem" > /etc/ssl/dockworks-bundle.crt
export SSL_CERT_FILE=/etc/ssl/dockworks-bundle.crt
# Zaken checkouts belong to the Mac user; git refuses them for root otherwise
git config --global --add safe.directory '*'
cd /data
[ -f .runner ] || forgejo-runner create-runner-file --instance https://forgejo.dev.ivoplas.com \
  --secret "$(cat /data/secret)" --name "${RUNNER_NAME:-zaken-host}"
exec forgejo-runner daemon --config /etc/forgejo-runner/config.yml
