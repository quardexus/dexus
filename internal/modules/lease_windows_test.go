// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

//go:build windows

package modules

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func localLeaseFixture(t *testing.T) (string, string, string) {
	t.Helper()
	base := t.TempDir()
	workDir := filepath.Join(base, "external-module", "work")
	require.NoError(t, os.MkdirAll(workDir, 0o700))
	return workDir,
		filepath.Join(base, "install-a", "multistor", "runtime", "dexus", "locks"),
		filepath.Join(base, "install-b", "multistor", "runtime", "dexus", "locks")
}

func TestConfiguredModuleLeaseUsesOnlyPortableRootAndCoordinatesDifferentRoots(t *testing.T) {
	workDir, firstRoot, secondRoot := localLeaseFixture(t)
	legacyDir := filepath.Join(filepath.Dir(workDir), ".dexus-locks")

	first, err := acquireModuleLease("shared-alias", workDir, firstRoot)
	require.NoError(t, err)
	require.NoDirExists(t, legacyDir)
	firstFiles, err := filepath.Glob(filepath.Join(firstRoot, "*.lock"))
	require.NoError(t, err)
	require.Len(t, firstFiles, 1)

	_, err = acquireModuleLease("shared-alias", workDir, secondRoot)
	require.ErrorIs(t, err, ErrModuleLeaseHeld)
	require.NoDirExists(t, legacyDir)

	// A failed composite acquisition must release the second portable file
	// lock and named mutex before returning.
	require.NoError(t, first.Close())
	second, err := acquireModuleLease("shared-alias", workDir, secondRoot)
	require.NoError(t, err)
	require.NoError(t, second.Close())
}

func TestConfiguredModuleLeasePrimaryNameIsAliasScopedAcrossMappedAndUNCPaths(t *testing.T) {
	mapped := buildModuleLeaseSpec(
		"shared-alias",
		`M:\Multidex\multistor\apps\shared-alias`,
		`M:\Multidex\multistor\runtime\dexus\locks`,
		`\\server\share\Multidex\multistor\apps\shared-alias`,
	)
	unc := buildModuleLeaseSpec(
		"shared-alias",
		`\\server\share\Multidex\multistor\apps\shared-alias`,
		`\\server\share\Multidex\multistor\runtime\dexus\locks`,
		`\\server\share\Multidex\multistor\apps\shared-alias`,
	)

	require.Equal(t, filepath.Base(mapped.primaryPath), filepath.Base(unc.primaryPath))
	require.NotEqual(t, filepath.Base(mapped.legacyPath), filepath.Base(unc.legacyPath))
	require.Equal(t, mapped.digest, unc.digest, "local mutex identity must use the canonical workdir")
	require.Equal(t, filepath.Clean(`M:\Multidex\multistor\runtime\dexus\locks`), filepath.Dir(mapped.primaryPath))
	require.Equal(t, filepath.Clean(`\\server\share\Multidex\multistor\runtime\dexus\locks`), filepath.Dir(unc.primaryPath))

	otherAlias := buildModuleLeaseSpec(
		"other-alias",
		`\\server\share\Multidex\multistor\apps\shared-alias`,
		`\\server\share\Multidex\multistor\runtime\dexus\locks`,
		`\\server\share\Multidex\multistor\apps\shared-alias`,
	)
	require.NotEqual(t, filepath.Base(unc.primaryPath), filepath.Base(otherAlias.primaryPath))
}

func TestConfiguredModuleLeaseCoordinatesAliasAcrossDifferentWorkDirs(t *testing.T) {
	base := t.TempDir()
	firstWorkDir := filepath.Join(base, "first", "work")
	secondWorkDir := filepath.Join(base, "second", "work")
	portableRoot := filepath.Join(base, "multistor", "runtime", "dexus", "locks")
	require.NoError(t, os.MkdirAll(firstWorkDir, 0o700))
	require.NoError(t, os.MkdirAll(secondWorkDir, 0o700))

	first, err := acquireModuleLease("shared-alias", firstWorkDir, portableRoot)
	require.NoError(t, err)
	_, err = acquireModuleLease("shared-alias", secondWorkDir, portableRoot)
	require.ErrorIs(t, err, ErrModuleLeaseHeld)
	require.NoDirExists(t, filepath.Join(filepath.Dir(firstWorkDir), ".dexus-locks"))
	require.NoDirExists(t, filepath.Join(filepath.Dir(secondWorkDir), ".dexus-locks"))

	require.NoError(t, first.Close())
	second, err := acquireModuleLease("shared-alias", secondWorkDir, portableRoot)
	require.NoError(t, err)
	require.NoError(t, second.Close())
}

