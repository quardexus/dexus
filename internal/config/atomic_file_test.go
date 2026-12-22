// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAtomicWriteFileReplacesCompleteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	if err := os.WriteFile(path, []byte("old-complete-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []byte("new-complete-value\n")
	if err := atomicWriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("atomic replacement = %q, want %q", got, want)
	}
	temps, err := filepath.Glob(filepath.Join(dir, ".dexus.yml.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("temporary files remained after replacement: %v", temps)
	}
}

func TestAtomicWriteFilePreservesExistingModeAndRejectsLinks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(path, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := info.Mode().Perm(), before.Mode().Perm(); got != want {
		t.Fatalf("replacement mode = %o, want preserved %o", got, want)
	}

	target := filepath.Join(dir, "target.yml")
	link := filepath.Join(dir, "link.yml")
	if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := atomicWriteFile(link, []byte("replacement"), 0o600); err == nil {
		t.Fatal("symlink persistence target unexpectedly accepted")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "target" {
		t.Fatalf("symlink referent mutated: %q", got)
	}
}

func TestAtomicWriteFileReplaceFailurePreservesOldBytesAndCleansTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	if err := os.WriteFile(path, []byte("old-complete"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalReplace := replaceFileForAtomicWrite
	replaceFileForAtomicWrite = func(string, string) error { return errors.New("injected replace failure") }
	defer func() { replaceFileForAtomicWrite = originalReplace }()
	if err := atomicWriteFile(path, []byte("new-complete"), 0o600); err == nil {
		t.Fatal("atomic write unexpectedly succeeded")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old-complete" {
		t.Fatalf("replace failure changed target: %q", got)
	}
	temps, err := filepath.Glob(filepath.Join(dir, ".dexus.yml.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("replace failure leaked temporary files: %v", temps)
	}
}

func TestAtomicWriteFileStatFailureCleansTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	if err := os.WriteFile(path, []byte("old-complete"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalStat := atomicWriteStat
	atomicWriteStat = func(*os.File) (os.FileInfo, error) {
		return nil, errors.New("injected temporary stat failure")
	}
	defer func() { atomicWriteStat = originalStat }()

	err := atomicWriteFile(path, []byte("new-complete"), 0o600)
	if err == nil || !strings.Contains(err.Error(), "injected temporary stat failure") {
		t.Fatalf("temporary stat failure error = %v", err)
	}
	temps, globErr := filepath.Glob(filepath.Join(dir, ".dexus.yml.tmp-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(temps) != 0 {
		t.Fatalf("temporary stat failure leaked files: %v", temps)
	}
}

func TestAtomicWriteFileRejectsHardLinkedTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	alias := filepath.Join(dir, "alias.yml")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := atomicWriteFile(path, []byte("new"), 0o600); err == nil {
		t.Fatal("hard-linked target unexpectedly accepted")
	}
	for _, name := range []string{path, alias} {
		got, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "old" {
			t.Fatalf("hard-link rejection mutated %s: %q", name, got)
		}
	}
}

func TestAtomicWriteFileRequiresExistingRealParent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "dexus.yml")
	if err := atomicWriteFile(path, []byte("config"), 0o600); err == nil {
		t.Fatal("missing persistence parent unexpectedly created")
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("atomic writer changed missing parent: %v", err)
	}
}

func TestSecretAtomicWriteReportsCleanupFailureAndTruncatesTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.secrets.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalReplace := replaceFileForAtomicWrite
	originalRemove := atomicWriteRemove
	replaceFileForAtomicWrite = func(string, string) error { return errors.New("injected replace failure") }
	atomicWriteRemove = func(string) error { return errors.New("injected cleanup failure") }
	defer func() {
		replaceFileForAtomicWrite = originalReplace
		atomicWriteRemove = originalRemove
		temps, _ := filepath.Glob(filepath.Join(dir, ".dexus.secrets.json.tmp-*"))
		for _, temp := range temps {
			_ = os.Remove(temp)
		}
	}()

	err := atomicWriteFileWithOptions(path, []byte("highly-sensitive"), 0o600, atomicWriteOptions{Secret: true})
	if err == nil || !strings.Contains(err.Error(), "remove atomic-write temporary file") {
		t.Fatalf("cleanup failure error = %v", err)
	}
	temps, globErr := filepath.Glob(filepath.Join(dir, ".dexus.secrets.json.tmp-*"))
	if globErr != nil || len(temps) != 1 {
		t.Fatalf("secret temporary lookup = %v, %v", temps, globErr)
	}
	info, statErr := os.Stat(temps[0])
	if statErr != nil {
		t.Fatal(statErr)
	}
	if info.Size() != 0 {
		t.Fatalf("secret temporary size = %d, want 0", info.Size())
	}
}

func TestCommittedDirectorySyncErrorKeepsMemoryAlignedAndIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	originalSync := syncDirectoryAfterReplace
	syncDirectoryAfterReplace = func(string) error { return errors.New("injected directory sync failure") }
	defer func() { syncDirectoryAfterReplace = originalSync }()

	err = cfg.AddModule(Module{Name: "committed", Command: "committed.exe"})
	if err == nil || !writeWasCommitted(err) {
		t.Fatalf("AddModule error = %v, want committed durability error", err)
	}
	if got := cfg.SnapshotModules(); len(got) != 1 || got[0].Name != "committed" {
		t.Fatalf("memory rolled back after a committed replacement: %#v", got)
	}

	syncDirectoryAfterReplace = originalSync
	reloaded, err := LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.SnapshotModules(); len(got) != 1 || got[0].Name != "committed" {
		t.Fatalf("replacement on disk differs from retained memory: %#v", got)
	}
}

