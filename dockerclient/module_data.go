// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const containerDataScanEntries = 256

// ModuleDataPending reads the exact module receipt under the engine's lease
// scope, then a bounded same-directory history if its exact name is absent.
// Any owned receipt conservatively means data may remain: a later
// stateless launch can overwrite Volume without deleting an older volume.
// Neither a missing Docker CLI nor switching back to native execution proves
// that historical data was removed. This function never contacts the daemon.
func ModuleDataPending(module, scope string) (bool, error) {
	if module == "" || len(module) > 128 || !filepath.IsAbs(scope) {
		return false, errors.New("invalid container data ownership scope")
	}
	scope = filepath.Clean(scope)
	journalRoot := filepath.Join(scope, "containers")
	for _, dir := range []string{scope, journalRoot} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, containerDataUnknown("Container receipt directory could not be verified.")
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false, containerDataUnknown("Container receipt directory is not a real directory.")
		}
	}
	identity := shortHash(scope + "\x00" + module)
	path := filepath.Join(journalRoot, "docker-"+identity+".json")
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return scanHistoricalModuleData(module, journalRoot)
	}
	if err != nil {
		return false, err
	}
	record, err := readContainerDataReceipt(path, before)
	if err != nil {
		return false, err
	}
	if record.Owner != shortHash(scope) || record.Module != module || record.Name != "mdx-"+identity {
		return false, errors.New("container receipt belongs to another module or scope")
	}
	return true, nil
}

func readContainerDataReceipt(path string, before os.FileInfo) (moduleRecord, error) {
	var record moduleRecord
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 || before.Size() < 1 || before.Size() > 32768 {
		return record, errors.New("container receipt is not a bounded regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return record, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != before.Size() {
		return record, errors.New("container receipt changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 32769))
	if err != nil || len(raw) > 32768 {
		return record, errors.New("invalid container receipt size")
	}
	after, err := os.Lstat(path)
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return record, errors.New("container receipt changed while reading")
	}
	if err := uniqueContainerReceiptKeys(raw); err != nil {
		return record, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil || record.Schema != 1 {
		return record, errors.New("invalid container receipt")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return record, errors.New("invalid trailing container receipt data")
	}
	owner, ownerErr := hex.DecodeString(record.Owner)
	instance, instanceErr := hex.DecodeString(record.Instance)
	if ownerErr != nil || len(owner) != 16 || instanceErr != nil || len(instance) != 16 || record.Module == "" || len(record.Module) > 128 || record.Name == "" || !ImageIDPattern.MatchString(record.ImageID) || !digestPattern.MatchString(record.ArchiveSHA256) || record.DaemonID == "" || record.Endpoint == "" || record.Status == "" {
		return record, errors.New("incomplete container receipt")
	}
	return record, nil
}

func uniqueContainerReceiptKeys(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("invalid container receipt object")
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[strings.ToLower(key)] {
			return errors.New("duplicate or invalid container receipt field")
		}
		seen[strings.ToLower(key)] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return errors.New("invalid container receipt field")
		}
	}
	if _, err := decoder.Token(); err != nil {
		return errors.New("invalid container receipt object")
	}
	return nil
}

func containerDataUnknown(message string) error {
	return &Failure{Code: "container_data_status_unknown", Message: message}
}

// Changing a mapped-drive/UNC spelling or relocating a private host tree can
// change the lexical scope hash without deleting the old named volume. Do not
// adopt that receipt as owned; report uncertainty rather than claiming absence.
func scanHistoricalModuleData(module, journalRoot string) (bool, error) {
	before, err := os.Lstat(journalRoot)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return false, containerDataUnknown("Container journal directory could not be verified.")
	}
	dir, err := os.Open(journalRoot)
	if err != nil {
		return false, containerDataUnknown("Container journal directory could not be read.")
	}
	defer dir.Close()
	opened, err := dir.Stat()
	if err != nil || !opened.IsDir() || !os.SameFile(before, opened) {
		return false, containerDataUnknown("Container journal directory changed while opening.")
	}
	entries, err := dir.ReadDir(containerDataScanEntries + 1)
	if err != nil && err != io.EOF || len(entries) > containerDataScanEntries {
		return false, containerDataUnknown("Container journal history exceeds the bounded inspection limit or could not be read.")
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "docker-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(journalRoot, name)
		info, err := os.Lstat(path)
		if err != nil {
			return false, containerDataUnknown("Container journal history changed while reading.")
		}
		record, err := readContainerDataReceipt(path, info)
		if err != nil || record.Name != "mdx-"+strings.TrimSuffix(strings.TrimPrefix(name, "docker-"), ".json") {
			return false, containerDataUnknown("Container journal history contains an unsafe or invalid receipt.")
		}
		if record.Module == module {
			return false, containerDataUnknown("Historical container data uses another ownership scope; absence of retained data cannot be confirmed.")
		}
	}
	after, err := os.Lstat(journalRoot)
	if err != nil || !after.IsDir() || !os.SameFile(opened, after) || !after.ModTime().Equal(opened.ModTime()) {
		return false, containerDataUnknown("Container journal directory changed during inspection.")
	}
	return false, nil
}
