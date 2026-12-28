// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Environment struct {
	Executable string `json:"executable"`
	SHA256     string `json:"sha256"`
	Context    string `json:"context"`
	ConfigDir  string `json:"config_dir,omitempty"`
	Endpoint   string `json:"endpoint"`
	DaemonID   string `json:"daemon_id"`
	Version    string `json:"version"`
	APIVersion string `json:"api_version"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	OSVersion  string `json:"os_version,omitempty"`
	Status     string `json:"status"`
	ReasonCode string `json:"reason_code,omitempty"`
	Message    string `json:"message,omitempty"`
}

func (e Environment) Target() string { return "docker-" + e.OS + "-" + e.Arch }

type Result struct{ Stdout, Stderr []byte }
type Image struct {
	ID          string            `json:"Id"`
	OS          string            `json:"Os"`
	Arch        string            `json:"Architecture"`
	OSVersion   string            `json:"OsVersion"`
	Labels      map[string]string `json:"-"`
	RepoDigests []string          `json:"RepoDigests"`
	Config      struct {
		Labels  map[string]string          `json:"Labels"`
		Volumes map[string]json.RawMessage `json:"Volumes"`
	} `json:"Config"`
	RootFS struct{ Layers []string } `json:"RootFS"`
}
type Failure struct {
	Code, Message string
	Unknown       bool
}

func (e *Failure) Error() string { return e.Code + ": " + e.Message }

type Client struct {
	Environment     Environment
	run             func(context.Context, string, []string) (Result, error)
	stream          func(context.Context, string, []string, io.Writer) error
	archiveVerifier ArchiveVerifier
}

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var dataIdentityPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`)
var ImageIDPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func localEndpoint(value string) bool {
	if strings.HasPrefix(value, "unix://") {
		return filepath.IsAbs(strings.TrimPrefix(value, "unix://")) && !strings.ContainsAny(value, "\x00\r\n")
	}
	return strings.HasPrefix(value, "npipe:////./pipe/") && len(value) > len("npipe:////./pipe/") && !strings.ContainsAny(value, "\x00\r\n")
}
func ValidateEnvironment(e Environment) error {
	if e.Status != "ready" || e.ConfigDir != "" && !filepath.IsAbs(e.ConfigDir) || !filepath.IsAbs(e.Executable) || !digestPattern.MatchString(e.SHA256) || e.DaemonID == "" || !localEndpoint(e.Endpoint) || (e.OS != "linux" && e.OS != "windows") || (e.Arch != "amd64" && e.Arch != "arm64") {
		return &Failure{Code: "docker_environment_unavailable", Message: "A verified local Docker daemon and exact target are required."}
	}
	return nil
}
func New(e Environment) (*Client, error) {
	if err := ValidateEnvironment(e); err != nil {
		return nil, err
	}
	return &Client{Environment: e, run: runCLI, stream: streamCLI}, nil
}

func executableHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512<<20 {
		return "", errors.New("invalid Docker executable")
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 2<<20 {
		//lint:ignore ST1005 starts with the proper noun Docker
		return 0, errors.New("Docker output exceeds bound")
	}
	return b.Buffer.Write(p)
}
func runCLI(ctx context.Context, exe string, args []string) (Result, error) {
	return runCLIEnvironment(ctx, exe, args, false)
}

// streamCLI runs one command and hands its output on while it comes.
func streamCLI(ctx context.Context, exe string, args []string, w io.Writer) error {
	cmd := cliCommand(exe, args, false)
	cmd.Stdout, cmd.Stderr = w, w
	return runOwnedCommand(ctx, cmd)
}

