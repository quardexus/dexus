// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package modules manages the lifecycle of child module processes: spawning,
// port allocation, log capture, shutdown and POST /_dexus/init delivery.
package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quardexus/dexus/dockerclient"
	"github.com/quardexus/dexus/internal/authtoken"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/consoleout"
)

// ModuleStatus represents the runtime status of a module.
type ModuleStatus string

var initPause = 300 * time.Millisecond // between two attempts to hand over the parameters

const (
	StatusStopped  ModuleStatus = "stopped"
	StatusStarting ModuleStatus = "starting"
	StatusRunning  ModuleStatus = "running"
	StatusStopping ModuleStatus = "stopping"
	StatusError    ModuleStatus = "error"

	maxLogLines       = 1000
	moduleStopTimeout = 5 * time.Second
	// For a child that keeps an ended module's output open; shorter than moduleStopTimeout.
	moduleOutputTimeout = 2 * time.Second
	maxLogLine          = 64 << 10

	// Fallback bounds for the engine's internal port range, matching the config
	// defaults. They apply when a Config reaches the manager without a usable
	// range (a literal built by an embedder, or a dexus.yml with no
	// internal_port_range).
	defaultInternalStart = 34000
	defaultInternalEnd   = 34999

	// initTokenEnv carries a fresh per-start secret to the module process, and
	// initTokenHeader presents it back on POST /_dexus/init. The pair is the
	// whole contract: a module that finds the variable must refuse an init
	// request whose header does not match it, and a module started without the
	// variable (by hand, no engine) must not serve the channel at all. Both
	// names are literals in the receiving modules, including modules built
	// outside this repository, so they cannot be renamed on one side only.
	initTokenEnv    = "DEXUS_INIT_TOKEN"
	initTokenHeader = "X-Dexus-Init-Token"
)

// ErrShuttingDown refuses a module start once Shutdown has begun.
var ErrShuttingDown = errors.New("module engine is shutting down")

type moduleProcessGuard interface {
	terminateAndWait(time.Duration) error
	close() error
}

// ModuleInstance holds runtime information about a module process.
type ModuleInstance struct {
	Name       string
	Status     ModuleStatus
	Port       int
	PID        int
	Command    string
	WorkDir    string
	Process    *os.Process
	StartTime  time.Time
	LastError  string
	Parameters map[string]interface{}
	LogLines   []string

	// CommandArgs holds the raw argv elements when the command was given as a
	// YAML sequence, so paths containing spaces survive without word-splitting.
	CommandArgs   []string
	RuntimePolicy *config.RuntimePolicy
	LaunchArgs    []string
	Environment   map[string]string
	// HostEnvironment is process-scoped and never copied into configuration
	// or snapshots. The embedding host owns these values.
	HostEnvironment map[string]string
	Generation      uint64
	// launchValidator is supplied by an embedding host and runs immediately
	// before the native process is created. It is process-scoped and never
	// appears in configuration or snapshots.
	launchValidator func(module string) error
	// archiveVerifier is the embedding host's image archive check for
	// container modules, captured at start like launchValidator.
	archiveVerifier dockerclient.ArchiveVerifier
	// InitToken authenticates POST /_dexus/init for this start only. Kept out
	// of ModuleSnapshot so it never reaches the HTTP API, the TUI or a log line.
	InitToken string

	logMu               sync.Mutex
	ctx                 context.Context
	cancel              context.CancelFunc
	done                chan struct{}
	guard               moduleProcessGuard
	lease               io.Closer
	readinessFailed     bool
	portReleased        bool
	containerHandle     *dockerclient.ModuleHandle
	containerCleanupErr error
}

// ModuleSnapshot is a mutex-free, copyable view of a ModuleInstance's runtime
// state. It is built under the manager's locks so callers can read it safely
// without touching the live (lock-protected) instance.
type ModuleSnapshot struct {
	Name       string
	Status     ModuleStatus
	Port       int
	PID        int
	Command    string
	WorkDir    string
	StartTime  time.Time
	LastError  string
	Parameters map[string]interface{}
	LogLines   []string
}

// snapshot builds a ModuleSnapshot from an instance. Scalar fields must be read
// under m.mu by the caller; LogLines are copied here under the instance's
// logMu to avoid racing with appendLog.
func (mi *ModuleInstance) snapshot() ModuleSnapshot {
	snap := ModuleSnapshot{
		Name:       mi.Name,
		Status:     mi.Status,
		Port:       mi.Port,
		PID:        mi.PID,
		Command:    mi.Command,
		WorkDir:    mi.WorkDir,
		StartTime:  mi.StartTime,
		LastError:  mi.LastError,
		Parameters: mi.Parameters,
	}
	mi.logMu.Lock()
	if len(mi.LogLines) > 0 {
		snap.LogLines = make([]string, len(mi.LogLines))
		copy(snap.LogLines, mi.LogLines)
	}
	mi.logMu.Unlock()
	return snap
}

