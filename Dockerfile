# ========================================================
# Stage: Builder
# The agent is pure Go (CGO off): it manages a managed xray
# child but embeds nothing, so no frontend or C toolchain.
# ========================================================
FROM golang:1.27-alpine AS builder
WORKDIR /app
ARG TARGETARCH
ARG TARGETVARIANT

RUN apk --no-cache --update add curl unzip

COPY . .

# armv5/armv6 are custom build tags (Go 1.27 dropped the goarm
# constraint); armv7 and everything else need no tag. Docker's
# TARGETVARIANT is empty/v6/v7 on arm.
RUN set -eux; \
    case "$TARGETVARIANT" in \
      v5) TAGS="armv5" ;; \
      v6) TAGS="armv6" ;; \
      *)  TAGS="" ;; \
    esac; \
    CGO_ENABLED=0 GOOS=linux GOARCH="$TARGETARCH" \
      go build -tags "$TAGS" -ldflags "-w -s" -o /xui-agent ./cmd/xui-agent

# Xray core is downloaded per platform, matching the release asset layout
# (xray-linux-<platform>); arm32 uses Xray's arm32-v7a/arm32-v6 builds.
RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) PLATFORM=amd64;   XZ=64 ;; \
      arm64) PLATFORM=arm64;   XZ=arm64-v8a ;; \
      386)   PLATFORM=386;     XZ=32 ;; \
      s390x) PLATFORM=s390x;   XZ=s390x ;; \
      arm)   XZ=arm32-v7a; \
             case "$TARGETVARIANT" in \
               v5) PLATFORM=armv5; XZ=arm32-v5 ;; \
               v6) PLATFORM=armv6; XZ=arm32-v6 ;; \
               *)  PLATFORM=armv7 ;; \
             esac ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    mkdir -p /stage/bin; \
    curl -fL --retry 5 --retry-delay 3 -o /x.zip \
      "https://github.com/XTLS/Xray-core/releases/download/v26.11.9/Xray-linux-${XZ}.zip"; \
    unzip -q /x.zip -d /xray; \
    install -m755 /xray/xray "/stage/bin/xray-linux-${PLATFORM}"; \
    rm -rf /xray /x.zip; \
    for g in geoip geosite; do \
      curl -fL --retry 5 --retry-delay 3 -o "/stage/bin/${g}.dat" \
        "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/${g}.dat"; \
    done

# ========================================================
# Stage: Final Image of xui-agent
# ========================================================
FROM alpine
ENV TZ=Asia/Tehran
WORKDIR /app

RUN apk add --no-cache ca-certificates tzdata bash curl

COPY --from=builder /xui-agent /usr/local/bin/xui-agent
COPY --from=builder /stage/bin /etc/x-ui-agent/bin
COPY install-agent.sh /app/install-agent.sh

ENV XUI_AGENT_DATA_DIR="/etc/x-ui-agent"
EXPOSE 2053
VOLUME [ "/etc/x-ui-agent" ]
CMD [ "/usr/local/bin/xui-agent" ]