ARG BASE=base-a

FROM scratch AS base-a
COPY base-a /base
ENV PATH=/base-a/bin:/usr/bin
USER agent
WORKDIR /home/agent

FROM scratch AS base-b
COPY base-b /base
ENV PATH=/base-b/bin:/usr/bin
USER agent
WORKDIR /home/agent

FROM scratch AS toolchain
COPY nix /nix
COPY home-devbox /home/devbox
COPY code /code
COPY devbox /usr/local/bin/devbox

FROM ${BASE} AS composed
COPY --link --from=toolchain --chown=1000:1000 /nix /nix
COPY --link --from=toolchain --chown=1000:1000 /home/devbox /home/devbox
COPY --link --from=toolchain --chown=1000:1000 /code /code
COPY --link --from=toolchain /usr/local/bin/devbox /usr/local/bin/devbox
ENV PATH="/home/devbox/.nix-profile/bin:${PATH}" \
    NIX_CACHE_HOME=/home/devbox/.cache/nix \
    NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
