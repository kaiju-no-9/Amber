package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	//"internal/runtime/exithook"
	"brain/internal/resources"
	"log"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	//"golang.org/x/tools/go/analysis/passes/stdmethods"
)

var ErrNameConflict = errors.New("a workload with this name already exists")

var safeWorkloadName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var safeEnvironmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type managedWorkload struct {
	workload       Workload
	spec           Spec
	command        *exec.Cmd
	stopRequested  bool
	done           chan struct{}
	stdoutPath     string
	stderrPath     string
	stdoutLog      *rotatingLogWriter
	stderrLog      *rotatingLogWriter
	container      bool
	bundleDir      string
	runtimeDeleted bool
	needsReconcile bool
	portForwarder  io.Closer
}

type Manager struct {
	mu               sync.Mutex
	byID             map[string]*managedWorkload
	byName           map[string]string
	statePath        string
	containerRuntime ContainerRuntime
	bundleRoot       string
}

func NewManager(statePath string) (*Manager, error) {
	m := &Manager{
		byID:      make(map[string]*managedWorkload),
		byName:    make(map[string]string),
		statePath: statePath,
	}

	state, err := readPersistedState(statePath)
	if err != nil {
		return nil, err
	}
	if state.Version != 1 {
		return nil, fmt.Errorf("unsupported state file version %d", state.Version)
	}

	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("find cache directory: %w", err)
	}
	stateChanged := false
	for _, saved := range state.Workloads {
		workload := saved.Workload
		if workload.Runtime == "" {
			workload.Runtime = saved.Spec.Runtime
		}

		wasActive := workload.State == StateRunning || workload.State == StateStarting
		if wasActive {
			workload.State = StateFailed
			stateChanged = true
			if saved.Spec.Runtime == "container" {
				workload.FailureReason = "daemon restarted; OCI runtime state reconciliation is pending"
			} else {
				workload.FailureReason = "daemon restarted; process recovery is not implemented"
			}
			now := time.Now()
			workload.FinishedAt = &now
		}

		logDir := filepath.Join(cacheDir, "brain", "logs", workload.ID)
		entry := &managedWorkload{
			workload:       workload,
			spec:           saved.Spec,
			stdoutPath:     filepath.Join(logDir, "stdout.log"),
			stderrPath:     filepath.Join(logDir, "stderr.log"),
			container:      saved.Spec.Runtime == "container",
			runtimeDeleted: saved.RuntimeDeleted,
			needsReconcile: wasActive,
		}
		m.byID[workload.ID] = entry
		m.byName[workload.Name] = workload.ID
	}
	if stateChanged {
		if err := m.saveLocked(); err != nil {
			return nil, fmt.Errorf("save recovered state: %w", err)
		}
	}

	return m, nil
}