// appendLog adds a timestamped line to the module's log buffer.
func (mi *ModuleInstance) appendLog(line, prefix string) {
	mi.logMu.Lock()
	defer mi.logMu.Unlock()
	ts := time.Now().Format("15:04:05")
	entry := ts + " " + line
	if prefix != "" {
		entry = ts + " [" + prefix + "] " + line
	}
	mi.LogLines = append(mi.LogLines, entry)
	if len(mi.LogLines) > maxLogLines {
		mi.LogLines = mi.LogLines[len(mi.LogLines)-maxLogLines:]
	}
}

// lineWriter captures output line-by-line into a module's log buffer.
// When passthru is non-nil, bytes are also forwarded there.
type lineWriter struct {
	instance *ModuleInstance
	manager  *Manager
	prefix   string
	passthru io.Writer
	buf      []byte
	cut      bool // buf continues a line whose beginning is logged
}

func (lw *lineWriter) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		n := bytes.IndexByte(rest, '\n')
		ended := n >= 0
		if !ended {
			n = len(rest)
		}
		if room := maxLogLine - len(lw.buf); n > room { // an endless line is logged in pieces
			n, ended = room, false
		}
		part := rest[:n]
		rest = rest[n:]
		if ended {
			rest = rest[1:]
		}
		// A progress bar goes back to the start of its line: what stood there is gone.
		if i := bytes.LastIndexByte(bytes.TrimRight(part, "\r"), '\r'); i >= 0 {
			lw.buf, part = lw.buf[:0], part[i+1:]
		} else if len(part) > 0 && part[0] != '\r' && bytes.HasSuffix(lw.buf, []byte("\r")) {
			lw.buf = lw.buf[:0]
		}
		lw.buf = append(lw.buf, part...)
		full := len(lw.buf) == maxLogLine
		if full || ended && (len(lw.buf) > 0 || !lw.cut) {
			lw.instance.appendLog(strings.TrimRight(string(lw.buf), "\r"), lw.prefix)
		}
		if full || ended {
			lw.buf, lw.cut = lw.buf[:0], full && !ended
		}
	}
	// An error would close the module's own output, which is not at fault here.
	if lw.passthru != nil {
		if lw.manager != nil {
			lw.manager.console.Write(lw.passthru, p)
		} else {
			_, _ = lw.passthru.Write(p)
		}
	}
	return len(p), nil
}

// flush logs a last line that the module has not ended.
func (lw *lineWriter) flush() {
	if line := strings.TrimRight(string(lw.buf), "\r"); line != "" {
		lw.instance.appendLog(line, lw.prefix)
	}
	lw.buf = nil
}

// Manager manages the lifecycle of modules.
type Manager struct {
	config    *config.Config
	modules   map[string]*ModuleInstance
	portRange struct {
		start int
		end   int
		used  map[int]bool
		// cursor is the offset the next scan starts from, so a just-released
		// port is not handed out again while it sits in TIME_WAIT.
		cursor int
	}
	console         consoleout.Output // for module output
	hostLog         consoleout.Output // for the engine's log, which can go to the same console
	hostEnv         func(module string, generation uint64) map[string]string
	hiddenEnv       []string
	launchValidator func(module string) error
	archiveVerifier dockerclient.ArchiveVerifier
	generations     map[string]uint64
	closing         bool                     // set by Shutdown, never cleared
	starting        map[string]chan struct{} // closed when that start has ended
	mu              sync.RWMutex
	operationMu     sync.Mutex
	operations      map[string]*moduleOperation
}

// NewManager creates a new module manager.
func NewManager(cfg *config.Config) *Manager {
	m := &Manager{
		config:      cfg,
		modules:     make(map[string]*ModuleInstance),
		generations: make(map[string]uint64),
		starting:    make(map[string]chan struct{}),
		operations:  make(map[string]*moduleOperation),
	}

	m.portRange.start = cfg.Server.InternalStart
	m.portRange.end = cfg.Server.InternalEnd
	m.portRange.used = make(map[int]bool)

	return m
}

// SetHostEnv installs a process-scoped environment provider for embedding
// hosts. It must be configured before modules start. Returned values are added
// after launch-profile env and before PORT; they are never persisted or
// exposed through module snapshots.
func (m *Manager) SetHostEnv(provider func(module string, generation uint64) map[string]string) {
	m.mu.Lock()
	m.hostEnv = provider
	m.mu.Unlock()
}

// HideEnvironment adds names to the variables that modules and their consoles do not inherit.
func (m *Manager) HideEnvironment(names ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hiddenEnv = append(m.hiddenEnv, names...)
}

// InheritedEnvironment is what a module process or console gets from the engine's own environment.
func (m *Manager) InheritedEnvironment() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return config.InheritedEnvironment(m.hiddenEnv...)
}

