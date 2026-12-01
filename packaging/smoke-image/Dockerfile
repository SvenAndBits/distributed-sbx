# The smoke's fixture project image. It installs OpenCode itself, as any
# project image that declares a harness does: the smoke declares opencode, so
# preparation checks the native version, installs the login plugin and opens
# the guest store against a real musl CLI.
FROM alpine:3.24.4 AS opencode
RUN apk add --no-cache bash ca-certificates curl libstdc++
COPY packaging/opencode/install.sh /tmp/install-opencode.sh
RUN bash /tmp/install-opencode.sh /usr/local/bin/opencode

FROM alpine/git:2.54.0
RUN apk add --no-cache ca-certificates openssl curl busybox-extras python3 py3-requests nodejs libstdc++ github-cli
# Real GitLab CLI traffic exercises HTTPS placeholder substitution in the VM.
RUN set -eu; \
    case "$(apk --print-arch)" in \
      x86_64) arch=amd64; checksum=bc024819e7598b19429a199cd87f640d98b2b67416d8ad796f19e4260b57a7c7 ;; \
      aarch64) arch=arm64; checksum=60d0512085a8c1be7c5ef51aa7e4ee28213444cea0376b3260707d90489199ea ;; \
      *) echo "Unsupported GitLab CLI smoke architecture" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://gitlab.com/gitlab-org/cli/-/releases/v1.128.0/downloads/glab_1.128.0_linux_${arch}.tar.gz" -o /tmp/glab.tar.gz; \
    echo "$checksum  /tmp/glab.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/glab.tar.gz -C /usr/local bin/glab; \
    rm /tmp/glab.tar.gz; \
    glab --version
COPY --from=opencode /usr/local/bin/opencode /usr/local/bin/opencode
RUN test "$(opencode --version)" = "opencode v2.2.6"
