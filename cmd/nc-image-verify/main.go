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

package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/apple/container-builder-shim/internal/releaseimage"
)

func main() {
	archive := flag.String("archive", "", "path to the OCI image archive")
	metadata := flag.String("metadata", "", "path to docker buildx metadata JSON")
	version := flag.String("version", "", "expected embedded shim version")
	revision := flag.String("revision", "", "expected full source revision")
	goImage := flag.String("go-image", "", "expected immutable Go builder image")
	finalImage := flag.String("final-image", "", "expected immutable BuildKit base image")
	flag.Parse()

	if *archive == "" || *metadata == "" {
		fmt.Fprintln(os.Stderr, "archive and metadata paths are required")
		os.Exit(2)
	}

	result, err := releaseimage.VerifyArchive(*archive, *metadata, releaseimage.Expectations{
		Version:    *version,
		Revision:   *revision,
		GoImage:    *goImage,
		FinalImage: *finalImage,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "image verification failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(result.Digest)
}
