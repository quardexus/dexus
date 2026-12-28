// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dataReceiptFixture(t *testing.T, scope, module string) (string, moduleRecord) {
	t.Helper()
	identity := shortHash(scope + "\x00" + module)
	return filepath.Join(scope, "containers", "docker-"+identity+".json"), moduleRecord{
		Schema: 1, Owner: shortHash(scope), Module: module, Name: "mdx-" + identity,
		Instance: strings.Repeat("a", 32), ImageID: "sha256:" + strings.Repeat("b", 64),
		ArchiveSHA256: strings.Repeat("c", 64), DaemonID: "offline-daemon", Endpoint: "unix:///not-running.sock", Status: "absent",
	}
}

func TestModuleDataPendingRetainsCurrentAndHistoricalReceipts(t *testing.T) {
	for _, volume := range []string{"mdx-data-retained", ""} {
		t.Run("volume="+volume, func(t *testing.T) {
			scope := t.TempDir()
			path, record := dataReceiptFixture(t, scope, "demo")
			record.Volume = volume
			if err := writeRecord(path, record); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if pending, err := ModuleDataPending("demo", scope); err != nil || !pending {
				t.Fatalf("historical/current receipt not retained: pending=%v err=%v", pending, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Fatal("read-only inspection changed receipt")
			}
			if pending, err := ModuleDataPending("other", scope); err != nil || pending {
				t.Fatalf("another module's receipt matched: pending=%v err=%v", pending, err)
			}
		})
	}
}

func TestModuleDataPendingAbsentDoesNotCreateFiles(t *testing.T) {
	root := t.TempDir()
	for _, scope := range []string{root, filepath.Join(root, "missing")} {
		if pending, err := ModuleDataPending("demo", scope); err != nil || pending {
			t.Fatalf("absent receipt = %v %v", pending, err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("inspection created files: %v %v", entries, err)
	}
	if err := os.Mkdir(filepath.Join(root, "containers"), 0700); err != nil {
		t.Fatal(err)
	}
	if pending, err := ModuleDataPending("demo", root); err != nil || pending {
		t.Fatalf("empty native history = %v %v", pending, err)
	}
}

func TestModuleDataPendingRefusesHistoricalLexicalScopeAliases(t *testing.T) {
	for _, oldScope := range []string{`D:\portable\module-leases`, `\\server\share\portable\module-leases`, `/previous/location/module-leases`} {
		t.Run(oldScope, func(t *testing.T) {
			scope := t.TempDir()
			_, record := dataReceiptFixture(t, oldScope, "demo")
			// Both lexical ownership roots leave their receipt in this same
			// private physical directory after alias changes or relocation.
			path := filepath.Join(scope, "containers", "docker-"+shortHash(oldScope+"\x00demo")+".json")
			if err := writeRecord(path, record); err != nil {
				t.Fatal(err)
			}
			pending, err := ModuleDataPending("demo", scope)
			var failure *Failure
			if pending || !errors.As(err, &failure) || failure.Code != "container_data_status_unknown" {
				t.Fatalf("foreign lexical scope was adopted or ignored: pending=%v err=%v", pending, err)
			}
		})
	}
}

func TestModuleDataPendingHistoricalScanIsBoundedAndConservative(t *testing.T) {
	for _, kind := range []string{"unrelated", "cap", "corrupt", "unsafe_directory", "duplicate_module"} {
		t.Run(kind, func(t *testing.T) {
			scope := t.TempDir()
			path, record := dataReceiptFixture(t, scope, "other")
			if err := writeRecord(path, record); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "cap":
				for i := 0; i < containerDataScanEntries; i++ {
					if err := os.WriteFile(filepath.Join(filepath.Dir(path), fmt.Sprintf("entry-%d", i)), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "corrupt":
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "unsafe_directory":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "duplicate_module":
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				raw = []byte(strings.Replace(string(raw), `"Module":"other"`, `"module":"demo","Module":"other"`, 1))
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := ModuleDataPending("demo", scope)
			if kind == "unrelated" {
				if pending || err != nil {
					t.Fatalf("healthy unrelated module blocked native deletion: %v %v", pending, err)
				}
			} else {
				var failure *Failure
				if pending || !errors.As(err, &failure) || failure.Code != "container_data_status_unknown" {
					t.Fatalf("uncertain history was ignored: %v %v", pending, err)
				}
			}
		})
	}
}

func TestModuleDataPendingRejectsUnknownOrUnsafeReceipts(t *testing.T) {
	cases := append([]string{"foreign_owner", "foreign_module", "foreign_name", "corrupt", "oversized", "incomplete", "unknown_schema", "trailing", "directory"}, receiptLinkCases()...)
	for _, kind := range cases {
		t.Run(kind, func(t *testing.T) {
			scope := t.TempDir()
			path, record := dataReceiptFixture(t, scope, "demo")
			switch kind {
			case "foreign_owner":
				record.Owner = "other"
			case "foreign_module":
				record.Module = "other"
			case "foreign_name":
				record.Name = "other"
			case "incomplete":
				record.DaemonID = ""
			case "unknown_schema":
				record.Schema = 2
			}
			if err := writeRecord(path, record); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "corrupt", "oversized", "trailing":
				data := []byte("{")
				if kind == "oversized" {
					data = []byte(strings.Repeat("x", 32769))
				} else if kind == "trailing" {
					var err error
					data, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					data = append(data, []byte("{}")...)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink_file":
				target := filepath.Join(scope, "foreign.json")
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err := makeReceiptTestLink(target, path); err != nil {
					t.Fatal(err)
				}
			case "symlink_directory", "junction_directory":
				target := filepath.Join(scope, "foreign")
				if err := os.Rename(filepath.Dir(path), target); err != nil {
					t.Fatal(err)
				}
				if err := makeReceiptTestLink(target, filepath.Dir(path)); err != nil {
					t.Fatal(err)
				}
			}
			if pending, err := ModuleDataPending("demo", scope); err == nil || pending {
				t.Fatalf("unsafe/unknown receipt accepted: pending=%v err=%v", pending, err)
			}
			if !strings.HasPrefix(kind, "foreign_") {
				pending, err := ModuleDataPending("different-alias", scope)
				var failure *Failure
				if pending || !errors.As(err, &failure) || failure.Code != "container_data_status_unknown" {
					t.Fatalf("fallback ignored unsafe receipt: pending=%v err=%v", pending, err)
				}
			}
		})
	}
}