func TestConfigMutatorsRollBackWhenAtomicReplaceFails(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "dexus.yml")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	newConfig := func() *Config {
		return &Config{
			Server:         ServerConfig{Host: "127.0.0.1", Port: 33787},
			Modules:        []Module{{Name: "existing", Command: "existing.exe", Autostart: false, Parameters: map[string]interface{}{"kept": true}}},
			LaunchProfiles: map[string]LaunchProfile{},
			sourcePath:     path,
			secretsPath:    filepath.Join(root, "dexus.secrets.json"),
			moduleSecrets:  map[string]map[string]string{},
		}
	}

	t.Run("add", func(t *testing.T) {
		cfg := newConfig()
		if err := cfg.AddModule(Module{Name: "new", Command: "new.exe"}); err == nil {
			t.Fatal("AddModule unexpectedly succeeded")
		}
		if got := cfg.SnapshotModules(); len(got) != 1 || got[0].Name != "existing" {
			t.Fatalf("failed add mutated memory: %#v", got)
		}
	})

	t.Run("parameters", func(t *testing.T) {
		cfg := newConfig()
		if err := cfg.UpdateModuleParameters("existing", map[string]interface{}{"changed": true}); err == nil {
			t.Fatal("UpdateModuleParameters unexpectedly succeeded")
		}
		got := cfg.SnapshotModules()[0].Parameters
		if len(got) != 1 || got["kept"] != true {
			t.Fatalf("failed parameter update mutated memory: %#v", got)
		}
	})

	t.Run("autostart", func(t *testing.T) {
		cfg := newConfig()
		if err := cfg.UpdateModuleAutostart("existing", true); err == nil {
			t.Fatal("UpdateModuleAutostart unexpectedly succeeded")
		}
		if cfg.SnapshotModules()[0].Autostart {
			t.Fatal("failed autostart update mutated memory")
		}
	})

	t.Run("remove", func(t *testing.T) {
		cfg := newConfig()
		if err := cfg.SetSessionArgs("existing", []string{"--once"}); err != nil {
			t.Fatal(err)
		}
		if err := cfg.RemoveModule("existing"); err == nil {
			t.Fatal("RemoveModule unexpectedly succeeded")
		}
		if resolved, ok := cfg.ResolveModule("existing"); !ok || len(resolved.Args) != 1 {
			t.Fatalf("failed removal changed the module: %#v", resolved)
		}
	})
}

// The secrets were not written, and putting the old configuration back fails as well.
func TestFailedSecretCompensationKeepsMemoryAsTheFiles(t *testing.T) {
	for _, operation := range []string{"update", "remove"} {
		for _, restored := range []bool{false, true} { // true: written, but its durability is not confirmed
			t.Run(fmt.Sprintf("%s/restored=%t", operation, restored), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "dexus.yml")
				cfg, err := LoadFromFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"before", "app", "after"} {
					if err := cfg.AddModule(Module{Name: name, Command: "old.exe"}); err != nil {
						t.Fatal(err)
					}
				}
				oldSecret, newSecret := "old-secret", "new-secret"
				if err := cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{
					Command: "old.exe", Args: []string{"--old"}, SecretEnv: map[string]*string{"TOKEN": &oldSecret},
				}); err != nil {
					t.Fatal(err)
				}

				originalReplace, originalSync := replaceFileForAtomicWrite, syncDirectoryAfterReplace
				restore := func() { replaceFileForAtomicWrite, syncDirectoryAfterReplace = originalReplace, originalSync }
				defer restore()
				writes := 0
				replaceFileForAtomicWrite = func(source, target string) error {
					writes++
					if writes == 2 || writes == 3 && !restored {
						return errors.New("injected persistence failure")
					}
					return originalReplace(source, target)
				}
				syncDirectoryAfterReplace = func(directory string) error {
					if writes == 3 {
						return errors.New("injected directory sync failure")
					}
					return originalSync(directory)
				}
				want := "restore config after app secrets failure"
				if restored {
					want = "restore config durability after app secrets failure"
				}
				if operation == "update" {
					err = cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{
						Command: "new.exe", Args: []string{"--new"}, SecretEnv: map[string]*string{"TOKEN": &newSecret},
					})
				} else {
					err = cfg.RemoveModule("app")
				}
				if err == nil || !strings.Contains(err.Error(), want) || writes != 3 {
					t.Fatalf("compensation error after %d writes = %v", writes, err)
				}

				restore()
				reloaded, err := LoadFromFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, config := range []*Config{cfg, reloaded} {
					var names []string
					for _, module := range config.SnapshotModules() {
						names = append(names, module.Name)
					}
					app, exists := config.ResolveModule("app")
					switch {
					case operation == "remove" && !restored:
						if exists || len(names) != 2 {
							t.Fatalf("the files have no app, memory: %v", names)
						}
					case fmt.Sprint(names) != "[before app after]":
						t.Fatalf("modules = %v", names)
					default:
						command, args := "old.exe", "[--old]"
						if !restored {
							command, args = "new.exe", "[--new]"
						}
						if app.Module.Command != command || fmt.Sprint(app.Args) != args || app.Env["TOKEN"] != oldSecret {
							t.Fatalf("app = %#v, want command %q with %s and the old secret", app, command, args)
						}
					}
				}
			})
		}
	}
}

