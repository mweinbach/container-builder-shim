#!/usr/bin/env bash
# Copyright © 2026 Apple Inc. and the container-builder-shim project authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#   https://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

set -euo pipefail

readonly VERSION="0.12.0-nc.1"
readonly GO_IMAGE="docker.io/library/golang@sha256:947ae3b0cd304e36f40d31b5fb462fdcfa8dbed9578c376d0212bbb7b5b5fbb7"
readonly FINAL_IMAGE="docker.io/moby/buildkit@sha256:59795d5a98a9e12ddf49567fcd1976a30f2d2a60ef469c2f9cedb9e5e3251b25"
readonly PLATFORM="linux/arm64"

readonly SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly REPOSITORY_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
readonly DOCKER_BIN="${DOCKER_BIN:-docker}"
readonly OUTPUT_DIR="${OUTPUT_DIR:-${REPOSITORY_ROOT}/release}"

fail() {
    echo "error: $*" >&2
    exit 1
}

require_digest_reference() {
    local reference="$1"
    if [[ ! "${reference}" =~ @sha256:[0-9a-f]{64}$ ]]; then
        fail "release image reference is not immutable: ${reference}"
    fi
}

command -v git >/dev/null 2>&1 || fail "git is required"
command -v go >/dev/null 2>&1 || fail "go is required"
command -v "${DOCKER_BIN}" >/dev/null 2>&1 || fail "${DOCKER_BIN} is required"
"${DOCKER_BIN}" buildx version >/dev/null 2>&1 || fail "docker buildx is required"

require_digest_reference "${GO_IMAGE}"
require_digest_reference "${FINAL_IMAGE}"

cd "${REPOSITORY_ROOT}"

tag="$(git describe --tags --exact-match HEAD 2>/dev/null || true)"
[[ "${tag}" == "${VERSION}" ]] || fail "HEAD must be exactly tag ${VERSION}; found ${tag:-no tag}"

if [[ -n "$(git status --porcelain --untracked-files=normal)" ]]; then
    fail "release packaging requires a clean working tree"
fi

revision="$(git rev-parse --verify HEAD)"
source_date_epoch="$(git show -s --format=%ct HEAD)"
[[ "${revision}" =~ ^[0-9a-f]{40}$ ]] || fail "could not resolve the source revision"
[[ "${source_date_epoch}" =~ ^[0-9]+$ ]] || fail "could not resolve SOURCE_DATE_EPOCH"

mkdir -p "${OUTPUT_DIR}"
work_dir="$(mktemp -d "${OUTPUT_DIR}/.container-builder-shim.XXXXXX")"
trap 'rm -rf "${work_dir}"' EXIT

archive_name="container-builder-shim-${VERSION}.oci.tar"
metadata_name="container-builder-shim-${VERSION}.metadata.json"
digest_name="container-builder-shim-${VERSION}.digest"

"${DOCKER_BIN}" buildx build \
    --platform "${PLATFORM}" \
    --provenance=false \
    --sbom=false \
    --build-arg "GO_IMAGE=${GO_IMAGE}" \
    --build-arg "FINAL_IMAGE=${FINAL_IMAGE}" \
    --build-arg "GIT_TAG=${VERSION}" \
    --build-arg "SOURCE_REVISION=${revision}" \
    --build-arg "SOURCE_DATE_EPOCH=${source_date_epoch}" \
    --metadata-file "${work_dir}/${metadata_name}" \
    --output "type=oci,dest=${work_dir}/${archive_name},rewrite-timestamp=true" \
    "${REPOSITORY_ROOT}"

digest="$(go run ./cmd/nc-image-verify \
    --archive "${work_dir}/${archive_name}" \
    --metadata "${work_dir}/${metadata_name}" \
    --version "${VERSION}" \
    --revision "${revision}" \
    --go-image "${GO_IMAGE}" \
    --final-image "${FINAL_IMAGE}")"

[[ "${digest}" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "verifier returned an invalid digest: ${digest}"
printf '%s\n' "${digest}" > "${work_dir}/${digest_name}"

mv -f "${work_dir}/${archive_name}" "${OUTPUT_DIR}/${archive_name}"
mv -f "${work_dir}/${metadata_name}" "${OUTPUT_DIR}/${metadata_name}"
mv -f "${work_dir}/${digest_name}" "${OUTPUT_DIR}/${digest_name}"

echo "verified-image-digest=${digest}"
