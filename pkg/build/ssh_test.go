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
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/apple/container-builder-shim/pkg/fssync"
	"github.com/moby/buildkit/session"
	"google.golang.org/grpc"
)

const (
	fileSyncService = "moby.filesync.v1.FileSync"
	secretService   = "moby.buildkit.secrets.v1.Secrets"
	sshService      = "moby.sshforward.v1.SSH"
)

func TestParseSSHIDs(t *testing.T) {
	tests := []struct {
		name    string
		values  map[string][]string
		want    []string
		wantErr bool
	}{
		{name: "not opted in", values: map[string][]string{}, want: nil},
		{name: "default agent", values: map[string][]string{KeySSH: {"default"}}, want: []string{"default"}},
		{name: "empty metadata", values: map[string][]string{KeySSH: {}}, wantErr: true},
		{name: "empty ID", values: map[string][]string{KeySSH: {""}}, wantErr: true},
		{name: "custom ID", values: map[string][]string{KeySSH: {"git"}}, wantErr: true},
		{name: "path syntax", values: map[string][]string{KeySSH: {"default=/tmp/agent.sock"}}, wantErr: true},
		{name: "duplicate default", values: map[string][]string{KeySSH: {"default", "default"}}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSSHIDs(tt.values)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidSSHID) {
					t.Fatalf("parseSSHIDs() error = %v, want ErrInvalidSSHID", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSSHIDs() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseSSHIDs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSessionAttachablesWithoutSSHPreservesExistingProviders(t *testing.T) {
	t.Setenv(sshAuthSockEnv, "")
	fssyncProxy := &fssync.FSSyncProxy{}
	opts := &BOpts{
		FSSync:  fssyncProxy,
		Secrets: map[string][]byte{"registry-token": []byte("secret")},
	}

	attachables, err := sessionAttachables(opts)
	if err != nil {
		t.Fatalf("sessionAttachables() error = %v", err)
	}
	if len(attachables) != 2 {
		t.Fatalf("sessionAttachables() count = %d, want 2", len(attachables))
	}
	if attachables[0] != fssyncProxy {
		t.Fatal("sessionAttachables() did not preserve FSSync as the first provider")
	}

	services := registeredServices(t, attachables)
	assertService(t, services, fileSyncService, true)
	assertService(t, services, secretService, true)
	assertService(t, services, sshService, false)
}

func TestSessionAttachablesWithSSHRegistersAgentProvider(t *testing.T) {
	socketPath := unixSocket(t)
	t.Setenv(sshAuthSockEnv, socketPath)
	opts := &BOpts{
		FSSync:  &fssync.FSSyncProxy{},
		Secrets: map[string][]byte{},
		SSHIDs:  []string{"default"},
	}

	attachables, err := sessionAttachables(opts)
	if err != nil {
		t.Fatalf("sessionAttachables() error = %v", err)
	}
	if len(attachables) != 3 {
		t.Fatalf("sessionAttachables() count = %d, want 3", len(attachables))
	}

	services := registeredServices(t, attachables)
	assertService(t, services, fileSyncService, true)
	assertService(t, services, secretService, true)
	assertService(t, services, sshService, true)
}

func TestSessionAttachablesWithSSHRejectsMissingSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-private-agent.sock")
	t.Setenv(sshAuthSockEnv, path)
	_, err := sessionAttachables(&BOpts{
		FSSync: &fssync.FSSyncProxy{},
		SSHIDs: []string{"default"},
	})
	if !errors.Is(err, ErrSSHAgentSocketUnavailable) {
		t.Fatalf("sessionAttachables() error = %v, want ErrSSHAgentSocketUnavailable", err)
	}
	if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "missing-private-agent") {
		t.Fatalf("sessionAttachables() error leaked the private socket path: %v", err)
	}
}

func TestSessionAttachablesWithSSHRejectsUnsetSocket(t *testing.T) {
	t.Setenv(sshAuthSockEnv, "")
	_, err := sessionAttachables(&BOpts{
		FSSync: &fssync.FSSyncProxy{},
		SSHIDs: []string{"default"},
	})
	if !errors.Is(err, ErrSSHAgentSocketUnavailable) {
		t.Fatalf("sessionAttachables() error = %v, want ErrSSHAgentSocketUnavailable", err)
	}
}

func TestSessionAttachablesWithSSHRejectsRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-key")
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sshAuthSockEnv, path)

	_, err := sessionAttachables(&BOpts{
		FSSync: &fssync.FSSyncProxy{},
		SSHIDs: []string{"default"},
	})
	if !errors.Is(err, ErrSSHAgentSocketUnavailable) {
		t.Fatalf("sessionAttachables() error = %v, want ErrSSHAgentSocketUnavailable", err)
	}
	if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "private-key") {
		t.Fatalf("sessionAttachables() error leaked the rejected source path: %v", err)
	}
}

func TestSessionAttachablesWithSSHRevalidatesIDs(t *testing.T) {
	t.Setenv(sshAuthSockEnv, unixSocket(t))
	_, err := sessionAttachables(&BOpts{
		FSSync: &fssync.FSSyncProxy{},
		SSHIDs: []string{"custom"},
	})
	if !errors.Is(err, ErrInvalidSSHID) {
		t.Fatalf("sessionAttachables() error = %v, want ErrInvalidSSHID", err)
	}
}

func unixSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shim-ssh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	path := filepath.Join(dir, "agent.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = listener.Close()
	})
	return path
}

func registeredServices(t *testing.T, attachables []session.Attachable) map[string]grpc.ServiceInfo {
	t.Helper()
	server := grpc.NewServer()
	for _, attachable := range attachables {
		attachable.Register(server)
	}
	return server.GetServiceInfo()
}

func assertService(t *testing.T, services map[string]grpc.ServiceInfo, name string, want bool) {
	t.Helper()
	_, got := services[name]
	if got != want {
		t.Fatalf("service %q registered = %t, want %t", name, got, want)
	}
}