func (m *Manager) ConfigureContainerRuntime(runtime ContainerRuntime, bundleRoot string) error {
	if runtime == nil {
		return errors.New("container runtime is required")
	}
	if bundleRoot == "" {
		return errors.New("container bundle directory is required")
	}
	absoluteBundleRoot, err := filepath.Abs(bundleRoot)
	if err != nil {
		return fmt.Errorf("resolve bundle directory: %w", err)
	}
	if err := os.MkdirAll(absoluteBundleRoot, 0700); err != nil {
		return fmt.Errorf("create bundle directory: %w", err)
	}

	m.mu.Lock()
	m.containerRuntime = runtime
	m.bundleRoot = absoluteBundleRoot
	var reconcileIDs []string
	for id, entry := range m.byID {
		if entry.container {
			entry.bundleDir = filepath.Join(absoluteBundleRoot, id)
			if entry.needsReconcile {
				reconcileIDs = append(reconcileIDs, id)
			}
		}
	}
	m.mu.Unlock()

	for _, id := range reconcileIDs {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		state, stateErr := runtime.State(ctx, id)
		cancel()

		m.mu.Lock()
		entry := m.byID[id]
		if entry == nil {
			m.mu.Unlock()
			continue
		}
		entry.needsReconcile = false
		if stateErr != nil {
			entry.workload.FailureReason = "daemon restart; could not inspect OCI runtime state: " + stateErr.Error()
		} else {
			switch state.Status {
			case "running":
				entry.workload.State = StateRunning
				entry.workload.FailureReason = ""
				entry.workload.FinishedAt = nil
				entry.done = make(chan struct{})
			case "stopped":
				entry.workload.State = StateExited
				entry.workload.FailureReason = ""
				now := time.Now()
				entry.workload.FinishedAt = &now
				if err := runtime.Delete(context.Background(), id, false); err == nil {
					entry.runtimeDeleted = true
				} else {
					log.Printf("delete recovered OCI container (id %s): %v", id, err)
				}
			default:
				entry.workload.FailureReason = fmt.Sprintf("daemon restarted while OCI runtime was %q", state.Status)
				if err := runtime.Delete(context.Background(), id, true); err == nil {
					entry.runtimeDeleted = true
				}
			}
		}
		if err := m.saveLocked(); err != nil {
			log.Printf("save reconciled OCI state (id %s): %v", id, err)
		}
		shouldMonitor := entry.workload.State == StateRunning
		m.mu.Unlock()
		if shouldMonitor {
			go m.monitorContainer(id, runtime)
		}
	}
	return nil
}

func (m *Manager) Start(spec Spec) (Workload, error) {
	if !safeWorkloadName.MatchString(spec.Name) {
		return Workload{}, errors.New("workload name must be 1-63 lowercase letters, digits, or internal hyphens")
	}
	if len(spec.Command) == 0 || spec.Command[0] == "" {
		return Workload{}, errors.New("workload command is required")
	}
	for _, argument := range spec.Command {
		if strings.ContainsRune(argument, '\x00') {
			return Workload{}, errors.New("workload command arguments cannot contain NUL bytes")
		}
	}
	for key, value := range spec.Env {
		if !safeEnvironmentName.MatchString(key) || strings.ContainsRune(value, '\x00') {
			return Workload{}, fmt.Errorf("invalid environment variable %q", key)
		}
	}
	if spec.Runtime == "container" {
		if _, err := resources.Parse(spec.Resources.Memory, spec.Resources.CPUs); err != nil {
			return Workload{}, fmt.Errorf("invalid container resource limits: %w", err)
		}
		return m.startContainer(spec)
	}
	if spec.Runtime != "process" {
		return Workload{}, fmt.Errorf("unsupported runtime %q", spec.Runtime)
	}
	if spec.RootFS != "" {
		return Workload{}, errors.New("rootfs is only valid for the container runtime")
	}
	if spec.ReadOnlyRootFS || len(spec.Mounts) > 0 || spec.Resources.Memory != "" || spec.Resources.CPUs != "" {
		return Workload{}, errors.New("container options are only supported by the container runtime")
	}
	if len(spec.Ports) > 0 {
		return Workload{}, errors.New("port publishing is only supported by the container runtime")
	}

	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Workload{}, fmt.Errorf("generate workload ID: %w", err)
	}
	//......................................
	id := hex.EncodeToString(idBytes)
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return Workload{}, fmt.Errorf("find cache dir: %w", err)
	}
	logDir := filepath.Join(cacheDir, "brain", "logs", id)
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return Workload{}, fmt.Errorf("create log dir: %w", err)
	}
	stdoutPath := filepath.Join(logDir, "stdout.log")
	stdoutLog, err := openRotatingLogWriter(stdoutPath)
	if err != nil {
		return Workload{}, fmt.Errorf("create stdout log: %w", err)
	}
	stderrPath := filepath.Join(logDir, "stderr.log")
	stderrLog, err := openRotatingLogWriter(stderrPath)
	if err != nil {
		_ = stdoutLog.Close()
		return Workload{}, fmt.Errorf("create stderr log: %w", err)
	}
	closeLogs := true
	defer func() {
		if closeLogs {
			_ = stdoutLog.Close()
			_ = stderrLog.Close()
		}
	}()
	//...................................
	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	cmd.Dir = spec.WorkingDir
	cmd.Stdout = stdoutLog
	cmd.Stderr = stderrLog
	cmd.Stdin = os.Stdin
	cmd.Env = os.Environ()
	for key, value := range spec.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.byName[spec.Name]; exists {
		return Workload{}, ErrNameConflict
	}
	if err := cmd.Start(); err != nil {
		return Workload{}, fmt.Errorf("start process: %w", err)
	}

	now := time.Now()
	workload := Workload{
		ID:        id,
		Name:      spec.Name,
		Runtime:   spec.Runtime,
		State:     StateRunning,
		CreatedAt: now,
		StartedAt: &now,
	}
	entry := &managedWorkload{
		workload:   workload,
		spec:       spec,
		command:    cmd,
		done:       make(chan struct{}),
		stdoutPath: stdoutPath,
		stderrPath: stderrPath,
		stdoutLog:  stdoutLog,
		stderrLog:  stderrLog,
	}
	m.byID[id] = entry
	m.byName[spec.Name] = id
	if err := m.saveLocked(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		delete(m.byID, id)
		delete(m.byName, spec.Name)
		return Workload{}, fmt.Errorf("save state: %w", err)
	}

	closeLogs = false
	go m.wait(id, cmd)
	return workload, nil
}