// SetLaunchValidator installs an embedding-host check that is evaluated for
// every module start. Native processes are checked immediately before exec;
// web-only packages are checked before their running state is admitted.
func (m *Manager) SetLaunchValidator(validator func(module string) error) {
	m.mu.Lock()
	m.launchValidator = validator
	m.mu.Unlock()
}

// SetContainerArchiveVerifier installs the embedding host's check for module
// image archives. Container modules refuse to start without one.
func (m *Manager) SetContainerArchiveVerifier(verifier dockerclient.ArchiveVerifier) {
	m.mu.Lock()
	m.archiveVerifier = verifier
	m.mu.Unlock()
}

// ValidateLaunch runs the embedding host's native launch policy. Interactive
// module consoles use the same compiled-backend check as the supervised
// service process instead of bypassing package integrity validation.
func (m *Manager) ValidateLaunch(name string) error {
	m.mu.RLock()
	validator := m.launchValidator
	m.mu.RUnlock()
	if validator == nil {
		return nil
	}
	return validator(name)
}

// SetTUIMode disables passthrough of module output to os.Stdout/Stderr. The
// switch also applies to processes that were already running when a TUI opens.
func (m *Manager) SetTUIMode(enabled bool) {
	m.console.Mute(enabled)
}

func (m *Manager) logf(format string, args ...any) {
	m.hostLog.Write(standardLog{}, fmt.Appendf(nil, format, args...))
}

type standardLog struct{}

func (standardLog) Write(p []byte) (int, error) {
	log.Print(string(p))
	return len(p), nil
}

// GetLogs returns a snapshot of captured log lines for a module.
func (m *Manager) GetLogs(name string) []string {
	m.mu.RLock()
	instance, exists := m.modules[name]
	m.mu.RUnlock()
	if !exists {
		return nil
	}
	instance.logMu.Lock()
	result := make([]string, len(instance.LogLines))
	copy(result, instance.LogLines)
	instance.logMu.Unlock()
	return result
}

// StartAutoStartModules starts all modules marked for autostart.
func (m *Manager) StartAutoStartModules() {
	for _, module := range m.config.SnapshotModules() {
		if module.Autostart {
			m.logf("[INFO] Autostarting module: %s", module.Name)
			err := m.StartModule(module.Name)
			if errors.Is(err, ErrShuttingDown) {
				return
			}
			if err != nil {
				m.logf("[ERROR] Failed to autostart module %s: %v", module.Name, err)
			}
		}
	}
}

// StartModule launches and monitors a module process.
func (m *Manager) StartModule(name string) error {
	endStart, err := m.beginStart(name)
	if err != nil {
		return err
	}
	defer endStart()

	// Configuration reads, network-backed filesystem calls and embedding-host
	// callbacks may block. They must not run under m.mu because that mutex also
	// serves every module status and log reader.
	runtimeConfig, found := m.config.ResolveModule(name)
	if !found {
		return fmt.Errorf("module %s not found in config", name)
	}
	moduleConfig := runtimeConfig.Module
	if err := moduleConfig.RuntimePolicy.Validate(); err != nil {
		return err
	}

	if err := m.finishContainerCleanup(name); err != nil {
		return err
	}

	m.mu.Lock()
	if instance, exists := m.modules[name]; exists {
		if instance.Status == StatusRunning || instance.Status == StatusStarting {
			m.mu.Unlock()
			return fmt.Errorf("module %s is already running or starting", name)
		}
	}
	m.generations[name]++
	generation := m.generations[name]
	hostEnv := m.hostEnv
	launchValidator := m.launchValidator
	archiveVerifier := m.archiveVerifier
	m.mu.Unlock()

	// Hold a cross-process lease for the full runtime so an executing module
	// directory cannot be removed by another Dexus instance. Portable Windows
	// hosts additionally coordinate separate installation roots in-kernel.
	leaseDirectory, err := moduleLeaseDirectory(moduleConfig)
	if err != nil {
		return err
	}
	// The lease of a missing folder is there for removing the module.
	if strings.TrimSpace(leaseDirectory) != "" {
		if _, err := os.Stat(leaseDirectory); err != nil {
			return fmt.Errorf("cannot start module %s without its folder: %w", name, err)
		}
	}
	lease, err := m.acquireLease(name, leaseDirectory)
	if err != nil {
		return fmt.Errorf("cannot start module %s: %w", name, err)
	}
	keepLease := false
	defer func() {
		if !keepLease && lease != nil {
			if closeErr := lease.Close(); closeErr != nil {
				m.logf("[WARNING] Failed to release unused module lease for %s: %v", name, closeErr)
			}
		}
	}()

	// Web-only modules have no command — nothing to launch.
	if strings.TrimSpace(moduleConfig.Command) == "" {
		if launchValidator != nil {
			if err := launchValidator(name); err != nil {
				return fmt.Errorf("module %s launch refused: %w", name, err)
			}
		}
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return ErrShuttingDown
		}
		m.modules[name] = &ModuleInstance{
			Name:       name,
			Status:     StatusRunning,
			Command:    "",
			WorkDir:    moduleConfig.WorkDir,
			Parameters: moduleConfig.Parameters,
			StartTime:  time.Now(),
			lease:      lease,
		}
		m.mu.Unlock()
		m.logf("[INFO] Module %s has no command (web-only), setting to running immediately", name)
		keepLease = true
		return nil
	}

	// Generated before the port is reserved so a CSPRNG failure cannot leak an
	// allocation.
	initToken, err := authtoken.Generate()
	if err != nil {
		return fmt.Errorf("failed to generate init token for module %s: %w", name, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	hostEnvironment := map[string]string(nil)
	if hostEnv != nil {
		hostEnvironment = cloneEnvironment(hostEnv(name, generation))
	}

	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		cancel()
		return ErrShuttingDown
	}
	port, err := m.allocatePort()
	if err != nil {
		m.mu.Unlock()
		cancel()
		return fmt.Errorf("failed to allocate port for module %s: %w", name, err)
	}
	instance := &ModuleInstance{
		Name:            name,
		Status:          StatusStarting,
		Port:            port,
		Command:         moduleConfig.Command,
		CommandArgs:     moduleConfig.CommandArgs,
		RuntimePolicy:   config.CloneRuntimePolicy(moduleConfig.RuntimePolicy),
		LaunchArgs:      runtimeConfig.Args,
		Environment:     runtimeConfig.Env,
		HostEnvironment: hostEnvironment,
		Generation:      generation,
		launchValidator: launchValidator,
		archiveVerifier: archiveVerifier,
		InitToken:       initToken,
		WorkDir:         moduleConfig.WorkDir,
		Parameters:      moduleConfig.Parameters,
		ctx:             ctx,
		cancel:          cancel,
		done:            make(chan struct{}),
		lease:           lease,
	}
	m.modules[name] = instance
	m.mu.Unlock()
	keepLease = true

	if missing := runtimeConfig.MissingSecrets; missing != nil {
		m.logf("[WARNING] Module %s starts without some of its secret variables: %v", name, missing)
		instance.appendLog("Started without some of its secret variables: "+missing.Error(), "dexus")
	}
	go m.runModule(instance)

	return nil
}

