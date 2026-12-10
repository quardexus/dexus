// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ModuleSpec struct {
	Environment   Environment `json:"environment" yaml:"environment"`
	ArchivePath   string      `json:"archive_path" yaml:"archive_path"`
	ArchiveSHA256 string      `json:"archive_sha256" yaml:"archive_sha256"`
	ImageID       string      `json:"image_id" yaml:"image_id"`
	Target        string      `json:"target" yaml:"target"`
	Port          int         `json:"port" yaml:"port"`
	DataPath      string      `json:"data_path,omitempty" yaml:"data_path,omitempty"`
	DataIdentity  string      `json:"data_identity,omitempty" yaml:"data_identity,omitempty"`
	Args          []string    `json:"args" yaml:"args"`
	GraceMS       int64       `json:"grace_ms" yaml:"grace_ms"`
	MemoryBytes   int64       `json:"memory_bytes,omitempty" yaml:"memory_bytes,omitempty"`
	Processes     int         `json:"processes,omitempty" yaml:"processes,omitempty"`
}

func (s ModuleSpec) Validate() error {
	if err := ValidateEnvironment(s.Environment); err != nil {
		return err
	}
	if !filepath.IsAbs(s.ArchivePath) || !digestPattern.MatchString(s.ArchiveSHA256) || !ImageIDPattern.MatchString(s.ImageID) || s.Target != s.Environment.Target() || s.Port < 1 || s.Port > 65535 || !ValidContainerDataPath(s.Target, s.DataPath) || len(s.Args) > 255 || s.GraceMS < 0 || s.GraceMS > 60000 || s.MemoryBytes < 0 || s.Processes < 0 || s.Processes > 1024 {
		return errors.New("invalid module container contract")
	}
	if s.Environment.OS == "windows" && s.Processes != 0 {
		//lint:ignore ST1005 starts with the proper noun Windows
		return errors.New("Windows daemon does not implement Linux pids limit")
	}
	if s.DataIdentity != "" && !dataIdentityPattern.MatchString(s.DataIdentity) {
		return errors.New("invalid host module data identity")
	}
	for _, a := range s.Args {
		if len(a) > 8192 || strings.ContainsAny(a, "\x00\r\n") {
			return errors.New("invalid module container argument")
		}
	}
	return nil
}
func CloneModuleSpec(s *ModuleSpec) *ModuleSpec {
	if s == nil {
		return nil
	}
	c := *s
	c.Args = append([]string{}, s.Args...)
	return &c
}

const ownerLabel = "com.multidex.owner"
const moduleLabel = "com.multidex.module"
const instanceLabel = "com.multidex.instance"
const dataIdentityLabel = "com.multidex.data-identity"

type moduleRecord struct {
	Schema                                                                                                               int `json:"schema"`
	Owner, Module, Name, Instance, ContainerID, ImageID, ArchiveSHA256, Volume, Status, DaemonID, Endpoint, DataIdentity string
	Port                                                                                                                 int
}
type ModuleHandle struct {
	mu      moduleOperationLock
	client  *Client
	record  moduleRecord
	path    string
	graceMS int64
}

const (
	// ModuleCleanupTimeout includes the maximum configured 60-second grace plus
	// bounded daemon inspection/removal. The host additionally waits for a
	// canceled in-flight CLI's process-tree/pipe drain before this cleanup.
	ModuleCleanupTimeout = 75 * time.Second
	ModuleStopTimeout    = ModuleCleanupTimeout + 5*time.Second
)

type moduleOperationLock struct {
	once  sync.Once
	ready chan struct{}
}

func (m *moduleOperationLock) Lock(ctx context.Context) error {
	m.once.Do(func() { m.ready = make(chan struct{}, 1); m.ready <- struct{}{} })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.ready:
		if err := ctx.Err(); err != nil {
			m.Unlock()
			return err
		}
		return nil
	}
}
func (m *moduleOperationLock) Unlock() { m.ready <- struct{}{} }

type ContainerState struct {
	ID     string `json:"Id"`
	Image  string
	Config struct{ Labels map[string]string }
	State  struct {
		Running  bool
		Status   string
		ExitCode int
	}
}

func shortHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:16])
}