func (m *Manager) startContainer(spec Spec) (Workload, error) {
	if err := validateContainerSpec(&spec); err != nil {
		return Workload{}, err
	}

	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Workload{}, fmt.Errorf("generate workload ID: %w", err)
	}
	id := hex.EncodeToString(idBytes)

	m.mu.Lock()
	if _, exists := m.byName[spec.Name]; exists {
		m.mu.Unlock()
		return Workload{}, ErrNameConflict
	}
	runtime := m.containerRuntime
	bundleRoot := m.bundleRoot
	if runtime == nil {
		m.mu.Unlock()
		return Workload{}, errors.New("container runtime is unavailable; OCI containers require Linux and runc")
	}
	bundleDir := filepath.Join(bundleRoot, id)
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		m.mu.Unlock()
		return Workload{}, fmt.Errorf("find cache dir: %w", err)
	}
	logDir := filepath.Join(cacheDir, "brain", "logs", id)
	if err := os.MkdirAll(logDir, 0700); err != nil {
		m.mu.Unlock()
		return Workload{}, fmt.Errorf("create container log directory: %w", err)
	}
	stdoutPath := filepath.Join(logDir, "stdout.log")
	stdoutLog, err := openRotatingLogWriter(stdoutPath)
	if err != nil {
		m.mu.Unlock()
		return Workload{}, fmt.Errorf("create container stdout log: %w", err)
	}
	stderrPath := filepath.Join(logDir, "stderr.log")
	stderrLog, err := openRotatingLogWriter(stderrPath)
	if err != nil {
		_ = stdoutLog.Close()
		_ = os.RemoveAll(logDir)
		m.mu.Unlock()
		return Workload{}, fmt.Errorf("create container stderr log: %w", err)
	}
	now := time.Now()
	workload := Workload{ID: id, Name: spec.Name, Runtime: spec.Runtime, State: StateStarting, CreatedAt: now}
	entry := &managedWorkload{
		workload:   workload,
		spec:       spec,
		done:       make(chan struct{}),
		container:  true,
		bundleDir:  bundleDir,
		stdoutPath: stdoutPath,
		stderrPath: stderrPath,
		stdoutLog:  stdoutLog,
		stderrLog:  stderrLog,
	}
	m.byID[id] = entry
	m.byName[spec.Name] = id
	if err := m.saveLocked(); err != nil {
		_ = stdoutLog.Close()
		_ = stderrLog.Close()
		_ = os.RemoveAll(logDir)
		delete(m.byID, id)
		delete(m.byName, spec.Name)
		m.mu.Unlock()
		return Workload{}, fmt.Errorf("save starting container: %w", err)
	}
	m.mu.Unlock()

	cleanup := func(created bool, cause error) (Workload, error) {
		if entry != nil && entry.portForwarder != nil {
			_ = entry.portForwarder.Close()
			entry.portForwarder = nil
		}
		if created {
			_ = runtime.Kill(context.Background(), id, "KILL")
			_ = runtime.Delete(context.Background(), id, true)
		}
		_ = stdoutLog.Close()
		_ = stderrLog.Close()
		_ = os.RemoveAll(bundleDir)
		_ = os.RemoveAll(logDir)
		m.mu.Lock()
		delete(m.byID, id)
		delete(m.byName, spec.Name)
		saveErr := m.saveLocked()
		m.mu.Unlock()
		if saveErr != nil {
			return Workload{}, fmt.Errorf("%v; also failed to save rollback: %w", cause, saveErr)
		}
		return Workload{}, cause
	}

	if err := runtime.WriteBundle(bundleDir, spec.RootFS, spec.WorkingDir, spec.Command, spec.Env, spec.ReadOnlyRootFS, spec.Mounts, spec.Resources); err != nil {
		return cleanup(false, fmt.Errorf("write OCI bundle: %w", err))
	}
	command, err := runtime.Run(context.Background(), id, bundleDir, stdoutLog, stderrLog)
	if err != nil {
		return cleanup(true, fmt.Errorf("run OCI container: %w", err))
	}
	if len(spec.Ports) > 0 {
		var state RuntimeState
		ready := false
		for attempts := 0; attempts < 40; attempts++ {
			state, err = runtime.State(context.Background(), id)
			if err == nil && state.PID > 0 && state.Status == "running" {
				ready = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !ready {
			if err == nil {
				err = errors.New("runtime state did not report a running process")
			}
			return cleanup(true, fmt.Errorf("prepare published ports: container did not become ready: %w", err))
		}
		forwarder, err := runtime.PublishPorts(context.Background(), state.PID, spec.Ports)
		if err != nil {
			return cleanup(true, fmt.Errorf("publish container ports: %w", err))
		}
		m.mu.Lock()
		if entry := m.byID[id]; entry != nil {
			entry.portForwarder = forwarder
		}
		m.mu.Unlock()
	}

	m.mu.Lock()
	entry = m.byID[id]
	now = time.Now()
	entry.workload.State = StateRunning
	entry.workload.StartedAt = &now
	entry.command = command
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return cleanup(true, fmt.Errorf("save running container: %w", err))
	}
	workload = entry.workload
	m.mu.Unlock()

	go m.waitContainer(id, command, runtime)
	return workload, nil
}

