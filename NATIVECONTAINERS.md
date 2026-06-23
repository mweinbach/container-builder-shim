# NativeContainers fork contract

Version `0.12.0-nc.1` is based on Apple `container-builder-shim` tag `0.12.0`, commit
`1886669727cbe52bd838b9bd0db7eaa9efcb8ce6`.

## Build-time SSH protocol

SSH agent forwarding is disabled unless the Build API request contains exactly one
gRPC metadata value:

```text
ssh: default
```

`default` is the only supported agent ID in this protocol version. Empty, duplicate,
custom, path-bearing, and key-bearing values fail the build. The shim obtains the
agent exclusively from the builder container's `SSH_AUTH_SOCK` environment variable,
requires that path to be a Unix-domain socket, and registers a read-only BuildKit SSH
session provider only for opted-in builds. It does not accept, read, or transport
private-key files.

The runtime that starts the builder is responsible for mounting the reviewed agent
socket and setting `SSH_AUTH_SOCK`. The request transports only the allowlisted agent
ID; it never transports a host path or private bytes.

## Pinned image build

The release path is deliberately local and artifact-only. It does not log in to a
registry, push an image, or mutate a tag. Run it from a clean checkout whose `HEAD` is
exactly the annotated `0.12.0-nc.1` tag:

```sh
make package-nativecontainers-image
```

This produces:

- `release/container-builder-shim-0.12.0-nc.1.oci.tar`
- `release/container-builder-shim-0.12.0-nc.1.digest`
- `release/container-builder-shim-0.12.0-nc.1.metadata.json`

The digest file contains the verified root OCI image descriptor digest, not a mutable
tag or a local image ID. The verifier hashes every referenced OCI blob, checks the buildx
metadata digest, validates the platform, entrypoint, version/revision/base-image
labels, extracts the shim from the image layers, and reads its Go build information.
The package fails unless the compiled `main.VERSION` linker value is exactly
`0.12.0-nc.1`.

The Dockerfile and packaging script pin these reviewed linux/arm64 manifests:

```text
docker.io/library/golang@sha256:947ae3b0cd304e36f40d31b5fb462fdcfa8dbed9578c376d0212bbb7b5b5fbb7
docker.io/moby/buildkit@sha256:59795d5a98a9e12ddf49567fcd1976a30f2d2a60ef469c2f9cedb9e5e3251b25
```

They were resolved from `golang:1.25-alpine` and `moby/buildkit:v0.26.2`, respectively.
Changing either digest is a reviewed release change. The build disables provenance
and SBOM side manifests, derives `SOURCE_DATE_EPOCH` from the tagged commit, rewrites
export timestamps, and avoids package-manager operations in the Dockerfile.

The command requires Go and a working Docker buildx builder. Registry access is
needed only when the two pinned manifests and their blobs are not already cached. The
upstream `.github/workflows/release.yml` is intentionally not used because it pushes
to Apple's registry namespace and its tag filter does not match NativeContainers fork
tags.