// StopModule terminates a running module process.
func (m *Manager) StopModule(name string) error {
	releaseOperation := m.lockModuleOperation(name)
	defer releaseOperation()

	m.mu.Lock()
	instance, exists := m.modules[name]
	if !exists {
		m.mu.Unlock()
		return fmt.Errorf("module %s is not running", name)
	}
	containerRetry := instance.RuntimePolicy != nil && instance.RuntimePolicy.Container != nil && instance.Status == StatusError
	if instance.Status == StatusError && instance.Process == nil && !containerRetry {
		// Only the record of an ended process is left: stopping clears it.
		// The error keeps the wording callers already treat as "stopped".
		m.releaseInstancePort(instance)
		delete(m.modules, name)
		m.mu.Unlock()
		return fmt.Errorf("module %s is not running", name)
	}
	if instance.Status != StatusRunning && instance.Status != StatusStarting && !containerRetry {
		current := instance.Status
		m.mu.Unlock()
		return fmt.Errorf("module %s is not in a stoppable state (current state: %s)", name, current)
	}
	instance.Status = StatusStopping
	proc := instance.Process
	cancel := instance.cancel
	done := instance.done
	guard := instance.guard
	lease := instance.lease
	containerHandle := instance.containerHandle
	m.mu.Unlock()

	m.logf("[INFO] Stopping module %s...", name)
	stopDeadline := time.Now().Add(moduleInstanceStopTimeout(instance))
	if cancel != nil {
		cancel()
	}

	var stopErr error
	if containerRetry && containerHandle != nil {
		stopCtx, stopCancel := context.WithDeadline(context.Background(), stopDeadline)
		if err := containerHandle.Stop(stopCtx); err != nil {
			stopErr = err
		} else {
			m.mu.Lock()
			instance.containerCleanupErr = nil
			m.mu.Unlock()
		}
		stopCancel()
	}
	if guard != nil {
		if err := guard.terminateAndWait(time.Until(stopDeadline)); err != nil {
			stopErr = fmt.Errorf("failed to terminate process tree for module %s: %w", name, err)
		}
	} else if proc != nil {
		if err := killModuleProcess(proc); err != nil {
			stopErr = fmt.Errorf("failed to terminate process for module %s: %w", name, err)
		}
	}

	if !waitModuleStopped(done, stopDeadline) {
		waitErr := fmt.Errorf("timed out waiting for module %s to stop", name)
		if stopErr != nil {
			stopErr = fmt.Errorf("%v; %w", stopErr, waitErr)
		} else {
			stopErr = waitErr
		}
	}
	if stopErr != nil {
		m.mu.Lock()
		if cur, ok := m.modules[name]; ok && cur == instance {
			instance.Status = StatusError
			instance.LastError = stopErr.Error()
			// The instance stays tracked so the operator can see why it would
			// not die, but its port must not stay reserved forever: a stop that
			// times out otherwise leaks one port per attempt until restart.
			// runModule's defer only releases when it still owns the entry, and
			// a process that ignored termination may never reach it. Releasing
			// here is safe precisely because allocatePort probes the loopback
			// address: if the stubborn process is still holding the port, the
			// next allocation skips it instead of handing out a busy one.
			m.releaseInstancePort(instance)
		}
		m.mu.Unlock()
		return stopErr
	}
	m.mu.RLock()
	containerErr := instance.containerCleanupErr
	m.mu.RUnlock()
	if containerErr != nil {
		return fmt.Errorf("container cleanup remains unconfirmed: %w", containerErr)
	}
	if lease != nil {
		if err := closeModuleLease(instance); err != nil {
			m.logf("[WARNING] Failed to release module lease for %s: %v", name, err)
		}
	}

	m.mu.Lock()
	// Identity-safe cleanup: only release the port and delete the entry if the
	// manager still tracks THIS exact instance. If runModule's defer already
	// cleaned up (process exit raced with the stop) or a restart replaced the
	// entry, do not free another instance's port or delete its entry.
	if cur, ok := m.modules[name]; ok && cur == instance {
		m.releaseInstancePort(instance)
		delete(m.modules, name)
	}
	m.mu.Unlock()
	m.logf("[INFO] Module %s stopped.", name)
	return nil
}

