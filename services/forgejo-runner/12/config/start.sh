#!/bin/sh
# Starts the Forgejo Actions runner. Registers once (offline, with the shared
# secret in /data/secret; the server side is `forgejo forgejo-cli actions register`).
set -e
# CA bundle = system CAs (Let's Encrypt covers *.dev.ivoplas.com) + the mkcert root (still used by the Zaken stacks' own certificates).
# Lives in the named volume forgejo-runner-ca, which jobs mount read-only.
cat /etc/ssl/certs/ca-certificates.crt /dockworks-ca-src/rootCA.pem > /ca/ca-bundle.crt
export SSL_CERT_FILE=/ca/ca-bundle.crt
cd /data
[ -f .runner ] || forgejo-runner create-runner-file --instance https://forgejo.dev.ivoplas.com \
  --secret "$(cat /data/secret)" --name dockworks
exec forgejo-runner daemon --config /etc/forgejo-runner/config.yml