func (m *Manager) waitContainer(id string, command *exec.Cmd, runtime ContainerRuntime) {
	err := command.Wait()
	state, stateErr := runtime.State(context.Background(), id)
	deleteErr := runtime.Delete(context.Background(), id, true)

	m.mu.Lock()
	defer m.mu.Unlock()
	entry, exists := m.byID[id]
	if !exists {
		return
	}
	if entry.stdoutLog != nil {
		_ = entry.stdoutLog.Close()
	}
	if entry.portForwarder != nil {
		_ = entry.portForwarder.Close()
		entry.portForwarder = nil
	}
	if entry.stderrLog != nil {
		_ = entry.stderrLog.Close()
	}
	now := time.Now()
	entry.workload.FinishedAt = &now
	if stateErr != nil || state.Status != "stopped" {
		entry.workload.State = StateFailed
		if err != nil {
			entry.workload.FailureReason = fmt.Sprintf("OCI runtime exited: %v", err)
		} else if stateErr != nil {
			entry.workload.FailureReason = fmt.Sprintf("inspect OCI container after exit: %v", stateErr)
		} else {
			entry.workload.FailureReason = fmt.Sprintf("OCI container ended in unexpected state %q", state.Status)
		}
	} else {
		code := 0
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				entry.workload.State = StateFailed
				entry.workload.FailureReason = err.Error()
			}
		}
		if entry.workload.State != StateFailed {
			entry.workload.ExitCode = &code
			if entry.stopRequested {
				entry.workload.State = StateStopped
			} else {
				entry.workload.State = StateExited
			}
		}
	}
	entry.runtimeDeleted = deleteErr == nil
	if deleteErr != nil {
		log.Printf("delete exited OCI container (id %s): %v", id, deleteErr)
	}
	if saveErr := m.saveLocked(); saveErr != nil {
		log.Printf("save OCI container exit state (id %s): %v", id, saveErr)
	}
	if entry.done != nil {
		close(entry.done)
	}
}