// GetModuleStatus retrieves the runtime status of a single module.
func (m *Manager) GetModuleStatus(name string) (*ModuleSnapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	instance, exists := m.modules[name]
	if !exists {
		return nil, fmt.Errorf("module %s not found", name)
	}
	snap := instance.snapshot()
	return &snap, nil
}

// ListModules returns a map of snapshots of all managed module instances.
func (m *Manager) ListModules() map[string]ModuleSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[string]ModuleSnapshot, len(m.modules))
	for name, instance := range m.modules {
		result[name] = instance.snapshot()
	}
	return result
}

// AcquireModuleRemovalLease reserves the same cross-process lease that
// StartModule owns while an alias is running. The embedding host must stop its
// own instance first and keep the returned closer open across the filesystem
// and registry transaction.
func (m *Manager) AcquireModuleRemovalLease(name string) (io.Closer, error) {
	runtimeConfig, found := m.config.ResolveModule(name)
	if !found {
		return nil, fmt.Errorf("module %s not found in config", name)
	}
	leaseDirectory, err := moduleLeaseDirectory(runtimeConfig.Module)
	if err != nil {
		return nil, err
	}
	lease, err := m.acquireLease(name, leaseDirectory)
	if err != nil {
		return nil, fmt.Errorf("reserve module %s for removal: %w", name, err)
	}
	return lease, nil
}