func writeRecord(path string, r moduleRecord) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".docker-state-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return replaceJournal(tmp, path)
}
func readRecord(path string) (moduleRecord, error) {
	var r moduleRecord
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 32769))
	if err != nil || len(b) > 32768 {
		return r, errors.New("invalid container receipt size")
	}
	if err = json.Unmarshal(b, &r); err != nil || r.Schema != 1 {
		return r, errors.New("invalid container receipt")
	}
	return r, nil
}
func (h *ModuleHandle) save(status string) error {
	h.record.Status = status
	return writeRecord(h.path, h.record)
}
func (h *ModuleHandle) find(ctx context.Context) (*ContainerState, error) {
	r, err := h.client.Run(ctx, "container", "ls", "--all", "--no-trunc", "--filter", "name=^/"+h.record.Name+"$", "--format", "{{.ID}}")
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(string(r.Stdout))
	if id == "" {
		return nil, nil
	}
	if strings.ContainsAny(id, "\r\n") || !digestPattern.MatchString(id) {
		return nil, errors.New("ambiguous container name")
	}
	r, err = h.client.Run(ctx, "container", "inspect", id)
	if err != nil {
		return nil, err
	}
	var states []ContainerState
	if err = json.Unmarshal(r.Stdout, &states); err != nil || len(states) != 1 {
		return nil, errors.New("invalid container inspection")
	}
	s := states[0]
	if s.ID != id || s.Config.Labels[ownerLabel] != h.record.Owner || s.Config.Labels[moduleLabel] != h.record.Module || s.Config.Labels[instanceLabel] != h.record.Instance || s.Image != h.record.ImageID {
		return nil, &Failure{Code: "container_ownership_mismatch", Message: "Container identity differs from the module receipt; it was not touched."}
	}
	return &s, nil
}

