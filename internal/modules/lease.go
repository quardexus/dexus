// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/quardexus/dexus/internal/config"
)

// ErrModuleLeaseHeld means another Dexus instance owns this alias in the same
// configured lease root, or owns the same legacy alias and work tree.
// Embedders use it to reject an uninstall without unregistering files that may
// still be executing.
var ErrModuleLeaseHeld = errors.New("module is running in another Dexus instance")

// ErrModuleLeaseRootMismatch means a configured lease directory cannot act as
// shared coordination authority for the module work tree. In particular, a
// module on an SMB share must keep its configured lease directory on that same
// share so every machine opens the same primary lock file.
var ErrModuleLeaseRootMismatch = errors.New("configured module lease directory cannot safely coordinate module work directory")

type moduleLeaseSpec struct {
	primaryPath string
	legacyPath  string
	digest      string
	configured  bool
}

// Structured launches may run below the installed package root. Lease files
// must stay outside the whole tree that installation renames, and every CWD
// in one package must coordinate on that same package identity. Legacy module
// configurations have no AppDir contract and retain their WorkDir identity.
func moduleLeaseDirectory(module config.Module) (string, error) {
	if module.RuntimePolicy == nil {
		return module.WorkDir, nil
	}
	if !filepath.IsAbs(module.RuntimePolicy.AppDir) {
		return "", fmt.Errorf("structured module lease requires an absolute package root")
	}
	return module.RuntimePolicy.AppDir, nil
}

// acquireLease keeps the lock of a module beside its folder or in the configured
// one. Where this program may not write, it lies beside the configuration.
func (m *Manager) acquireLease(name, workDir string) (io.Closer, error) {
	lease, err := acquireModuleLease(name, workDir, m.config.Server.ModuleLeaseDir)
	if own := m.config.Folder(); m.config.Server.ModuleLeaseDir == "" && own != "" && errors.Is(err, os.ErrPermission) {
		return acquireModuleLease(name, workDir, filepath.Join(own, ".dexus-locks"))
	}
	return lease, err
}

func resolveModuleLeaseSpec(name, workDir, configuredRoot string) (moduleLeaseSpec, error) {
	if strings.TrimSpace(workDir) == "" {
		return moduleLeaseSpec{}, nil
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return moduleLeaseSpec{}, fmt.Errorf("resolve module work directory: %w", err)
	}
	resolved, err := resolveModuleLeaseDirectory(abs)
	if err != nil {
		return moduleLeaseSpec{}, fmt.Errorf("resolve module work directory links: %w", err)
	}
	configured := strings.TrimSpace(configuredRoot) != ""
	lockDir := ""
	localWorkIdentity := resolved
	if configured {
		lockDir, err = filepath.Abs(configuredRoot)
		if err != nil {
			return moduleLeaseSpec{}, fmt.Errorf("resolve module lease directory: %w", err)
		}
		lockDir = filepath.Clean(lockDir)
		localWorkIdentity, err = resolveConfiguredModuleLeaseWorkIdentity(resolved, lockDir)
		if err != nil {
			return moduleLeaseSpec{}, err
		}
	}
	return buildModuleLeaseSpec(name, resolved, lockDir, localWorkIdentity), nil
}

// resolveModuleLeaseDirectory is filepath.EvalSymlinks that also works for a missing folder.
func resolveModuleLeaseDirectory(path string) (string, error) {
	missing := ""
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// A link to a missing folder stands for that folder, not for itself.
		if target, linkErr := os.Readlink(path); linkErr == nil {
			if !filepath.IsAbs(target) {
				parent, err := filepath.EvalSymlinks(filepath.Dir(path))
				if err != nil {
					return "", err
				}
				target = filepath.Join(parent, target)
			}
			path = target
			continue
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		missing = filepath.Join(filepath.Base(path), missing)
		path = parent
	}
}

func buildModuleLeaseSpec(name, resolvedWorkDir, configuredRoot, localWorkIdentity string) moduleLeaseSpec {
	legacyDigest := moduleLeaseDigest(filepath.Clean(resolvedWorkDir) + "\x00" + name)
	legacyFileName := moduleLeaseFileName(legacyDigest)
	legacyPath := filepath.Join(filepath.Dir(resolvedWorkDir), ".dexus-locks", legacyFileName)
	configured := strings.TrimSpace(configuredRoot) != ""
	primaryPath := legacyPath
	mutexDigest := legacyDigest
	if configured {
		// The primary filename deliberately excludes the workdir. A portable
		// host tree can be opened as a mapped drive on one machine and as a
		// UNC path on another; both must still contend on the same SMB byte-range
		// lock. The configured root scopes the alias to this portable tree.
		primaryDigest := moduleLeaseDigest("configured-alias-v1\x00" + name)
		primaryPath = filepath.Join(filepath.Clean(configuredRoot), moduleLeaseFileName(primaryDigest))
		mutexDigest = moduleLeaseDigest(filepath.Clean(localWorkIdentity) + "\x00" + name)
	}
	return moduleLeaseSpec{
		primaryPath: primaryPath,
		legacyPath:  legacyPath,
		digest:      fmt.Sprintf("%x", mutexDigest[:]),
		configured:  configured,
	}
}

func moduleLeaseDigest(identity string) [sha256.Size]byte {
	if runtime.GOOS == "windows" {
		identity = strings.ToLower(identity)
	}
	return sha256.Sum256([]byte(identity))
}

func moduleLeaseFileName(digest [sha256.Size]byte) string {
	return fmt.Sprintf("%x.lock", digest[:16])
}

// compositeModuleLease releases every component in reverse acquisition order.
// sync.Once makes Close safe when shutdown paths converge concurrently.
type compositeModuleLease struct {
	closers  []io.Closer
	once     sync.Once
	closeErr error
}

func (l *compositeModuleLease) add(closer io.Closer) {
	if closer != nil {
		l.closers = append(l.closers, closer)
	}
}

func (l *compositeModuleLease) Close() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		for i := len(l.closers) - 1; i >= 0; i-- {
			l.closeErr = errors.Join(l.closeErr, l.closers[i].Close())
		}
		l.closers = nil
	})
	return l.closeErr
}

func rollbackModuleLease(lease *compositeModuleLease, acquireErr error) (io.Closer, error) {
	return nil, errors.Join(acquireErr, lease.Close())
}

func closeModuleLease(instance *ModuleInstance) error {
	if instance == nil || instance.lease == nil {
		return nil
	}
	err := instance.lease.Close()
	instance.lease = nil
	return err
}