// runModule is the goroutine that handles the actual process execution.
func (m *Manager) runModule(instance *ModuleInstance) {
	if instance.RuntimePolicy != nil && instance.RuntimePolicy.Container != nil {
		m.runContainerModule(instance)
		return
	}
	defer func() {
		if instance.guard != nil {
			if err := instance.guard.close(); err != nil {
				m.logf("[WARNING] Failed to release process guard for module %s: %v", instance.Name, err)
			}
		}
		if err := closeModuleLease(instance); err != nil {
			m.logf("[WARNING] Failed to release module lease for %s: %v", instance.Name, err)
		}
		m.mu.Lock()
		// Only clean up if the manager still tracks THIS exact instance.
		// A concurrent StopModule (which already releases the port and removes
		// the entry) or a restart that replaced the entry with a fresh instance
		// must not have its port freed or its entry deleted here.
		if cur, ok := m.modules[instance.Name]; ok && cur == instance {
			m.releaseInstancePort(instance)
			// A process that failed to launch or ended on its own keeps its
			// record (status, last error, captured output) until the next start
			// or stop, so an embedding host can tell why it is not running.
			if instance.readinessFailed || instance.Status == StatusError {
				instance.Process = nil
				instance.PID = 0
				instance.Port = 0
			} else {
				delete(m.modules, instance.Name)
			}
		}
		m.mu.Unlock()
		close(instance.done)
	}()

	// Build argv: prefer explicit CommandArgs (from a YAML sequence) so paths
	// containing spaces stay as single arguments. Runtime placeholders are
	// interpolated either way, and host-owned args for this exact app alias
	// are appended afterwards.
	parts := slices.Clone(instance.CommandArgs)
	if len(parts) == 0 {
		parts = SplitCommand(instance.Command, instance.WorkDir, func(value string) string { return expandRuntimeValue(value, instance) })
	}
	parts = append(parts, instance.LaunchArgs...)
	for i := range parts { // only now, or a folder with spaces would be split
		parts[i] = expandRuntimeValue(parts[i], instance)
	}
	if len(parts) == 0 {
		m.mu.Lock()
		instance.Status = StatusError
		instance.LastError = "empty command"
		m.mu.Unlock()
		return
	}

	commandPath, err := ProgramPath(parts[0], instance.WorkDir)
	if err != nil {
		m.logf("[ERROR] Cannot determine working directory: %v", err)
		m.mu.Lock()
		instance.Status = StatusError
		instance.LastError = "could not determine working directory"
		m.mu.Unlock()
		return
	}

	cmd := exec.CommandContext(instance.ctx, commandPath, parts[1:]...)
	cmd.SysProcAttr = sysProcAttr()
	cmd.Cancel = func() error { return endModuleProcess(cmd.Process) }
	cmd.WaitDelay = moduleOutputTimeout
	cmd.Env = m.moduleEnvironment(instance)

	// Use explicit workdir if set, otherwise derive from command path.
	if instance.WorkDir != "" {
		cmd.Dir = instance.WorkDir
	} else {
		cmd.Dir = filepath.Dir(commandPath)
	}

	// Passthrough is decided at write time so opening a TUI also silences
	// modules that were already running. Their output is still captured in the
	// log ring and rendered by the TUI itself.
	stdout := &lineWriter{instance: instance, manager: m, passthru: os.Stdout}
	stderr := &lineWriter{instance: instance, manager: m, prefix: "stderr", passthru: os.Stderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr

	if instance.launchValidator != nil {
		if err := instance.launchValidator(instance.Name); err != nil {
			m.mu.Lock()
			instance.Status = StatusError
			instance.LastError = err.Error()
			m.mu.Unlock()
			m.logf("[ERROR] Module %s failed the launch validation: %v", instance.Name, err)
			return
		}
		if instance.ctx.Err() != nil { // stopped while the host was checking it
			m.mu.Lock()
			instance.Status = StatusStopped
			m.mu.Unlock()
			return
		}
	}

	if err := cmd.Start(); err != nil {
		m.mu.Lock()
		instance.Status = StatusError
		instance.LastError = err.Error()
		m.mu.Unlock()
		m.logf("[ERROR] Failed to start module %s: %v", instance.Name, err)
		return
	}

	guard, err := attachModuleProcess(cmd.Process)
	if err != nil {
		_ = killModuleProcess(cmd.Process)
		_ = cmd.Wait()
		m.mu.Lock()
		instance.Status = StatusError
		instance.LastError = fmt.Sprintf("failed to guard process tree: %v", err)
		m.mu.Unlock()
		m.logf("[ERROR] Failed to guard process tree for module %s: %v", instance.Name, err)
		return
	}

	m.mu.Lock()
	instance.Process = cmd.Process
	instance.guard = guard
	instance.PID = cmd.Process.Pid
	instance.StartTime = time.Now()
	m.mu.Unlock()
	m.logf("[INFO] Module %s process started (PID: %d); waiting for port %d", instance.Name, cmd.Process.Pid, instance.Port)

	// Both end before the port is released, which another module may get next.
	processCtx, processEnded := context.WithCancel(instance.ctx)
	var probes sync.WaitGroup
	defer probes.Wait()
	defer processEnded()
	probes.Go(func() { m.waitModuleReady(processCtx, instance) })

	if instance.RuntimePolicy == nil || instance.RuntimePolicy.ReadinessKind != "process" {
		probes.Go(func() { m.initModule(processCtx, instance) })
	}

	waitErr := cmd.Wait()
	stdout.flush()
	stderr.flush()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil // the process itself ended without an error
	}
	if instance.ctx.Err() == nil {
		m.logf("[WARNING] Module %s exited unexpectedly: %v", instance.Name, waitErr)
		m.mu.Lock()
		instance.Status = StatusError
		if waitErr != nil {
			instance.LastError = waitErr.Error()
		} else {
			instance.LastError = "exited without error"
		}
		m.mu.Unlock()
	} else {
		m.logf("[INFO] Module %s stopped.", instance.Name)
		m.mu.Lock()
		if !instance.readinessFailed {
			instance.Status = StatusStopped
		}
		m.mu.Unlock()
	}
}

// waitModuleReady keeps native modules in starting until the loopback port
// used by the proxy accepts connections. Process creation alone does not mean
// a module has finished its database setup or other startup work.
func (m *Manager) waitModuleReady(ctx context.Context, instance *ModuleInstance) {
	if instance.RuntimePolicy != nil {
		m.waitStructuredModuleReady(ctx, instance)
		return
	}
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(instance.Port))
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		conn, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			_ = conn.Close()
			m.mu.Lock()
			if m.modules[instance.Name] == instance && instance.Status == StatusStarting && ctx.Err() == nil {
				instance.Status = StatusRunning
				m.logf("[INFO] Module %s started on port %d (PID: %d)", instance.Name, instance.Port, instance.PID)
			}
			m.mu.Unlock()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// SplitCommand splits a command into words. One that names an existing program