func validateContainerSpec(spec *Spec) error {
	if os.Geteuid() != 0 && len(spec.Ports) > 0 {
		return errors.New("port publishing is unavailable in rootless mode; it requires network namespace capabilities")
	}
	if len(spec.Command) == 0 || spec.Command[0] == "" {
		return errors.New("container command must contain a program")
	}
	if len(spec.Ports) > 1 {
		return errors.New("one TCP port mapping per workload is supported")
	}
	for index := range spec.Ports {
		port := &spec.Ports[index]
		if port.Host < 1024 || port.Host > 65535 {
			return fmt.Errorf("port mapping %d host port must be between 1024 and 65535", index)
		}
		if port.Container < 1 || port.Container > 65535 {
			return fmt.Errorf("port mapping %d container port must be between 1 and 65535", index)
		}
		if port.Protocol == "" {
			port.Protocol = "tcp"
		}
		if port.Protocol != "tcp" {
			return fmt.Errorf("port mapping %d protocol %q is unsupported; use tcp", index, port.Protocol)
		}
	}
	if spec.RootFS == "" {
		return errors.New("container rootfs is required")
	}
	if !filepath.IsAbs(spec.RootFS) {
		return errors.New("container rootfs path must be absolute")
	}
	rootfs, err := filepath.Abs(spec.RootFS)
	if err != nil {
		return fmt.Errorf("resolve container rootfs: %w", err)
	}
	rootfs, err = filepath.EvalSymlinks(rootfs)
	if err != nil {
		return fmt.Errorf("resolve container rootfs symlinks: %w", err)
	}
	info, err := os.Stat(rootfs)
	if err != nil {
		return fmt.Errorf("inspect container rootfs: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("container rootfs %q is not a directory", rootfs)
	}
	spec.RootFS = rootfs
	if spec.WorkingDir == "" {
		spec.WorkingDir = "/"
	}
	if !pathpkg.IsAbs(spec.WorkingDir) || pathpkg.Clean(spec.WorkingDir) != spec.WorkingDir {
		return errors.New("container working directory must be a clean absolute path")
	}
	targets := make([]string, 0, len(spec.Mounts))
	for index := range spec.Mounts {
		mount := &spec.Mounts[index]
		if mount.Source == "" {
			return fmt.Errorf("mount %d source is required", index)
		}
		if !filepath.IsAbs(mount.Source) {
			return fmt.Errorf("mount %d source path must be absolute", index)
		}
		source, err := filepath.Abs(mount.Source)
		if err != nil {
			return fmt.Errorf("resolve mount %d source: %w", index, err)
		}
		source, err = filepath.EvalSymlinks(source)
		if err != nil {
			return fmt.Errorf("resolve mount %d source symlinks: %w", index, err)
		}
		if _, err := os.Stat(source); err != nil {
			return fmt.Errorf("inspect mount %d source: %w", index, err)
		}
		mount.Source = source
		if !pathpkg.IsAbs(mount.Target) || pathpkg.Clean(mount.Target) != mount.Target || mount.Target == "/" {
			return fmt.Errorf("mount %d target must be a clean absolute path other than /", index)
		}
		for _, previous := range targets {
			if previous == mount.Target || strings.HasPrefix(mount.Target, strings.TrimSuffix(previous, "/")+"/") || strings.HasPrefix(previous, strings.TrimSuffix(mount.Target, "/")+"/") {
				return fmt.Errorf("mount %d target overlaps another mount target", index)
			}
		}
		targets = append(targets, mount.Target)
	}
	return nil
}

func (m *Manager) monitorContainer(id string, runtime ContainerRuntime) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		state, err := runtime.State(context.Background(), id)
		if err != nil {
			log.Printf("inspect OCI container (id %s): %v", id, err)
			continue
		}
		if state.Status != "stopped" {
			continue
		}
		deleteErr := runtime.Delete(context.Background(), id, false)
		if deleteErr != nil {
			log.Printf("delete stopped OCI container (id %s): %v", id, deleteErr)
		}

		m.mu.Lock()
		entry, exists := m.byID[id]
		if exists {
			now := time.Now()
			if entry.stopRequested {
				entry.workload.State = StateStopped
			} else {
				entry.workload.State = StateExited
			}
			entry.workload.FinishedAt = &now
			entry.runtimeDeleted = deleteErr == nil
			if saveErr := m.saveLocked(); saveErr != nil {
				log.Printf("save OCI container state (id %s): %v", id, saveErr)
			}
			if entry.done != nil {
				close(entry.done)
			}
		}
		m.mu.Unlock()
		return
	}
}

