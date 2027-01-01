# Runbook: the development domain `dev.ivoplas.com`

Owner: devops-agent (platform). Story: IvoPlas/agent-team#37. Everything in Dockworks, and every story instance, lives under
`*.dev.ivoplas.com`; the old `*.ivoplas.dev` names are gone (no transition period). Nothing is reachable from the internet.

| Part | How it is set up |
|---|---|
| DNS (public) | Cloudflare: `*.dev.ivoplas.com` A `127.0.0.1`, DNS only. No record for `dev.ivoplas.com` itself, no wildcard `*.ivoplas.com`, no AAAA (except `::1`), no CNAME |
| DNS (local) | dnsmasq answers `127.0.0.1` for the same names, so development also works offline and behind a router with DNS-rebind protection (section 4) |
| Listening | Traefik publishes `127.0.0.1:80` and `127.0.0.1:443` only. The Cloudflare tunnel carries `git.ivoplas.com` only (read-only check: `dockworks-cert verify`) |
| Certificates | Let's Encrypt, DNS-01 through the Cloudflare API, key type EC384, **wildcard names only**: `*.dev.ivoplas.com` (`services/traefik/3-8/dynamic/certs-dev.yml`) and one `*.{slug}.dev.ivoplas.com` per project (`dockworks-cert add <Project>`). A story number never appears in the public Certificate Transparency logs |
| Token | A Cloudflare API token limited to DNS for this zone, IP-restricted; scope, filter and expiry are recorded privately (agent-team#37). It is a file outside this repo whose path is `CLOUDFLARE_DNS_ENV_FILE` in the git-ignored `.env`. Mounted read-only into the Traefik container only; read by its entrypoint, so the value is not in `docker compose config` or `docker inspect`. Never passed to story instances, never printed |
| State | Docker volume `dockworks_traefik_acme` (ACME account, certificates, keys). Not in git |

## 1. Daily use

- New project: `bin/project-scaffold <Project>` then `dockworks-cert add <Project>`; Traefik reloads by itself and the certificate
  is there after about 20 seconds.
- Check: `dockworks-cert list` (what is served), `dockworks-cert verify` (DNS at four resolvers, HTTPS + wildcard-only SAN,
  loopback-only ports, tunnel rules).
- Renewal is automatic (Traefik renews 30 days before expiry). The hourly `story-workspace sweep` also runs `dockworks-cert check`:
  **a certificate that is not renewed 21 days before expiry gives one macOS notification a day** saying that the token's IP
  filter no longer contains the current address, or that the token has expired. Renewal is retried by Traefik; elsewhere than at home or
  at work it fails quietly until you are back.

## 2. The token

- Rotate (before it expires, or after any doubt; the expiry check warns): create a new token with the same limited rights, overwrite the
  file named by `CLOUDFLARE_DNS_ENV_FILE` (keep mode 0600), then `docker compose up -d --no-deps traefik_3-8` (restarts Traefik
  only; a few seconds). Revoke the old token afterwards.
- Never paste the token into a chat, an issue, a log or a command line. `tests/acme-staging/run.sh` checks that the value is nowhere in
  `docker inspect`, `docker compose config` or the Traefik logs.

## 3. Test without touching the running stack

`tests/acme-staging/run.sh [project-slug ...]` starts a throwaway Traefik on `127.0.0.1:18443` against the Let's Encrypt **staging**
CA (its certificates are logged in public *test* CT logs, so only wildcard names are requested there too), with its own ACME volume and network, and checks: a wildcard certificate is
issued per name, SANs are wildcards only, the key is EC P-384, a label-routed container is served with it, the vendored Sablier plugin loads from the image, and the token leaks
nowhere. It creates and removes `_acme-challenge` TXT records in the real zone, so it needs the token file and the internet. About 30 s.

## 4. dnsmasq (owner, needs sudo)

`/opt/homebrew/etc/dnsmasq.conf` (root service, `no-resolv`): the retired name must never reach public DNS, because anyone could register
it. So it is **sinkholed, not removed**. Replace the two lines for the old name by
```
local=/ivoplas.dev/
local=/dev.ivoplas.com/
address=/dev.ivoplas.com/127.0.0.1
```
(`local=` makes dnsmasq answer NXDOMAIN itself and never forward). Then `sudo brew services restart dnsmasq`. Keep
`/etc/resolver/ivoplas.dev` (so every lookup of the old name goes to dnsmasq) **and add** `/etc/resolver/dev.ivoplas.com`
(`nameserver 127.0.0.1`, `port 53`). Remove the sinkhole only when no repository mentions the old name any more.
Without the new resolver file the system resolver asks the network's DNS, which also answers `127.0.0.1` (public record), so the new file only adds
offline use and protection against routers that drop private answers. Back up both files first; the rollback is putting them back.
`dockworks-cert verify` checks that the old name answers NXDOMAIN at dnsmasq and at the system resolver.

## 5. Certificate authority authorization (CAA)

`dockworks-cert caa` prints the two records to create at `dev.ivoplas.com` in Cloudflare (after the first production issuance, since
they name our ACME account); `dockworks-cert verify` checks them. They limit issuance under this name to wildcards from our own Let's Encrypt
account through DNS-01. Run `tests/acme-staging/run.sh` **before** adding them (the staging account is a different one).

## 6. Cut-over and rollback

The plan for the move to this domain (one window, preflight, rollback to a recorded commit) is kept in the private agent-team
repository. Rollback of this part alone: check out the commit that ran before, `docker compose up -d --no-deps` the changed services
(Traefik, Forgejo, Mailpit, RabbitMQ, RustFS, the runners), and keep the ACME volume: it does no harm and Let's Encrypt allows five
identical certificates a week.
