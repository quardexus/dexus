// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// BlobStore stores large immutable payloads by SHA256.
type BlobStore struct {
	root string
}

func NewBlobStore(root string) (*BlobStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("blob store root is required")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	return &BlobStore{root: root}, nil
}

func (s *BlobStore) Root() string {
	return s.root
}

func (s *BlobStore) Put(r io.Reader) (BlobRef, error) {
	tmp, err := os.CreateTemp(s.root, "blob-*")
	if err != nil {
		return BlobRef{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return BlobRef{}, err
	}

	sum := hex.EncodeToString(h.Sum(nil))
	path := s.path(sum)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return BlobRef{}, err
	}
	if _, err := os.Stat(path); err != nil {
		if err := os.Rename(tmpPath, path); err != nil {
			return BlobRef{}, err
		}
	}
	return BlobRef{SHA256: sum, Size: n}, nil
}

func (s *BlobStore) Open(sha string) (*os.File, error) {
	if !validSHA256(sha) {
		return nil, fmt.Errorf("invalid sha256 %q", sha)
	}
	return os.Open(s.path(sha))
}

func (s *BlobStore) Has(sha string) bool {
	if !validSHA256(sha) {
		return false
	}
	_, err := os.Stat(s.path(sha))
	return err == nil
}

func (s *BlobStore) ServeBlob(w http.ResponseWriter, r *http.Request, sha string) {
	file, err := s.Open(sha)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	http.ServeContent(w, r, sha, fileModTime(file), file)
}

func (s *BlobStore) path(sha string) string {
	return filepath.Join(s.root, sha[:2], sha[2:])
}

func validSHA256(sha string) bool {
	if len(sha) != 64 {
		return false
	}
	_, err := hex.DecodeString(sha)
	return err == nil
}

func fileModTime(file *os.File) time.Time {
	info, err := file.Stat()
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}