func (m *Manager) wait(id string, cmd *exec.Cmd) {
	err := cmd.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, exists := m.byID[id]
	if !exists {
		return
	}
	defer func() {
		if entry.stdoutLog != nil {
			_ = entry.stdoutLog.Close()
		}
		if entry.stderrLog != nil {
			_ = entry.stderrLog.Close()
		}
		if saveErr := m.saveLocked(); saveErr != nil {
			log.Printf("save workload state after process exit (id %s): %v", id, saveErr)
		}
		if entry.done != nil {
			close(entry.done)
		}
	}()

	now := time.Now()
	entry.workload.FinishedAt = &now

	if err == nil {
		code := 0
		entry.workload.ExitCode = &code
		if entry.stopRequested {
			entry.workload.State = StateStopped
		} else {
			entry.workload.State = StateExited
		}
		return
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		entry.workload.ExitCode = &code
		if entry.stopRequested {
			entry.workload.State = StateStopped
		} else {
			entry.workload.State = StateExited
		}
		return
	}

	entry.workload.State = StateFailed
	entry.workload.FailureReason = err.Error()
}

func (m *Manager) Get(name string) (Workload, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	id, exists := m.byName[name]
	if !exists {
		return Workload{}, false
	}
	return m.byID[id].workload, true
}

func (m *Manager) List() []Workload {
	m.mu.Lock()
	defer m.mu.Unlock()
	workloads := make([]Workload, 0, len(m.byID))
	for _, entry := range m.byID {
		workloads = append(workloads, entry.workload)
	}
	sort.Slice(workloads, func(i, j int) bool {
		return workloads[i].CreatedAt.Before(workloads[j].CreatedAt)
	})
	return workloads
}

func (m *Manager) Stop(name string) error {
	m.mu.Lock()

	id, exists := m.byName[name]
	if !exists {
		m.mu.Unlock()
		return fmt.Errorf("workload %q not found", name)
	}

	entry := m.byID[id]
	if entry.workload.State != StateRunning {
		m.mu.Unlock()
		return nil
	}
	if entry.container {
		runtime := m.containerRuntime
		done := entry.done
		entry.stopRequested = true
		m.mu.Unlock()
		if runtime == nil {
			return errors.New("container runtime is unavailable")
		}
		if err := runtime.Kill(context.Background(), id, "TERM"); err != nil {
			return fmt.Errorf("stop container %q: %w", name, err)
		}
		if done == nil {
			return nil
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
			return nil
		case <-timer.C:
			select {
			case <-done:
				return nil
			default:
			}
			if err := runtime.Kill(context.Background(), id, "KILL"); err != nil {
				return fmt.Errorf("force stop container %q: %w", name, err)
			}
			forceTimer := time.NewTimer(5 * time.Second)
			defer forceTimer.Stop()
			select {
			case <-done:
				return nil
			case <-forceTimer.C:
				return fmt.Errorf("container %q did not stop after SIGKILL", name)
			}
		}
	}

	if entry.command == nil || entry.command.Process == nil {
		m.mu.Unlock()
		return fmt.Errorf("workload %q has no running process", name)
	}

	entry.stopRequested = true
	process := entry.command.Process
	done := entry.done
	if err := process.Signal(os.Interrupt); err != nil {
		entry.stopRequested = false
		m.mu.Unlock()
		return fmt.Errorf("stop workload %q: %w", name, err)
	}
	m.mu.Unlock()

	if done == nil {
		return nil
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("force stop workload %q: %w", name, err)
		}
		<-done
		return nil
	}
}

