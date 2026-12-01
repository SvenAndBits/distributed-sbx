# The hub daemon, as a container.
#
# Built from the repository root:
#   docker build -f packaging/docker/hubd.Dockerfile .

# The build stage runs on the builder's own platform and cross-compiles: hubd is
# pure Go, so a multi-platform build compiles natively for every target instead
# of under emulation. Only the runtime stage below runs as the target platform.
FROM --platform=$BUILDPLATFORM golang:1.27.3 AS build

WORKDIR /src

COPY go.mod go.sum ./
COPY third_party/charmbracelet/vt/go.mod third_party/charmbracelet/vt/go.sum ./third_party/charmbracelet/vt/
RUN go mod download

# The wire contract and the tunnel are shared with the node, so they sit beside
# the daemons rather than inside either.
COPY protocol/ ./protocol/
COPY filedetails/ ./filedetails/
COPY relayhttp/ ./relayhttp/
COPY tunnel/ ./tunnel/
COPY logging/ ./logging/
COPY setup/ ./setup/
COPY sshkeys/ ./sshkeys/
COPY projectidentity/ ./projectidentity/
COPY fleet/ ./fleet/
COPY hubd/ ./hubd/
COPY daemon/projects/ ./daemon/projects/
COPY daemon/sandbox/ ./daemon/sandbox/
COPY vault/ ./vault/
COPY third_party/charmbracelet/vt/ ./third_party/charmbracelet/vt/

ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/distributed-hubd ./hubd/cmd/distributed-hubd

# The licence and notice texts of the Go modules and the Go runtime linked into
# the binary, read out of the binary itself (IDL 0115).
COPY packaging/third-party-notices.sh ./packaging/
COPY packaging/golang/LICENSE ./packaging/golang/
RUN packaging/third-party-notices.sh /out/THIRD_PARTY_NOTICES /out/distributed-hubd

FROM debian:trixie-slim

# Every installed Debian package with the source package and version it was
# built from: what the source of a published image is fetched by
# (docs/releasing.md, Licences and source of the images).
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && install -d /usr/share/doc/distributed-hubd \
    && dpkg-query -W -f='${binary:Package}\t${Version}\t${source:Package}\t${source:Version}\n' \
       > /usr/share/doc/distributed-hubd/packages

# Keep the persisted volume's numeric owner unchanged across image upgrades.
RUN groupadd --gid 65532 distributed-hub \
    && useradd --uid 65532 --gid 65532 --create-home distributed-hub \
    && install -d -o 65532 -g 65532 /var/lib/distributed-hubd

# The version, which `distributed-doctor` reads from a container to plan its
# update: the tag it was pulled by can be `latest`.
ARG VERSION=dev
LABEL org.opencontainers.image.version=${VERSION}

# The licence of distributed-hubd; the Go modules and Debian packages in the
# image keep their own (docs/releasing.md, Licences and source of the images).
# The repository's licence change edits this value and the same label in
# packaging/sandbox-image/Dockerfile.
LABEL org.opencontainers.image.licenses="LicenseRef-Proprietary" \
      org.opencontainers.image.source="https://github.com/SvenAndBits/distributed-sbx"

COPY --from=build /out/distributed-hubd /distributed-hubd
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/distributed-hubd/THIRD_PARTY_NOTICES

USER 65532:65532

# What the hub must not forget: the operator's password, every node's
# credential, and the topics on them.
VOLUME /var/lib/distributed-hubd

# Everything else is configuration the operator supplies — above all
# DISTRIBUTED_ORIGINS and DISTRIBUTED_PUBLIC_URL, without which no browser can
# use this hub. These two are set because they are properties of being in a
# container rather than choices: loopback would be unreachable from outside it,
# and the database belongs on the volume.
ENV DISTRIBUTED_ADDR=0.0.0.0:29300
ENV DISTRIBUTED_DB=/var/lib/distributed-hubd/hub.db

EXPOSE 29300 29301

ENTRYPOINT ["/distributed-hubd"]

# The verb, so that `docker run <image>` serves and `docker run <image> reset`
# still overrides it. An ENTRYPOINT with no CMD would make the first of those
# print help instead of starting the daemon.
CMD ["serve"]