func TestConfigAndSecretCommitMatrixRemainsReloadConsistent(t *testing.T) {
	newConfig := func(t *testing.T) (*Config, string, string) {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "dexus.yml")
		cfg, err := LoadFromFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.AddModule(Module{Name: "app", Command: "old.exe"}); err != nil {
			t.Fatal(err)
		}
		oldSecret := "old-secret"
		if err := cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{
			Command: "old.exe", SecretEnv: map[string]*string{"TOKEN": &oldSecret},
		}); err != nil {
			t.Fatal(err)
		}
		return cfg, path, oldSecret
	}

	for _, operation := range []string{"update", "remove"} {
		for _, configCommitted := range []bool{false, true} {
			for _, secretCommitted := range []bool{false, true} {
				name := fmt.Sprintf("%s/config_committed=%t/secret_committed=%t", operation, configCommitted, secretCommitted)
				t.Run(name, func(t *testing.T) {
					cfg, path, oldSecret := newConfig(t)
					originalSync := syncDirectoryAfterReplace
					originalReplace := replaceFileForAtomicWrite
					syncCalls := 0
					syncDirectoryAfterReplace = func(string) error {
						syncCalls++
						if (syncCalls == 1 && configCommitted) || (syncCalls == 2 && secretCommitted) {
							return errors.New("injected committed sync failure")
						}
						return nil
					}
					replaceCalls := 0
					replaceFileForAtomicWrite = func(source, target string) error {
						replaceCalls++
						if replaceCalls == 2 && !secretCommitted {
							return errors.New("injected secret precommit failure")
						}
						return originalReplace(source, target)
					}
					defer func() {
						syncDirectoryAfterReplace = originalSync
						replaceFileForAtomicWrite = originalReplace
					}()

					var err error
					switch operation {
					case "update":
						newSecret := "new-secret"
						err = cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{
							Command: "new.exe", SecretEnv: map[string]*string{"TOKEN": &newSecret},
						})
					case "remove":
						err = cfg.RemoveModule("app")
					}
					if err == nil {
						t.Fatal("injected persistence failure unexpectedly succeeded")
					}
					if got, want := writeWasCommitted(err), configCommitted || secretCommitted; got != want {
						t.Fatalf("committed classification = %t, want %t: %v", got, want, err)
					}

					syncDirectoryAfterReplace = originalSync
					replaceFileForAtomicWrite = originalReplace
					reloaded, reloadErr := LoadFromFile(path)
					if reloadErr != nil {
						t.Fatal(reloadErr)
					}
					memory, memoryOK := cfg.ResolveModule("app")
					disk, diskOK := reloaded.ResolveModule("app")
					if memoryOK != diskOK || memory.Module.Command != disk.Module.Command || memory.Env["TOKEN"] != disk.Env["TOKEN"] {
						t.Fatalf("memory %#v/%t differs from reload %#v/%t", memory, memoryOK, disk, diskOK)
					}
					newAuthority := configCommitted || secretCommitted
					if operation == "update" {
						wantCommand, wantSecret := "old.exe", oldSecret
						if newAuthority {
							wantCommand = "new.exe"
							if secretCommitted {
								wantSecret = "new-secret"
							}
						}
						if memory.Module.Command != wantCommand || memory.Env["TOKEN"] != wantSecret {
							t.Fatalf("update authority = %#v, want command=%q secret=%q", memory, wantCommand, wantSecret)
						}
					} else if memoryOK == newAuthority {
						t.Fatalf("remove presence = %t, want %t", memoryOK, !newAuthority)
					}
				})
			}
		}
	}
}
