// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package config

import (
	"fmt"
	"github.com/quardexus/dexus/dockerclient"
	"path/filepath"
)

// RuntimePolicy is the supported structured process contract. Legacy modules
// omit it and retain their TCP readiness behavior. AppDir is host-resolved.
type RuntimePolicy struct {
	ReadinessKind      string                   `json:"readiness_kind" yaml:"readiness_kind"`
	ReadinessPath      string                   `json:"readiness_path,omitempty" yaml:"readiness_path,omitempty"`
	ReadinessTimeoutMS int64                    `json:"readiness_timeout_ms" yaml:"readiness_timeout_ms"`
	EnvRefs            map[string]string        `json:"env_refs,omitempty" yaml:"env_refs,omitempty"`
	AppDir             string                   `json:"app_dir" yaml:"app_dir"`
	Container          *dockerclient.ModuleSpec `json:"container,omitempty" yaml:"container,omitempty"`
}

func (p *RuntimePolicy) Validate() error {
	if p == nil {
		return nil
	}
	if p.ReadinessKind != "process" && p.ReadinessKind != "http" || p.ReadinessKind == "http" && p.ReadinessPath != "/health" || p.ReadinessKind == "process" && p.ReadinessPath != "" || p.ReadinessTimeoutMS < 1 || p.ReadinessTimeoutMS > 600000 || !filepath.IsAbs(p.AppDir) {
		return fmt.Errorf("unsupported structured runtime policy")
	}
	if len(p.EnvRefs) > 64 {
		return fmt.Errorf("too many environment references")
	}
	if p.Container != nil {
		if err := p.Container.Validate(); err != nil {
			return err
		}
		if p.Container.DataPath != "" && p.Container.DataIdentity == "" {
			return fmt.Errorf("container data volume has no protected module origin identity")
		}
		if p.ReadinessKind != "http" || len(p.EnvRefs) > 0 {
			return fmt.Errorf("unsupported container readiness/environment policy")
		}
	}
	for key, ref := range p.EnvRefs {
		if !environmentKeyPattern.MatchString(key) || key == "PORT" && ref != "host.port" || ref != "host.port" && ref != "host.app_dir" && ref != "host.app_name" {
			return fmt.Errorf("unsupported host environment reference")
		}
	}
	return nil
}

func CloneRuntimePolicy(p *RuntimePolicy) *RuntimePolicy {
	if p == nil {
		return nil
	}
	copy := *p
	copy.EnvRefs = cloneStringMap(p.EnvRefs)
	copy.Container = dockerclient.CloneModuleSpec(p.Container)
	return &copy
}
