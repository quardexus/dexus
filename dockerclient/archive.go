// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"context"
	"io"
	"path"
	"strings"
)

// MaxImageArchiveBytes bounds a module image archive that Dexus snapshots
// before docker load.
const MaxImageArchiveBytes int64 = 8 << 30

// ArchiveVerifier checks a module image archive snapshot before Dexus loads it
// into the daemon. Dexus has no package format of its own: the embedding host
// that produced or installed the archive supplies the verifier (for example,
// "exactly one untagged docker-save image whose config digest is imageID and
// whose platform is target"). The reader yields the exact bytes that docker
// load will receive; they already match the spec's ArchiveSHA256.
type ArchiveVerifier func(ctx context.Context, archive io.Reader, imageID, target string) error

// SetArchiveVerifier installs the host's image archive check. A client without
// a verifier refuses to start module containers.
func (c *Client) SetArchiveVerifier(verifier ArchiveVerifier) {
	c.archiveVerifier = verifier
}

// ValidContainerDataPath reports whether value is an acceptable module data
// mount path inside a container of target ("docker-<os>-<arch>"). An empty
// value means the module has no data volume.
func ValidContainerDataPath(target, value string) bool {
	if value == "" {
		return true
	}
	if len(value) > 256 || strings.ContainsAny(value, "\x00\r\n,\";") {
		return false
	}
	if targetOS(target) == "windows" {
		if len(value) < 4 || strings.ToUpper(value[:3]) != "C:/" || strings.Contains(value, "\\") {
			return false
		}
		value = value[2:]
	}
	return strings.HasPrefix(value, "/") && value != "/" && path.Clean(value) == value && !strings.Contains(value, ":")
}

func targetOS(target string) string {
	return strings.SplitN(strings.TrimPrefix(target, "docker-"), "-", 2)[0]
}
