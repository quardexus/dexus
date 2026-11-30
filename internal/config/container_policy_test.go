// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/quardexus/dexus/dockerclient"
)

// QBX-03/04: staging has no origin yet, but a persisted runtime policy must
// bind retained data to protected host lineage before any daemon operation.
func TestContainerRuntimePolicyRequiresDataOrigin(t *testing.T) {
	root := t.TempDir()
	spec := &dockerclient.ModuleSpec{
		Environment: dockerclient.Environment{Executable: filepath.Join(root, "docker.exe"), SHA256: strings.Repeat("a", 64), Endpoint: "npipe:////./pipe/test", DaemonID: "fixture", OS: "linux", Arch: "amd64", Status: "ready"},
		ArchivePath: filepath.Join(root, "image.tar"), ArchiveSHA256: strings.Repeat("b", 64), ImageID: "sha256:" + strings.Repeat("c", 64), Target: "docker-linux-amd64", Port: 8080, DataPath: "/data", Args: []string{},
	}
	if err := spec.Validate(); err != nil {
		t.Fatal("staging candidate must allow not-yet-created origin", err)
	}
	p := &RuntimePolicy{ReadinessKind: "http", ReadinessPath: "/health", ReadinessTimeoutMS: 30000, AppDir: root, Container: spec}
	if err := p.Validate(); err == nil {
		t.Fatal("runtime accepted unbound volume")
	}
	spec.DataIdentity = strings.Repeat("a", 32)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	spec.DataIdentity = "package supplied path/alias"
	if err := p.Validate(); err == nil {
		t.Fatal("invalid identity accepted")
	}
	spec.DataIdentity = ""
	spec.DataPath = ""
	if err := p.Validate(); err != nil {
		t.Fatal("stateless module unnecessarily requires retained-data origin", err)
	}
}