// Shutdown stops managed processes before the daemon exits so they are not left
// running without a manager that can inspect or stop them.
func (m *Manager) Shutdown() error {
	m.mu.Lock()
	names := make([]string, 0, len(m.byName))
	for name, id := range m.byName {
		if m.byID[id].workload.State == StateRunning {
			names = append(names, name)
		}
	}
	m.mu.Unlock()

	var shutdownErrors []error
	for _, name := range names {
		if err := m.Stop(name); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	return errors.Join(shutdownErrors...)
}

func (m *Manager) Remove(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	id, exists := m.byName[name]
	if !exists {
		return fmt.Errorf("workload %q not found", name)
	}

	entry := m.byID[id]
	if entry.workload.State == StateRunning || entry.workload.State == StateStarting {
		return fmt.Errorf("workload %q is still running", name)
	}
	if entry.container && !entry.runtimeDeleted {
		if m.containerRuntime == nil {
			return errors.New("cannot remove container metadata while the OCI runtime is unavailable")
		}
		if err := m.containerRuntime.Delete(context.Background(), id, true); err != nil {
			return fmt.Errorf("delete OCI container resources: %w", err)
		}
		entry.runtimeDeleted = true
	}

	logDir := ""
	if entry.stdoutPath != "" {
		logDir = filepath.Dir(entry.stdoutPath)
	}

	delete(m.byID, id)
	delete(m.byName, name)

	if err := m.saveLocked(); err != nil {
		m.byID[id] = entry
		m.byName[name] = id
		return fmt.Errorf("save workload removal: %w", err)
	}

	if logDir != "" {
		if err := os.RemoveAll(logDir); err != nil {
			return fmt.Errorf("workload was removed, but its logs could not be deleted: %w", err)
		}
	}
	if entry.bundleDir != "" {
		if err := os.RemoveAll(entry.bundleDir); err != nil {
			return fmt.Errorf("workload was removed, but its bundle could not be deleted: %w", err)
		}
	}

	return nil
}

func (m *Manager) Logs(name string) ([]byte, []byte, error) {
	m.mu.Lock()

	id, exists := m.byName[name]
	if !exists {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("workload %q not found", name)
	}
	entry := m.byID[id]
	stdoutPath := entry.stdoutPath
	stderrPath := entry.stderrPath
	m.mu.Unlock()

	stdout, err := readRotatedLog(stdoutPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read stdout: %w", err)
	}
	stderr, err := readRotatedLog(stderrPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read stderr: %w", err)
	}
	return stdout, stderr, nil
}

func readRotatedLog(path string) ([]byte, error) {
	previous, previousErr := os.ReadFile(path + ".1")
	if previousErr != nil && !os.IsNotExist(previousErr) {
		return nil, previousErr
	}
	current, currentErr := os.ReadFile(path)
	if currentErr != nil && !os.IsNotExist(currentErr) {
		return nil, currentErr
	}
	return append(previous, current...), nil
}

func (m *Manager) saveLocked() error {
	state := persistedState{
		Version: 1,
	}

	for _, entry := range m.byID {
		state.Workloads = append(state.Workloads, persistedWorkload{
			Workload:       entry.workload,
			Spec:           entry.spec,
			RuntimeDeleted: entry.runtimeDeleted,
		})
	}
	return writePersistedState(m.statePath, state)
}
