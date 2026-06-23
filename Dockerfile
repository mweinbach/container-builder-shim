# NativeContainers release builds override these with reviewed immutable
# linux/arm64 manifest digests. The defaults are pinned to the manifests used
# for 0.12.0-nc.1 so an unqualified release build cannot drift with a tag.
ARG GO_IMAGE=docker.io/library/golang@sha256:947ae3b0cd304e36f40d31b5fb462fdcfa8dbed9578c376d0212bbb7b5b5fbb7
ARG FINAL_IMAGE=docker.io/moby/buildkit@sha256:59795d5a98a9e12ddf49567fcd1976a30f2d2a60ef469c2f9cedb9e5e3251b25
ARG GIT_TAG=0.12.0-nc.1
ARG SOURCE_REVISION=unknown
ARG SOURCE_DATE_EPOCH=0

FROM ${GO_IMAGE} AS build-base

ARG GIT_TAG
ENV VERSION=${GIT_TAG}

WORKDIR /src

# Copy dependency manifests and vendor directory first for better caching
COPY go.mod go.sum ./
COPY vendor vendor

# Copy the rest of the application source code
COPY *.go .
COPY ./pkg ./pkg

# Ensure TARGETARCH and TARGETOS are set if cross-compiling (e.g., via --build-arg)
# Defaulting to arm64/linux if not set
RUN GOARCH=${TARGETARCH:-arm64} GOOS=${TARGETOS:-linux} CGO_ENABLED=0 go build \
	-v \
	-buildvcs=false \
	-ldflags "-w -s -extldflags '-static' -X main.VERSION=${VERSION}" \
	-tags "osusergo netgo static_build seccomp" \
	-o /usr/local/bin/container-builder-shim

# Final Image
FROM ${FINAL_IMAGE} AS final
ARG GO_IMAGE
ARG FINAL_IMAGE
ARG GIT_TAG
ARG SOURCE_REVISION
LABEL org.opencontainers.image.source="https://github.com/apple/container-builder-shim" \
      org.opencontainers.image.version="${GIT_TAG}" \
      org.opencontainers.image.revision="${SOURCE_REVISION}" \
      org.opencontainers.image.base.name="${FINAL_IMAGE}" \
      com.nativecontainers.builder.go-image="${GO_IMAGE}" \
      org.opencontainers.image.vendor="NativeContainers"
COPY --from=build-base /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build-base /usr/local/bin/container-builder-shim /usr/local/bin/container-builder-shim

ENTRYPOINT ["/usr/local/bin/container-builder-shim"]