func cliCommand(exe string, args []string, discovery bool) *exec.Cmd {
	cmd := exec.Command(exe, args...)
	configureCommand(cmd)
	cmd.WaitDelay = 2 * time.Second
	for _, v := range os.Environ() {
		if discovery || !strings.HasPrefix(strings.ToUpper(v), "DOCKER_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	return cmd
}

// environmentOnly marks variables for the CLI alone: on Linux everybody can read
// the arguments of a process, but not its environment.
type environmentOnly struct{}

func runCLIEnvironment(ctx context.Context, exe string, args []string, discovery bool) (Result, error) {
	cmd := cliCommand(exe, args, discovery)
	if extra, ok := ctx.Value(environmentOnly{}).([]string); ok {
		cmd.Env = append(cmd.Env, extra...)
	}
	out, stderr := &boundedBuffer{}, &boundedBuffer{}
	cmd.Stdout, cmd.Stderr = out, stderr
	err := runOwnedCommand(ctx, cmd)
	return Result{append([]byte(nil), out.Bytes()...), append([]byte(nil), stderr.Bytes()...)}, err
}

// CLI plugins are owned child processes; their termination is independent
// from the daemon-side outcome, which the operation journal must reconcile.
func runOwnedCommand(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	stop, release, err := guardCommand(cmd.Process)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		stopErr := stop()
		_ = cmd.Wait()
		return errors.Join(err, stopErr)
	}
	if err := resumeCommand(cmd.Process); err != nil {
		_ = stop()
		_ = cmd.Wait()
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return errors.Join(err, stop())
	case <-ctx.Done():
		stopErr := stop()
		if stopErr != nil {
			_ = cmd.Process.Kill()
		}
		waitErr := <-done
		return errors.Join(ctx.Err(), stopErr, waitErr)
	}
}
func Probe(ctx context.Context, executable string) (Environment, error) {
	e := Environment{Executable: executable, Status: "unavailable"}
	real, err := canonicalExecutable(executable)
	if err != nil {
		return e, err
	}
	e.Executable = real
	e.SHA256, err = executableHash(real)
	if err != nil {
		return e, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	e.ConfigDir = os.Getenv("DOCKER_CONFIG")
	if e.ConfigDir != "" && !filepath.IsAbs(e.ConfigDir) {
		//lint:ignore ST1005 starts with the proper noun Docker
		return e, errors.New("Docker config must be absolute")
	}
	r, err := runCLIEnvironment(probeCtx, real, []string{"context", "show"}, true)
	if err != nil {
		return e, &Failure{Code: "docker_cli_unavailable", Message: "Docker CLI did not return its selected context."}
	}
	e.Context = strings.TrimSpace(string(r.Stdout))
	if e.Context == "" || len(e.Context) > 256 || strings.ContainsAny(e.Context, "\r\n\x00") {
		return e, errors.New("invalid Docker context")
	}
	r, err = runCLIEnvironment(probeCtx, real, []string{"context", "inspect", e.Context}, true)
	if err != nil {
		return e, err
	}
	var contexts []struct {
		Endpoints map[string]struct{ Host string }
	}
	if err = json.Unmarshal(r.Stdout, &contexts); err != nil || len(contexts) != 1 {
		return e, errors.New("invalid Docker context response")
	}
	e.Endpoint = contexts[0].Endpoints["docker"].Host
	if os.Getenv("DOCKER_CONTEXT") == "" && os.Getenv("DOCKER_HOST") != "" {
		e.Endpoint = os.Getenv("DOCKER_HOST")
	}
	if !localEndpoint(e.Endpoint) {
		e.ReasonCode = "docker_remote_unsupported"
		e.Message = "Remote Docker endpoints are not supported."
		return e, &Failure{Code: e.ReasonCode, Message: e.Message}
	}
	r, err = runCLI(probeCtx, real, e.argv("info", "--format", "{{json .}}"))
	if err != nil {
		e.ReasonCode = "docker_daemon_unavailable"
		return e, &Failure{Code: e.ReasonCode, Message: "The selected Docker daemon is unavailable; Dexus does not start it."}
	}
	var info struct{ ID, OSType, Architecture, ServerVersion, OSVersion string }
	if err = json.Unmarshal(r.Stdout, &info); err != nil {
		return e, err
	}
	e.DaemonID, e.OS, e.Arch, e.Version, e.OSVersion = info.ID, info.OSType, normalizeArch(info.Architecture), info.ServerVersion, info.OSVersion
	r, err = runCLI(probeCtx, real, e.argv("version", "--format", "{{.Server.APIVersion}}"))
	if err != nil {
		return e, err
	}
	e.APIVersion = strings.TrimSpace(string(r.Stdout))
	e.Status = "ready"
	if err = ValidateEnvironment(e); err != nil {
		e.Status = "unavailable"
		return e, err
	}
	e.Status = "ready"
	return e, nil
}
func (e Environment) argv(args ...string) []string {
	prefix := []string{}
	if e.ConfigDir != "" {
		prefix = append(prefix, "--config", e.ConfigDir)
	}
	prefix = append(prefix, "--host", e.Endpoint)
	return append(prefix, args...)
}
func normalizeArch(a string) string {
	switch a {
	case "x86_64", "x64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return a
}
func Verify(ctx context.Context, e Environment) error {
	c, err := New(e)
	if err != nil {
		return err
	}
	return c.verify(ctx)
}
func (c *Client) verify(ctx context.Context) error {
	if err := ValidateEnvironment(c.Environment); err != nil {
		return err
	}
	digest, err := executableHash(c.Environment.Executable)
	if err != nil || digest != c.Environment.SHA256 {
		return &Failure{Code: "docker_executable_changed", Message: "Docker executable changed; discover it again."}
	}
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := c.run(check, c.Environment.Executable, c.Environment.argv("info", "--format", "{{json .}}"))
	if err != nil {
		return &Failure{Code: "docker_daemon_unavailable", Message: "Docker daemon is unavailable."}
	}
	var info struct{ ID, OSType, Architecture, OSVersion, ServerVersion string }
	if err = json.Unmarshal(r.Stdout, &info); err != nil {
		return err
	}
	if info.ID != c.Environment.DaemonID || info.OSType != c.Environment.OS || normalizeArch(info.Architecture) != c.Environment.Arch || info.OSVersion != c.Environment.OSVersion || c.Environment.Version != "" && info.ServerVersion != c.Environment.Version {
		return &Failure{Code: "docker_daemon_changed", Message: "Docker daemon identity or target changed; discover and select it again."}
	}
	return nil
}
func allowedCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "build" {
		return true
	}
	if len(args) < 2 {
		return false
	}
	allowed := map[string]string{"image": " inspect save load pull rm ls ", "container": " create start stop rm inspect logs wait ls ", "volume": " create inspect ls "}
	return strings.Contains(allowed[args[0]], " "+args[1]+" ")
}
func (c *Client) Run(ctx context.Context, args ...string) (Result, error) {
	if !allowedCommand(args) {
		//lint:ignore ST1005 starts with the proper noun Docker
		return Result{}, errors.New("Docker command is outside module lifecycle scope")
	}
	if err := c.verify(ctx); err != nil {
		return Result{}, err
	}
	result, err := c.run(ctx, c.Environment.Executable, c.Environment.argv(args...))
	if err != nil {
		return result, &Failure{Code: "docker_operation_failed", Message: fmt.Sprintf("Docker %s failed: %v: %s", args[0], err, strings.TrimSpace(string(result.Stderr))), Unknown: args[0] == "build" || args[1] != "inspect" && args[1] != "ls" && args[1] != "logs"}
	}
	return result, nil
}

// read asks about one container by its own ID, which no other daemon has, so
// the daemon is not identified again each time.
func (c *Client) read(ctx context.Context, args ...string) (Result, error) {
	return c.run(ctx, c.Environment.Executable, c.Environment.argv(args...))
}
func (c *Client) InspectImage(ctx context.Context, id string) (Image, error) {
	if !ImageIDPattern.MatchString(id) {
		return Image{}, errors.New("immutable Docker image ID required")
	}
	image, err := c.inspectImage(ctx, id)
	if err == nil && image.ID != id {
		err = errors.New("image inspect identity mismatch")
	}
	if err != nil {
		return Image{}, err
	}
	return image, nil
}

func (c *Client) inspectImage(ctx context.Context, name string) (Image, error) {
	r, err := c.Run(ctx, "image", "inspect", name)
	if err != nil {
		return Image{}, err
	}
	var images []Image
	if err = json.Unmarshal(r.Stdout, &images); err != nil || len(images) != 1 || !ImageIDPattern.MatchString(images[0].ID) {
		return Image{}, errors.New("invalid image inspection")
	}
	images[0].Arch = normalizeArch(images[0].Arch)
	images[0].Labels = images[0].Config.Labels
	return images[0], nil
}
func (c *Client) SaveImage(ctx context.Context, id, path string) error {
	if !ImageIDPattern.MatchString(id) || !filepath.IsAbs(path) {
		return errors.New("immutable image ID and absolute archive path required")
	}
	_, err := c.Run(ctx, "image", "save", "--output", path, id)
	return err
}
