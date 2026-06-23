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
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	ociIndexMediaType        = "application/vnd.oci.image.index.v1+json"
	ociManifestMediaType     = "application/vnd.oci.image.manifest.v1+json"
	ociConfigMediaType       = "application/vnd.oci.image.config.v1+json"
	ociLayerMediaType        = "application/vnd.oci.image.layer.v1.tar"
	ociLayerGzipMediaType    = "application/vnd.oci.image.layer.v1.tar+gzip"
	dockerLayerGzipMediaType = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	shimPath                 = "usr/local/bin/container-builder-shim"
	shimModulePath           = "github.com/apple/container-builder-shim"
	maxMetadataSize          = 8 << 20
	maxShimSize              = 128 << 20
)

type Expectations struct {
	Version    string
	Revision   string
	GoImage    string
	FinalImage string
}

type Result struct {
	Digest string
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

type imageIndex struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Manifests     []descriptor `json:"manifests"`
}

type imageManifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}

type imageConfiguration struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		Entrypoint []string          `json:"Entrypoint"`
		Labels     map[string]string `json:"Labels"`
	} `json:"config"`
}

func VerifyArchive(archivePath string, metadataPath string, expected Expectations) (Result, error) {
	if err := validateExpectations(expected); err != nil {
		return Result{}, err
	}

	root, err := extractArchive(archivePath)
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(root)

	var index imageIndex
	if err := readJSONFile(filepath.Join(root, "index.json"), &index); err != nil {
		return Result{}, fmt.Errorf("read OCI index: %w", err)
	}
	if index.SchemaVersion != 2 || index.MediaType != ociIndexMediaType {
		return Result{}, fmt.Errorf("unsupported OCI index schema or media type")
	}
	if len(index.Manifests) != 1 {
		return Result{}, fmt.Errorf("OCI index contains %d manifests; want exactly 1", len(index.Manifests))
	}

	rootDescriptor := index.Manifests[0]
	manifestDescriptor, err := resolveManifestDescriptor(root, rootDescriptor)
	if err != nil {
		return Result{}, err
	}
	manifestPath, err := verifyBlob(root, manifestDescriptor)
	if err != nil {
		return Result{}, fmt.Errorf("verify image manifest: %w", err)
	}

	var manifest imageManifest
	if err := readJSONFile(manifestPath, &manifest); err != nil {
		return Result{}, fmt.Errorf("read image manifest: %w", err)
	}
	if manifest.SchemaVersion != 2 || manifest.MediaType != ociManifestMediaType {
		return Result{}, fmt.Errorf("unsupported image manifest schema or media type")
	}
	if manifest.Config.MediaType != ociConfigMediaType {
		return Result{}, fmt.Errorf("unsupported image config media type %q", manifest.Config.MediaType)
	}
	if len(manifest.Layers) == 0 {
		return Result{}, fmt.Errorf("image has no filesystem layers")
	}

	configPath, err := verifyBlob(root, manifest.Config)
	if err != nil {
		return Result{}, fmt.Errorf("verify image config: %w", err)
	}
	var config imageConfiguration
	if err := readJSONFile(configPath, &config); err != nil {
		return Result{}, fmt.Errorf("read image config: %w", err)
	}
	if err := verifyConfiguration(config, expected); err != nil {
		return Result{}, err
	}

	for index, layer := range manifest.Layers {
		if !supportedLayerMediaType(layer.MediaType) {
			return Result{}, fmt.Errorf("layer %d has unsupported media type %q", index, layer.MediaType)
		}
		if _, err := verifyBlob(root, layer); err != nil {
			return Result{}, fmt.Errorf("verify layer %d: %w", index, err)
		}
	}

	shim, err := extractShim(root, manifest.Layers)
	if err != nil {
		return Result{}, err
	}
	defer os.Remove(shim)
	if err := verifyEmbeddedVersion(shim, expected.Version); err != nil {
		return Result{}, err
	}

	if err := verifyBuildMetadata(metadataPath, rootDescriptor.Digest); err != nil {
		return Result{}, err
	}

	return Result{Digest: rootDescriptor.Digest}, nil
}

