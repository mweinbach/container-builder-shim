//===----------------------------------------------------------------------===//
// Copyright © 2025-2026 Apple Inc. and the container-builder-shim project authors.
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

package build

import (
	"fmt"
	"os"

	"github.com/moby/buildkit/session"
	"github.com/moby/buildkit/session/secrets/secretsprovider"
	"github.com/moby/buildkit/session/sshforward"
	"github.com/moby/buildkit/session/sshforward/sshprovider"
)

const sshAuthSockEnv = "SSH_AUTH_SOCK"

// parseSSHIDs validates the complete SSH request contract. Request metadata is
// intentionally limited to agent IDs: socket paths and private key material are
// never accepted from the client.
func parseSSHIDs(contextMap map[string][]string) ([]string, error) {
	ids, ok := contextMap[KeySSH]
	if !ok {
		return nil, nil
	}
	return validateSSHIDs(ids)
}

func validateSSHIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: %q metadata has no values", ErrInvalidSSHID, KeySSH)
	}

	validated := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id != sshforward.DefaultID {
			return nil, fmt.Errorf(
				"%w %q: only %q is supported",
				ErrInvalidSSHID,
				id,
				sshforward.DefaultID,
			)
		}
		if _, ok := seen[id]; ok {
			return nil, fmt.Errorf("%w %q: duplicate ID", ErrInvalidSSHID, id)
		}
		seen[id] = struct{}{}
		validated = append(validated, id)
	}

	return validated, nil
}

func sessionAttachables(opts *BOpts) ([]session.Attachable, error) {
	attachables := []session.Attachable{
		opts.FSSync,
		secretsprovider.FromMap(opts.Secrets),
	}

	if len(opts.SSHIDs) == 0 {
		return attachables, nil
	}

	provider, err := newSSHAgentProvider(opts.SSHIDs, os.Getenv(sshAuthSockEnv))
	if err != nil {
		return nil, err
	}
	attachables = append(attachables, provider)
	return attachables, nil
}

func newSSHAgentProvider(ids []string, socketPath string) (session.Attachable, error) {
	validated, err := validateSSHIDs(ids)
	if err != nil {
		return nil, err
	}

	if socketPath == "" {
		return nil, fmt.Errorf("%w: agent environment is not set", ErrSSHAgentSocketUnavailable)
	}
	info, err := os.Lstat(socketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: agent endpoint cannot be inspected", ErrSSHAgentSocketUnavailable)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return nil, fmt.Errorf("%w: agent endpoint is not a Unix socket", ErrSSHAgentSocketUnavailable)
	}

	configs := make([]sshprovider.AgentConfig, 0, len(validated))
	for _, id := range validated {
		configs = append(configs, sshprovider.AgentConfig{
			ID:    id,
			Paths: []string{socketPath},
		})
	}

	provider, err := sshprovider.NewSSHAgentProvider(configs)
	if err != nil {
		return nil, fmt.Errorf("%w: provider initialization failed", ErrSSHAgentSocketUnavailable)
	}
	return provider, nil
}
