//===----------------------------------------------------------------------===//
// Copyright © 2026 Apple Inc. and the container-builder-shim project authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   https://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//===----------------------------------------------------------------------===//

package releaseimage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	testVersion    = "0.12.0-nc.2"
	testRevision   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testGoImage    = "docker.io/library/golang@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testFinalImage = "docker.io/moby/buildkit@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func TestVerifyArchive(t *testing.T) {
	archive, metadata, rootDigest := imageFixture(t, testVersion, testVersion, false)

	result, err := VerifyArchive(archive, metadata, testExpectations())
	if err != nil {
		t.Fatalf("VerifyArchive() error = %v", err)
	}
	if result.Digest != rootDigest {
		t.Fatalf("VerifyArchive() digest = %q, want %q", result.Digest, rootDigest)
	}
}

func TestVerifyArchiveRejectsWrongEmbeddedVersion(t *testing.T) {
	archive, metadata, _ := imageFixture(t, testVersion, "0.12.0-nc.0", false)

	_, err := VerifyArchive(archive, metadata, testExpectations())
	if err == nil || !strings.Contains(err.Error(), "embedded version") {
		t.Fatalf("VerifyArchive() error = %v, want embedded version failure", err)
	}
}

func TestVerifyArchiveRejectsCorruptLayer(t *testing.T) {
	archive, metadata, _ := imageFixture(t, testVersion, testVersion, true)

	_, err := VerifyArchive(archive, metadata, testExpectations())
	if err == nil || !strings.Contains(err.Error(), "content digest") {
		t.Fatalf("VerifyArchive() error = %v, want content digest failure", err)
	}
}

func TestVerifyArchiveRejectsMetadataDigestMismatch(t *testing.T) {
	archive, metadata, _ := imageFixture(t, testVersion, testVersion, false)
	if err := os.WriteFile(metadata, []byte(`{"containerimage.digest":"sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := VerifyArchive(archive, metadata, testExpectations())
	if err == nil || !strings.Contains(err.Error(), "build metadata digest") {
		t.Fatalf("VerifyArchive() error = %v, want metadata digest failure", err)
	}
}

func testExpectations() Expectations {
	return Expectations{
		Version:    testVersion,
		Revision:   testRevision,
		GoImage:    testGoImage,
		FinalImage: testFinalImage,
	}
}

func imageFixture(t *testing.T, labelVersion string, binaryVersion string, corruptLayer bool) (string, string, string) {
	t.Helper()
	binary := buildShimFixture(t, binaryVersion)
	layer := layerFixture(t, binary)
	layerDescriptor := descriptorFor(ociLayerGzipMediaType, layer)
	if corruptLayer {
		layer[len(layer)-1] ^= 1
	}

	configuration := imageConfiguration{
		Architecture: "arm64",
		OS:           "linux",
	}
	configuration.Config.Entrypoint = []string{"/usr/local/bin/container-builder-shim"}
	configuration.Config.Labels = map[string]string{
		"org.opencontainers.image.version":      labelVersion,
		"org.opencontainers.image.revision":     testRevision,
		"org.opencontainers.image.base.name":    testFinalImage,
		"org.opencontainers.image.vendor":       "NativeContainers",
		"com.nativecontainers.builder.go-image": testGoImage,
		"org.opencontainers.image.source":       "https://github.com/apple/container-builder-shim",
	}
	configBytes := mustJSON(t, configuration)
	configDescriptor := descriptorFor(ociConfigMediaType, configBytes)

	manifest := imageManifest{
		SchemaVersion: 2,
		MediaType:     ociManifestMediaType,
		Config:        configDescriptor,
		Layers:        []descriptor{layerDescriptor},
	}
	manifestBytes := mustJSON(t, manifest)
	manifestDescriptor := descriptorFor(ociManifestMediaType, manifestBytes)

	rootIndex := imageIndex{
		SchemaVersion: 2,
		MediaType:     ociIndexMediaType,
		Manifests:     []descriptor{manifestDescriptor},
	}
	rootIndexBytes := mustJSON(t, rootIndex)
	rootDescriptor := descriptorFor(ociIndexMediaType, rootIndexBytes)
	layoutIndex := imageIndex{
		SchemaVersion: 2,
		MediaType:     ociIndexMediaType,
		Manifests:     []descriptor{rootDescriptor},
	}
	indexBytes := mustJSON(t, layoutIndex)

	files := map[string][]byte{
		"oci-layout":                        []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"index.json":                        indexBytes,
		blobName(configDescriptor.Digest):   configBytes,
		blobName(layerDescriptor.Digest):    layer,
		blobName(manifestDescriptor.Digest): manifestBytes,
		blobName(rootDescriptor.Digest):     rootIndexBytes,
	}
	archive := filepath.Join(t.TempDir(), "image.oci.tar")
	writeTar(t, archive, files)

	metadata := filepath.Join(t.TempDir(), "metadata.json")
	metadataBytes := mustJSON(t, map[string]string{"containerimage.digest": rootDescriptor.Digest})
	if err := os.WriteFile(metadata, metadataBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return archive, metadata, rootDescriptor.Digest
}

func buildShimFixture(t *testing.T, version string) []byte {
	t.Helper()
	directory := t.TempDir()
	mainSource := []byte(`package main

import "fmt"

var VERSION = "dev"

func main() { fmt.Println(VERSION) }
`)
	if err := os.WriteFile(filepath.Join(directory, "main.go"), mainSource, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "go.mod"), []byte("module github.com/apple/container-builder-shim\n\ngo 1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(directory, "container-builder-shim")
	command := exec.Command(
		"go",
		"build",
		"-buildvcs=false",
		"-ldflags=-s -w -X main.VERSION="+version,
		"-o",
		binary,
		".",
	)
	command.Dir = directory
	command.Env = append(filteredEnvironment("GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "GOTOOLCHAIN"),
		"GOOS=linux",
		"GOARCH=arm64",
		"CGO_ENABLED=0",
		"GOFLAGS=",
		"GOTOOLCHAIN=local",
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build shim fixture: %v\n%s", err, output)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func filteredEnvironment(names ...string) []string {
	blocked := make(map[string]struct{}, len(names))
	for _, name := range names {
		blocked[name] = struct{}{}
	}
	result := make([]string, 0, len(os.Environ()))
	for _, value := range os.Environ() {
		name, _, _ := strings.Cut(value, "=")
		if _, ok := blocked[name]; !ok {
			result = append(result, value)
		}
	}
	return result
}

func layerFixture(t *testing.T, binary []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	gzipWriter := gzip.NewWriter(&compressed)
	gzipWriter.Header.ModTime = time.Unix(0, 0)
	tarWriter := tar.NewWriter(gzipWriter)
	header := &tar.Header{
		Name:     shimPath,
		Mode:     0o755,
		Size:     int64(len(binary)),
		ModTime:  time.Unix(0, 0),
		Typeflag: tar.TypeReg,
	}
	if err := tarWriter.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func descriptorFor(mediaType string, contents []byte) descriptor {
	digest := sha256.Sum256(contents)
	return descriptor{
		MediaType: mediaType,
		Digest:    "sha256:" + hex.EncodeToString(digest[:]),
		Size:      int64(len(contents)),
	}
}

func blobName(digest string) string {
	return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeTar(t *testing.T, output string, files map[string][]byte) {
	t.Helper()
	file, err := os.Create(output)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		contents := files[name]
		header := &tar.Header{
			Name:     name,
			Mode:     0o600,
			Size:     int64(len(contents)),
			ModTime:  time.Unix(0, 0),
			Typeflag: tar.TypeReg,
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