// stays whole, so the path can contain spaces.
func SplitCommand(command, workDir string, expand func(string) string) []string {
	if path, err := ProgramPath(expand(command), workDir); err == nil && filepath.IsAbs(path) {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return []string{command}
		}
	}
	return strings.Fields(command)
}

// ProgramPath finds the program of a module: "./" starts at the engine's current
// folder, any other relative path at the module's. A bare name is left to the
// search path. Every path is absolute: os/exec looks for a relative one below
// the folder the module will run in.
func ProgramPath(program, workDir string) (string, error) {
	if strings.HasPrefix(program, "./") || strings.HasPrefix(program, ".\\") {
		return filepath.Abs(program[2:])
	}
	if !filepath.IsAbs(program) && strings.ContainsAny(program, `/\`) {
		return filepath.Abs(filepath.Join(workDir, program))
	}
	return program, nil
}

func expandRuntimeValue(value string, instance *ModuleInstance) string {
	return strings.NewReplacer(
		"${PORT}", strconv.Itoa(instance.Port),
		"${APP_DIR}", instance.WorkDir,
		"${APP_NAME}", instance.Name,
	).Replace(value)
}

// ConsoleEnvironment is what the terminal client of a running module gets: all
// that the module gets from its own settings, and nothing the host gave to it.
func (m *Manager) ConsoleEnvironment(port int, runtime config.ModuleRuntime) []string {
	module := runtime.Module
	return m.moduleEnvironment(&ModuleInstance{Name: module.Name, Port: port, WorkDir: module.WorkDir, Environment: runtime.Env, RuntimePolicy: module.RuntimePolicy})
}

func (m *Manager) moduleEnvironment(instance *ModuleInstance) []string {
	env := m.InheritedEnvironment()
	keys := make([]string, 0, len(instance.Environment))
	for key := range instance.Environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env = append(env, key+"="+expandRuntimeValue(instance.Environment[key], instance))
	}
	if policy := instance.RuntimePolicy; policy != nil {
		keys := make([]string, 0, len(policy.EnvRefs))
		for key := range policy.EnvRefs {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value := ""
			switch policy.EnvRefs[key] {
			case "host.port":
				value = strconv.Itoa(instance.Port)
			case "host.app_dir":
				value = policy.AppDir
			case "host.app_name":
				value = instance.Name
			}
			env = append(env, key+"="+value)
		}
	}
	hostKeys := make([]string, 0, len(instance.HostEnvironment))
	for key := range instance.HostEnvironment {
		hostKeys = append(hostKeys, key)
	}
	sort.Strings(hostKeys)
	for _, key := range hostKeys {
		if key == "PORT" || key == initTokenEnv {
			continue
		}
		env = append(env, key+"="+expandRuntimeValue(instance.HostEnvironment[key], instance))
	}
	// PORT and the init secret are appended last: os/exec keeps the last value
	// of a duplicated key, so neither can be shadowed by a launch profile, by a
	// host-supplied value or by the engine's own environment.
	env = append(env, fmt.Sprintf("PORT=%d", instance.Port))
	if instance.InitToken != "" {
		env = append(env, initTokenEnv+"="+instance.InitToken)
	}
	return env
}

func cloneEnvironment(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	cloned := make(map[string]string, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

// allocatePort finds and reserves a TCP port that is free both in this
// manager's bookkeeping and in the operating system.
//
// The probe binds the loopback address on purpose: that is where a supervised
// module listens and where the reverse proxy dials it. A wildcard probe answers
// a different question and gets it wrong in both directions — on Windows it can
// succeed while another process already holds 127.0.0.1:port, which would hand
// a module a port it cannot bind.
//
// The scan resumes from the last handed-out port instead of restarting at the
// bottom of the range, so a port freed a moment ago is not immediately reissued
// while the OS still holds it in TIME_WAIT.
//
// What this cannot fix: the probe closes its listener before the child binds,
// so a foreign process can still win the port in between. Detecting that needs
// an authenticated readiness signal from the child: a TCP readiness probe
// cannot distinguish the child listener from a foreign process.
func (m *Manager) allocatePort() (int, error) {
	start, end := m.portBounds()
	span := end - start + 1

	skipped := 0
	for offset := 0; offset < span; offset++ {
		port := start + (m.portRange.cursor+offset)%span
		if m.portRange.used[port] {
			continue
		}
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		// Windows may allow a loopback bind beside an existing wildcard or
		// dual-stack listener. Reject an already reachable endpoint first;
		// this probe sends no application bytes and closes immediately.
		if conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			skipped++
			continue
		}
		ln, err := net.Listen("tcp", address)
		if err != nil {
			skipped++
			continue
		}
		ln.Close()
		m.portRange.used[port] = true
		m.portRange.cursor = (port - start + 1) % span
		if skipped > 0 {
			m.logf("[INFO] Port allocation skipped %d port(s) already in use before %d.", skipped, port)
		}
		return port, nil
	}
	m.logf("[ERROR] Port range %d-%d is exhausted: %d tracked by this engine, %d held by other processes.",
		start, end, len(m.portRange.used), skipped)
	return 0, fmt.Errorf("no available ports in range %d-%d", start, end)
}

// portBounds returns a sane range. A config assembled as a literal (or a
// dexus.yml without internal_port_range) leaves the bounds at zero, and
// net.Listen(":0") happily succeeds — the module would then receive PORT=0,
// never appear as a native module and silently be treated as web-only.
func (m *Manager) portBounds() (int, int) {
	start, end := m.portRange.start, m.portRange.end
	if start <= 0 || end <= 0 || end < start {
		if start != 0 || end != 0 {
			m.logf("[WARNING] Invalid internal port range %d-%d; falling back to %d-%d.",
				start, end, defaultInternalStart, defaultInternalEnd)
		}
		start, end = defaultInternalStart, defaultInternalEnd
		m.portRange.start, m.portRange.end = start, end
	}
	return start, end
}

// releasePort frees up a port.
func (m *Manager) releasePort(port int) {
	delete(m.portRange.used, port)
}

// releaseInstancePort frees the port once: later it may belong to another module.
func (m *Manager) releaseInstancePort(instance *ModuleInstance) {
	if !instance.portReleased {
		instance.portReleased = true
		m.releasePort(instance.Port)
	}
}

// Shutdown stops all running modules and refuses every later start.
func (m *Manager) Shutdown() {
	var wg sync.WaitGroup
	m.mu.Lock()
	m.closing = true
	moduleNames := make([]string, 0, len(m.modules))
	for name := range m.modules {
		moduleNames = append(moduleNames, name)
	}
	starting := maps.Clone(m.starting)
	m.mu.Unlock()

	m.logf("[INFO] Shutting down %d modules...", len(moduleNames))
	// A start in progress can hang in a host callback.
	startDeadline := time.Now().Add(moduleStopTimeout)
	startEnded := func(name string, done <-chan struct{}) bool {
		if waitModuleStopped(done, startDeadline) {
			return true
		}
		m.logf("[WARNING] Module %s is still starting; shutting down without waiting for it", name)
		return false
	}
	for _, name := range moduleNames {
		done := starting[name]
		delete(starting, name)
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			if !startEnded(n, done) {
				return
			}
			if err := m.StopModule(n); err != nil {
				m.logf("[WARNING] Error stopping module %s: %v", n, err)
			}
		}(name)
	}
	for name, done := range starting {
		wg.Add(1)
		go func() {
			defer wg.Done()
			startEnded(name, done)
		}()
	}
	wg.Wait()
	m.logf("[INFO] All modules have been shut down.")
}

// initModule performs POST /_dexus/init with the module's parameters config,
// authenticated with the per-start secret the module received in its
// environment (initTokenEnv).
func (m *Manager) initModule(ctx context.Context, instance *ModuleInstance) {
	if ctx == nil {
		ctx = context.Background()
	}
	if instance.Parameters == nil || ctx.Err() != nil {
		return
	}

	body, err := json.Marshal(instance.Parameters)
	if err != nil {
		m.logf("[ERROR] Failed to marshal parameters for module %s: %v", instance.Name, err)
		return
	}

	// The parameters go only where the module listens: "localhost" can be another
	// program on ::1.
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	client := &http.Client{Timeout: 2 * time.Second, Transport: transport}
	url := fmt.Sprintf("http://127.0.0.1:%d/_dexus/init", instance.Port)

	// A module may need minutes to open its port, so only its answers count.
	lastStatus := 0
	for i := 0; i < 50; {
		if ctx.Err() != nil {
			return
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if reqErr != nil {
			m.logf("[ERROR] Failed to build init request for module %s: %v", instance.Name, reqErr)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if instance.InitToken != "" {
			req.Header.Set(initTokenHeader, instance.InitToken)
		}

		resp, err := client.Do(req)
		if err == nil && resp.StatusCode < 300 {
			m.logf("[INFO] Sent init to module %s", instance.Name)
			_ = resp.Body.Close()
			return
		}
		if resp != nil {
			i++
			lastStatus = resp.StatusCode
			_ = resp.Body.Close()
		}
		if ctx.Err() != nil {
			return
		}
		timer := time.NewTimer(initPause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	// The status is worth reporting: 401 or 404 from a module that is otherwise
	// up means its build disagrees with this engine about the init secret.
	m.logf("[WARNING] Failed to deliver init payload to module %s after retries (last status %d)", instance.Name, lastStatus)
}