func resolveManifestDescriptor(root string, rootDescriptor descriptor) (descriptor, error) {
	rootPath, err := verifyBlob(root, rootDescriptor)
	if err != nil {
		return descriptor{}, fmt.Errorf("verify root image descriptor: %w", err)
	}

	switch rootDescriptor.MediaType {
	case ociManifestMediaType:
		return rootDescriptor, nil
	case ociIndexMediaType:
		var nestedIndex imageIndex
		if err := readJSONFile(rootPath, &nestedIndex); err != nil {
			return descriptor{}, fmt.Errorf("read root image index: %w", err)
		}
		if nestedIndex.SchemaVersion != 2 || nestedIndex.MediaType != ociIndexMediaType {
			return descriptor{}, fmt.Errorf("unsupported root image index schema or media type")
		}
		if len(nestedIndex.Manifests) != 1 {
			return descriptor{}, fmt.Errorf("root image index contains %d manifests; want exactly 1", len(nestedIndex.Manifests))
		}
		manifest := nestedIndex.Manifests[0]
		if manifest.MediaType != ociManifestMediaType {
			return descriptor{}, fmt.Errorf("unsupported image manifest media type %q", manifest.MediaType)
		}
		return manifest, nil
	default:
		return descriptor{}, fmt.Errorf("unsupported root image media type %q", rootDescriptor.MediaType)
	}
}

func validateExpectations(expected Expectations) error {
	if expected.Version == "" || expected.Revision == "" || expected.GoImage == "" || expected.FinalImage == "" {
		return fmt.Errorf("all release image expectations are required")
	}
	if len(expected.Revision) != 40 {
		return fmt.Errorf("source revision must be a full 40-character commit")
	}
	if _, err := hex.DecodeString(expected.Revision); err != nil {
		return fmt.Errorf("source revision must be hexadecimal")
	}
	if !immutableReference(expected.GoImage) || !immutableReference(expected.FinalImage) {
		return fmt.Errorf("base image expectations must use sha256 digest references")
	}
	return nil
}

func immutableReference(reference string) bool {
	parts := strings.Split(reference, "@sha256:")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != 64 {
		return false
	}
	_, err := hex.DecodeString(parts[1])
	return err == nil
}

func extractArchive(archivePath string) (string, error) {
	archive, err := os.Open(archivePath)
	if err != nil {
		return "", fmt.Errorf("open OCI archive: %w", err)
	}
	defer archive.Close()

	root, err := os.MkdirTemp("", "nc-builder-image-")
	if err != nil {
		return "", err
	}
	cleanUp := true
	defer func() {
		if cleanUp {
			_ = os.RemoveAll(root)
		}
	}()

	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read OCI archive: %w", err)
		}

		name, err := safeArchivePath(header.Name)
		if err != nil {
			return "", err
		}
		if name == "." {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(name))

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return "", err
			}
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 {
				return "", fmt.Errorf("archive entry %q has a negative size", name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return "", err
			}
			file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return "", fmt.Errorf("create archive entry %q: %w", name, err)
			}
			_, copyErr := io.CopyN(file, reader, header.Size)
			closeErr := file.Close()
			if copyErr != nil {
				return "", fmt.Errorf("extract archive entry %q: %w", name, copyErr)
			}
			if closeErr != nil {
				return "", closeErr
			}
		default:
			return "", fmt.Errorf("archive entry %q has unsupported type %d", name, header.Typeflag)
		}
	}

	cleanUp = false
	return root, nil
}

func safeArchivePath(name string) (string, error) {
	name = strings.TrimPrefix(filepath.ToSlash(name), "./")
	clean := path.Clean(name)
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("unsafe archive path %q", name)
	}
	return clean, nil
}