// StartModule requires the caller's per-module cross-process mutation lease.
// The durable receipt is written before each daemon mutation. No image pull,
// daemon startup, context switching or user container operation occurs here.
func (c *Client) StartModule(ctx context.Context, s ModuleSpec, module, scope, journalRoot string, hostPort int, initToken string, hostEnvironment ...map[string]string) (*ModuleHandle, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if c.archiveVerifier == nil {
		return nil, &Failure{Code: "container_archive_verifier_missing", Message: "The embedding host has not installed a module image archive verifier."}
	}
	if s.DataPath != "" && s.DataIdentity == "" {
		return nil, errors.New("container data volume requires a host module origin identity")
	}
	if s.Environment != c.Environment || module == "" || len(module) > 128 || !filepath.IsAbs(journalRoot) || scope == "" || hostPort < 1 || hostPort > 65535 {
		return nil, errors.New("invalid module container ownership scope")
	}
	identity := shortHash(scope + "\x00" + module)
	path := filepath.Join(journalRoot, "docker-"+identity+".json")
	h := &ModuleHandle{client: c, path: path, graceMS: s.GraceMS}
	old, err := readRecord(path)
	if err == nil {
		if old.Owner != shortHash(scope) || old.Module != module || old.DaemonID != c.Environment.DaemonID || old.Endpoint != c.Environment.Endpoint {
			return nil, errors.New("previous container receipt belongs to another daemon/scope")
		}
		h.record = old
		if err = h.Stop(context.WithoutCancel(ctx)); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	var token [16]byte
	if _, err = rand.Read(token[:]); err != nil {
		return nil, err
	}
	h.record = moduleRecord{Schema: 1, Owner: shortHash(scope), Module: module, Name: "mdx-" + identity, Instance: hex.EncodeToString(token[:]), ImageID: s.ImageID, ArchiveSHA256: s.ArchiveSHA256, Port: hostPort, DaemonID: c.Environment.DaemonID, Endpoint: c.Environment.Endpoint, DataIdentity: s.DataIdentity}
	if s.DataPath != "" {
		h.record.Volume = "mdx-data-" + shortHash(scope+"\x00"+module+"\x00"+s.DataIdentity)
	}
	if err = h.save("preparing"); err != nil {
		return nil, err
	}
	if err = c.loadModuleImage(ctx, s, filepath.Dir(path)); err != nil {
		_ = h.save("unknown")
		return h, err
	}
	if h.record.Volume != "" {
		if err = h.ensureVolume(ctx); err != nil {
			_ = h.save("unknown")
			return h, err
		}
	}
	args := []string{"container", "create", "--name", h.record.Name, "--label", ownerLabel + "=" + h.record.Owner, "--label", moduleLabel + "=" + module, "--label", instanceLabel + "=" + h.record.Instance, "--publish", "127.0.0.1:" + strconv.Itoa(hostPort) + ":" + strconv.Itoa(s.Port) + "/tcp", "--env", "PORT=" + strconv.Itoa(s.Port), "--env", "DEXUS_INIT_TOKEN=" + initToken}
	if len(hostEnvironment) > 0 {
		for _, key := range []string{"MULTIDEX_APP_NAME", "MULTIDEX_APP_TOKEN", "MULTIDEX_BUS_TOKEN"} {
			value := hostEnvironment[0][key]
			if value != "" {
				if len(value) > 8192 || strings.ContainsAny(value, "\x00\r\n") {
					return h, errors.New("invalid scoped host credential")
				}
				args = append(args, "--env", key+"="+value)
			}
		}
	}
	if s.DataPath != "" {
		args = append(args, "--mount", "type=volume,src="+h.record.Volume+",dst="+s.DataPath)
	}
	if s.MemoryBytes > 0 {
		args = append(args, "--memory", strconv.FormatInt(s.MemoryBytes, 10))
	}
	if s.Processes > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(s.Processes))
	}
	args = append(args, s.ImageID)
	args = append(args, s.Args...)
	if err = h.save("creating"); err != nil {
		return h, err
	}
	_, createErr := c.Run(ctx, args...)
	// Always reconcile by our fixed name and exact ownership token, including
	// a lost create response. Cancellation never proves daemon-side cleanup.
	reconcile, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	state, inspectErr := h.find(reconcile)
	if inspectErr != nil {
		_ = h.save("unknown")
		return h, inspectErr
	}
	if state == nil {
		_ = h.save("absent")
		if createErr != nil {
			return h, createErr
		}
		//lint:ignore ST1005 starts with the proper noun Docker
		return h, errors.New("Docker create returned without its container")
	}
	h.record.ContainerID = state.ID
	if err = h.save("created"); err != nil {
		return h, err
	}
	if ctx.Err() != nil {
		_ = h.Stop(reconcile)
		return h, ctx.Err()
	}
	if err = h.save("starting"); err != nil {
		return h, err
	}
	_, startErr := c.Run(ctx, "container", "start", state.ID)
	state, inspectErr = h.find(reconcile)
	if inspectErr != nil {
		_ = h.save("unknown")
		return h, inspectErr
	}
	if state == nil || !state.State.Running {
		_ = h.save("stopped")
		if startErr != nil {
			return h, startErr
		}
		return h, errors.New("module container did not start")
	}
	if err = h.save("running"); err != nil {
		return h, err
	}
	return h, nil
}
func (c *Client) loadModuleImage(ctx context.Context, s ModuleSpec, privateRoot string) error {
	f, err := os.Open(s.ArchivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = os.MkdirAll(privateRoot, 0700); err != nil {
		return err
	}
	snapshot, err := os.CreateTemp(privateRoot, ".image-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(snapshot.Name())
	defer snapshot.Close()
	hash := sha256.New()
	written, err := copyImageContext(ctx, io.MultiWriter(hash, snapshot), io.LimitReader(f, MaxImageArchiveBytes+1))
	if err != nil {
		return err
	}
	if written > MaxImageArchiveBytes {
		return errors.New("module image archive exceeds size bound")
	}
	if hex.EncodeToString(hash.Sum(nil)) != s.ArchiveSHA256 {
		return errors.New("module image archive digest changed")
	}
	if _, err = snapshot.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err = c.archiveVerifier(ctx, snapshot, s.ImageID, s.Target); err != nil {
		return err
	}
	if image, err := c.InspectImage(ctx, s.ImageID); err == nil && image.OS == s.Environment.OS && image.Arch == s.Environment.Arch {
		return validateImageVolumes(image, s.DataPath)
	}
	if err = snapshot.Close(); err != nil {
		return err
	}
	if _, err = c.Run(ctx, "image", "load", "--input", snapshot.Name()); err != nil {
		return err
	}
	image, err := c.InspectImage(ctx, s.ImageID)
	if err != nil {
		return err
	}
	if image.OS != s.Environment.OS || image.Arch != s.Environment.Arch {
		return errors.New("loaded image target differs")
	}
	return validateImageVolumes(image, s.DataPath)
}

func validateImageVolumes(image Image, dataPath string) error {
	for path := range image.Config.Volumes {
		if dataPath == "" || path != dataPath {
			return &Failure{Code: "container_volume_unsupported", Message: "Image declares a volume outside its module-owned data path."}
		}
	}
	return nil
}

func copyImageContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	var total int64
	buffer := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, readErr := src.Read(buffer)
		if n > 0 {
			written, err := dst.Write(buffer[:n])
			total += int64(written)
			if err != nil {
				return total, err
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
	}
}
func (h *ModuleHandle) ensureVolume(ctx context.Context) error {
	r, err := h.client.Run(ctx, "volume", "ls", "--filter", "name=^"+h.record.Volume+"$", "--format", "{{.Name}}")
	if err != nil {
		return err
	}
	name := strings.TrimSpace(string(r.Stdout))
	if name == "" {
		if _, err = h.client.Run(ctx, "volume", "create", "--label", ownerLabel+"="+h.record.Owner, "--label", moduleLabel+"="+h.record.Module, "--label", dataIdentityLabel+"="+h.record.DataIdentity, h.record.Volume); err != nil {
			return err
		}
	} else if name != h.record.Volume {
		return errors.New("ambiguous module volume")
	}
	r, err = h.client.Run(ctx, "volume", "inspect", h.record.Volume)
	if err != nil {
		return err
	}
	var volumes []struct {
		Name   string
		Labels map[string]string
	}
	if err = json.Unmarshal(r.Stdout, &volumes); err != nil || len(volumes) != 1 || volumes[0].Name != h.record.Volume || volumes[0].Labels[ownerLabel] != h.record.Owner || volumes[0].Labels[moduleLabel] != h.record.Module || volumes[0].Labels[dataIdentityLabel] != h.record.DataIdentity {
		return errors.New("module data volume ownership differs")
	}
	return nil
}
func (h *ModuleHandle) Stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ModuleCleanupTimeout)
	defer cancel()
	if err := h.mu.Lock(ctx); err != nil {
		return err
	}
	defer h.mu.Unlock()
	state, err := h.find(ctx)
	if err != nil {
		_ = h.save("unknown")
		return err
	}
	if state == nil {
		return h.save("absent")
	}
	if err = h.save("stopping"); err != nil {
		return err
	}
	if state.State.Running {
		_, stopErr := h.client.Run(ctx, "container", "stop", "--time", strconv.FormatInt((h.graceMS+999)/1000, 10), state.ID)
		state, err = h.find(ctx)
		if err != nil {
			return err
		}
		if state != nil && state.State.Running {
			_ = h.save("unknown")
			return fmt.Errorf("module container remains running: %w", stopErr)
		}
	}
	if state != nil {
		_, removeErr := h.client.Run(ctx, "container", "rm", state.ID)
		state, err = h.find(ctx)
		if err != nil {
			return err
		}
		if state != nil {
			_ = h.save("unknown")
			return fmt.Errorf("module container remains after removal: %w", removeErr)
		}
	}
	return h.save("absent") // named volume intentionally retained
}
func (h *ModuleHandle) State(ctx context.Context) (*ContainerState, error) {
	if err := h.mu.Lock(ctx); err != nil {
		return nil, err
	}
	defer h.mu.Unlock()
	return h.find(ctx)
}
func (h *ModuleHandle) Logs(ctx context.Context) ([]byte, error) {
	if err := h.mu.Lock(ctx); err != nil {
		return nil, err
	}
	defer h.mu.Unlock()
	state, err := h.find(ctx)
	if err != nil || state == nil {
		return nil, err
	}
	r, err := h.client.Run(ctx, "container", "logs", "--timestamps", "--tail", "200", state.ID)
	return append(r.Stdout, r.Stderr...), err
}
