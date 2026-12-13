# Forgejo runner whose jobs run in this container itself (label zaken-host),
# with the host's Docker and the Zaken checkouts: it updates the Zaken OTAP
# stacks on this machine. Registered for repo ivoplas/zaken-config only.
FROM data.forgejo.org/forgejo/runner:12
USER root
RUN apk add --no-cache bash coreutils curl docker-cli docker-cli-buildx docker-cli-compose git python3
COPY config/config.yml /etc/forgejo-runner/config.yml
COPY config/start.sh /usr/local/bin/start-runner