func verifyBlob(root string, item descriptor) (string, error) {
	hexDigest, err := sha256Hex(item.Digest)
	if err != nil {
		return "", err
	}
	if item.Size < 0 {
		return "", fmt.Errorf("blob %s has a negative size", item.Digest)
	}

	filePath := filepath.Join(root, "blobs", "sha256", hexDigest)
	file, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("open blob %s: %w", item.Digest, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != item.Size {
		return "", fmt.Errorf("blob %s size/type does not match its descriptor", item.Digest)
	}

	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != hexDigest {
		return "", fmt.Errorf("blob %s content digest is sha256:%s", item.Digest, actual)
	}
	return filePath, nil
}

func sha256Hex(digest string) (string, error) {
	const prefix = "sha256:"
	if !strings.HasPrefix(digest, prefix) || len(digest) != len(prefix)+64 {
		return "", fmt.Errorf("unsupported digest %q", digest)
	}
	hexDigest := strings.TrimPrefix(digest, prefix)
	if _, err := hex.DecodeString(hexDigest); err != nil {
		return "", fmt.Errorf("invalid digest %q", digest)
	}
	return hexDigest, nil
}

func readJSONFile(filePath string, value any) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	decoder := json.NewDecoder(io.LimitReader(file, maxMetadataSize))
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return fmt.Errorf("JSON document has trailing data")
	}
	return nil
}

func verifyConfiguration(config imageConfiguration, expected Expectations) error {
	if config.OS != "linux" || config.Architecture != "arm64" {
		return fmt.Errorf("image platform is %s/%s; want linux/arm64", config.OS, config.Architecture)
	}
	if len(config.Config.Entrypoint) != 1 || config.Config.Entrypoint[0] != "/usr/local/bin/container-builder-shim" {
		return fmt.Errorf("image entrypoint is not the container-builder-shim binary")
	}

	wantedLabels := map[string]string{
		"org.opencontainers.image.version":      expected.Version,
		"org.opencontainers.image.revision":     expected.Revision,
		"org.opencontainers.image.base.name":    expected.FinalImage,
		"org.opencontainers.image.vendor":       "NativeContainers",
		"com.nativecontainers.builder.go-image": expected.GoImage,
		"org.opencontainers.image.source":       "https://github.com/apple/container-builder-shim",
	}
	for key, value := range wantedLabels {
		if config.Config.Labels[key] != value {
			return fmt.Errorf("image label %q is %q; want %q", key, config.Config.Labels[key], value)
		}
	}
	return nil
}

func supportedLayerMediaType(mediaType string) bool {
	return mediaType == ociLayerMediaType || mediaType == ociLayerGzipMediaType || mediaType == dockerLayerGzipMediaType
}

func extractShim(root string, layers []descriptor) (string, error) {
	output, err := os.CreateTemp("", "container-builder-shim-")
	if err != nil {
		return "", err
	}
	outputPath := output.Name()
	if err := output.Close(); err != nil {
		_ = os.Remove(outputPath)
		return "", err
	}
	found := false

	for _, layer := range layers {
		layerPath, err := verifyBlob(root, layer)
		if err != nil {
			_ = os.Remove(outputPath)
			return "", err
		}
		reader, err := openLayer(layerPath, layer.MediaType)
		if err != nil {
			_ = os.Remove(outputPath)
			return "", err
		}

		tarReader := tar.NewReader(reader)
		for {
			header, nextErr := tarReader.Next()
			if nextErr == io.EOF {
				break
			}
			if nextErr != nil {
				_ = reader.Close()
				_ = os.Remove(outputPath)
				return "", fmt.Errorf("read layer %s: %w", layer.Digest, nextErr)
			}

			name, pathErr := safeArchivePath(header.Name)
			if pathErr != nil {
				_ = reader.Close()
				_ = os.Remove(outputPath)
				return "", pathErr
			}
			if name == "usr/local/bin/.wh.container-builder-shim" || name == "usr/local/bin/.wh..wh..opq" {
				found = false
				continue
			}
			if name != shimPath {
				continue
			}
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				_ = reader.Close()
				_ = os.Remove(outputPath)
				return "", fmt.Errorf("shim layer entry is not a regular file")
			}
			if header.Size < 1 || header.Size > maxShimSize || header.Mode&0o111 == 0 {
				_ = reader.Close()
				_ = os.Remove(outputPath)
				return "", fmt.Errorf("shim layer entry has invalid size or mode")
			}

			file, createErr := os.OpenFile(outputPath, os.O_WRONLY|os.O_TRUNC, 0o700)
			if createErr != nil {
				_ = reader.Close()
				_ = os.Remove(outputPath)
				return "", createErr
			}
			_, copyErr := io.CopyN(file, tarReader, header.Size)
			closeErr := file.Close()
			if copyErr != nil || closeErr != nil {
				_ = reader.Close()
				_ = os.Remove(outputPath)
				if copyErr != nil {
					return "", copyErr
				}
				return "", closeErr
			}
			found = true
		}
		if err := reader.Close(); err != nil {
			_ = os.Remove(outputPath)
			return "", err
		}
	}

	if !found {
		_ = os.Remove(outputPath)
		return "", fmt.Errorf("image does not contain %s", shimPath)
	}
	return outputPath, nil
}

