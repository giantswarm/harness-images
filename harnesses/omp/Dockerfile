# The build context is the repository's harnesses/ directory.
ARG BASE_IMAGE_REGISTRY=cgr.dev
ARG BUILDPLATFORM
FROM --platform=$BUILDPLATFORM ${BASE_IMAGE_REGISTRY}/chainguard/go:latest@sha256:6f5816885d51695ea2bc2713a1bee2d411071267c8f9d5375900974a4124cda2 AS builder
ARG TARGETARCH
ARG TARGETOS

WORKDIR /workspace
COPY omp/go.mod omp/go.sum ./
# go mod download retries a transient proxy error; a missing module still fails on the third attempt.
RUN --mount=type=cache,target=/root/go/pkg/mod,rw \
    --mount=type=cache,target=/root/.cache/go-build,rw \
    for attempt in 1 2 3; do \
        go mod download && break; \
        status=$?; [ "$attempt" -lt 3 ] || exit "$status"; \
        echo "go mod download failed (attempt $attempt of 3), retrying in 5s" >&2; sleep 5; \
    done
COPY omp/ ./
RUN --mount=type=cache,target=/root/go/pkg/mod,rw \
    --mount=type=cache,target=/root/.cache/go-build,rw \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -o /kagent-omp ./cmd

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
ARG OMP_VERSION=19.8.14
ARG OMP_AMD64_SHA256=6f4db3744f008082cd5ca764257ce8521ae4222e7965c06137037d94a8630132
ARG OMP_ARM64_SHA256=2dddc70986f1a634011e77038e20aaafa9eaea995ab0bef88c57f743efef5960
ARG TARGETARCH
ARG VERSION

# apk retries a transient mirror error; a missing package still fails on the third attempt.
RUN for attempt in 1 2 3; do \
        apk upgrade --no-cache && apk add --no-cache bash ca-certificates git libgcc libstdc++ lsof && break; \
        status=$?; [ "$attempt" -lt 3 ] || exit "$status"; \
        echo "apk failed (attempt $attempt of 3), retrying in 5s" >&2; sleep 5; \
    done \
    && case "${TARGETARCH}" in \
        amd64) platform="x64"; checksum="${OMP_AMD64_SHA256}" ;; \
        arm64) platform="arm64"; checksum="${OMP_ARM64_SHA256}" ;; \
        *) echo "unsupported target architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
    && wget -T 60 -t 3 -O /usr/local/bin/omp \
        "https://github.com/can1357/oh-my-pi/releases/download/v${OMP_VERSION}/omp-linux-musl-${platform}" \
    && echo "${checksum}  /usr/local/bin/omp" | sha256sum -c - \
    && chmod 0755 /usr/local/bin/omp \
    && addgroup -S -g 65532 kagent \
    && adduser -S -D -H -u 65532 -G kagent -h /data -s /sbin/nologin kagent \
    && mkdir -p /data/adapter /data/omp /data/workspace \
    && chown -R 65532:65532 /data

COPY --from=builder /kagent-omp /usr/local/bin/kagent-omp

USER 65532:65532
ENV HOME=/data
# The harness sets omp's working directory itself; /data is a volume that is
# empty on first start.
WORKDIR /
EXPOSE 80

LABEL org.opencontainers.image.source="https://github.com/giantswarm/harness-images"
LABEL org.opencontainers.image.description="Kagent oh-my-pi (omp) BYO Harness adapter"
LABEL org.opencontainers.image.version="$VERSION"

ENTRYPOINT ["/usr/local/bin/kagent-omp"]