func TestConfiguredModuleLeaseCoordinatesExistingLegacyLeaseWithoutCreatingIt(t *testing.T) {
	workDir, portableRoot, _ := localLeaseFixture(t)
	legacyDir := filepath.Join(filepath.Dir(workDir), ".dexus-locks")

	legacy, err := acquireModuleLease("legacy-alias", workDir, "")
	require.NoError(t, err)
	require.DirExists(t, legacyDir)

	_, err = acquireModuleLease("legacy-alias", workDir, portableRoot)
	require.ErrorIs(t, err, ErrModuleLeaseHeld)
	require.NoError(t, legacy.Close())

	portable, err := acquireModuleLease("legacy-alias", workDir, portableRoot)
	require.NoError(t, err)
	_, err = acquireModuleLease("legacy-alias", workDir, "")
	require.ErrorIs(t, err, ErrModuleLeaseHeld)
	require.NoError(t, portable.Close())
}

func TestConfiguredModuleLeasePathsAcceptMappedAndUNCViewsOfSameShare(t *testing.T) {
	resolver := func(path string, _ bool) (string, error) {
		normalized := strings.ReplaceAll(path, "/", `\`)
		if len(normalized) >= 2 && normalized[1] == ':' {
			switch strings.ToUpper(normalized[:2]) {
			case "M:":
				return `\\server\share` + normalized[2:], nil
			case "N:":
				return `\\server\other-share` + normalized[2:], nil
			}
		}
		return normalized, nil
	}

	mappedIdentity, err := resolveConfiguredModuleLeaseWorkIdentityWithResolver(
		`M:\Multidex\multistor\apps\remote-alias`,
		`\\SERVER\SHARE\Multidex\multistor\runtime\dexus\locks`,
		resolver,
	)
	require.NoError(t, err)
	uncIdentity, err := resolveConfiguredModuleLeaseWorkIdentityWithResolver(
		`\\server\share\Multidex\multistor\apps\remote-alias`,
		`M:\Multidex\multistor\runtime\dexus\locks`,
		resolver,
	)
	require.NoError(t, err)
	require.Equal(t, strings.ToLower(mappedIdentity), strings.ToLower(uncIdentity))
}

func TestConfiguredModuleLeasePathsRejectDifferentOrLocalLeaseRoot(t *testing.T) {
	resolver := func(path string, _ bool) (string, error) {
		normalized := strings.ReplaceAll(path, "/", `\`)
		if len(normalized) >= 2 && normalized[1] == ':' {
			switch strings.ToUpper(normalized[:2]) {
			case "M:":
				return `\\server\share` + normalized[2:], nil
			case "N:":
				return `\\server\other-share` + normalized[2:], nil
			}
		}
		return normalized, nil
	}

	for _, root := range []string{
		`N:\Multidex\multistor\runtime\dexus\locks`,
		`C:\Multidex\multistor\runtime\dexus\locks`,
	} {
		_, err := resolveConfiguredModuleLeaseWorkIdentityWithResolver(
			`M:\Multidex\multistor\apps\remote-alias`,
			root,
			resolver,
		)
		require.True(t, errors.Is(err, ErrModuleLeaseRootMismatch), "root %q returned %v", root, err)
		require.Contains(t, err.Error(), "same SMB share")
	}
}

func TestModuleLeaseNetworkShareNormalizesExtendedUNC(t *testing.T) {
	share, remote, err := moduleLeaseNetworkShare(`\\?\UNC\Server\Share\Multidex\module`)
	require.NoError(t, err)
	require.True(t, remote)
	require.Equal(t, `\\server\share`, share)
}

func TestCanonicalModuleLeaseDirectoryNormalizesMappedDriveWhenAvailable(t *testing.T) {
	workDir, err := os.Getwd()
	require.NoError(t, err)
	volume := filepath.VolumeName(workDir)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("test process is not running from a drive-letter path")
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	require.NoError(t, err)
	if windows.GetDriveType(root) != windows.DRIVE_REMOTE {
		t.Skip("test process drive is not mapped to a network share")
	}

	canonical, err := canonicalModuleLeaseDirectory(workDir, false)
	require.NoError(t, err)
	_, remote, err := moduleLeaseNetworkShare(canonical)
	require.NoError(t, err)
	require.True(t, remote, "mapped directory canonicalized to %q", canonical)
}