type layerReader struct {
	io.Reader
	close func() error
}

func (r *layerReader) Close() error {
	return r.close()
}

func openLayer(filePath string, mediaType string) (io.ReadCloser, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	if mediaType == ociLayerMediaType {
		return file, nil
	}
	if mediaType != ociLayerGzipMediaType && mediaType != dockerLayerGzipMediaType {
		_ = file.Close()
		return nil, fmt.Errorf("unsupported layer media type %q", mediaType)
	}

	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &layerReader{
		Reader: gzipReader,
		close: func() error {
			gzipErr := gzipReader.Close()
			fileErr := file.Close()
			if gzipErr != nil {
				return gzipErr
			}
			return fileErr
		},
	}, nil
}

func verifyEmbeddedVersion(shim string, expected string) error {
	elfFile, err := elf.Open(shim)
	if err != nil {
		return fmt.Errorf("shim is not an ELF executable: %w", err)
	}
	machine := elfFile.Machine
	if err := elfFile.Close(); err != nil {
		return err
	}
	if machine != elf.EM_AARCH64 {
		return fmt.Errorf("shim ELF machine is %s; want AArch64", machine)
	}

	info, err := buildinfo.ReadFile(shim)
	if err != nil {
		return fmt.Errorf("read shim Go build information: %w", err)
	}
	if info.Path != shimModulePath {
		return fmt.Errorf("shim module path is %q; want %q", info.Path, shimModulePath)
	}

	version := ""
	for _, setting := range info.Settings {
		if setting.Key != "-ldflags" {
			continue
		}
		fields := strings.Fields(setting.Value)
		for index, field := range fields {
			value := ""
			switch {
			case field == "-X" && index+1 < len(fields):
				value = fields[index+1]
			case strings.HasPrefix(field, "-X="):
				value = strings.TrimPrefix(field, "-X=")
			}
			if strings.HasPrefix(value, "main.VERSION=") {
				if version != "" {
					return fmt.Errorf("shim contains multiple main.VERSION linker values")
				}
				version = strings.TrimPrefix(value, "main.VERSION=")
			}
		}
	}
	if version == "" {
		return fmt.Errorf("shim has no embedded main.VERSION linker value")
	}
	if version != expected {
		return fmt.Errorf("shim embedded version is %q; want %q", version, expected)
	}
	return nil
}

func verifyBuildMetadata(metadataPath string, expectedDigest string) error {
	var metadata map[string]json.RawMessage
	if err := readJSONFile(metadataPath, &metadata); err != nil {
		return fmt.Errorf("read build metadata: %w", err)
	}
	raw, ok := metadata["containerimage.digest"]
	if !ok {
		return fmt.Errorf("build metadata has no containerimage.digest")
	}
	var digest string
	if err := json.Unmarshal(raw, &digest); err != nil {
		return fmt.Errorf("decode build metadata digest: %w", err)
	}
	if digest != expectedDigest {
		return fmt.Errorf("build metadata digest is %q; verified manifest digest is %q", digest, expectedDigest)
	}
	return nil
}
