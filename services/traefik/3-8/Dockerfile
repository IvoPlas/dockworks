# Pinned by digest (tag v3.8.0): a moved tag cannot change what runs in the container that holds the DNS token.
FROM traefik:v3.8.0@sha256:00c9734983e74ae35a1fc18eaee9e9da13f3dde95c4e45b3b8c3b60e0dbd2d17 AS sablier-plugin

# The Sablier plugin is vendored at a fixed commit (tag v1.6.0) and loaded as a local plugin, so Traefik
# never downloads and runs code from the plugin catalog at start. To update: change the commit, rebuild, run
# tests/acme-staging/run.sh (it loads the plugin).
ARG SABLIER_PLUGIN_COMMIT=bff52043adab03e933ccbb2e6ea53c3a13efb856
ARG SABLIER_PLUGIN_DIR=/plugins-local/src/github.com/sablierapp/sablier-traefik-plugin
RUN mkdir -p "$SABLIER_PLUGIN_DIR" \
 && wget -qO- "https://codeload.github.com/sablierapp/sablier-traefik-plugin/tar.gz/${SABLIER_PLUGIN_COMMIT}" \
  | tar -xz -C "$SABLIER_PLUGIN_DIR" --strip-components=1 \
 && test -f "$SABLIER_PLUGIN_DIR/.traefik.yml" \
 && test -f "$SABLIER_PLUGIN_DIR/go.mod"

FROM traefik:v3.8.0@sha256:00c9734983e74ae35a1fc18eaee9e9da13f3dde95c4e45b3b8c3b60e0dbd2d17

COPY --from=sablier-plugin /plugins-local /plugins-local

# Reads the Cloudflare DNS token (Let's Encrypt DNS-01) from a mounted file, see the script.
COPY docker-entrypoint.sh /docker-entrypoint.sh
ENTRYPOINT ["/docker-entrypoint.sh"]

# Expose ports
EXPOSE 80 443 8080
