package oci

import (
	"brain/internal/engine"
	"brain/internal/resources"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

func WriteBundle(bundleDir, rootfsDir, workingDir string, command []string, env map[string]string, readOnlyRootFS bool, mounts []engine.Mount, resourceLimits engine.ResourceLimits) error {
	if len(command) == 0 || command[0] == "" {
		return fmt.Errorf("container command is required")
	}
	if workingDir == "" {
		workingDir = "/"
	}
	if !path.IsAbs(workingDir) {
		return fmt.Errorf("container working directory must be absolute")
	}

	bundlePath, err := filepath.Abs(bundleDir)
	if err != nil {
		return fmt.Errorf("resolve bundle directory: %w", err)
	}
	if err := os.MkdirAll(bundlePath, 0700); err != nil {
		return fmt.Errorf("create bundle directory: %w", err)
	}

	rootfsSource, err := filepath.Abs(rootfsDir)
	if err != nil {
		return fmt.Errorf("resolve rootfs directory: %w", err)
	}
	rootfsInfo, err := os.Stat(rootfsSource)
	if err != nil {
		return fmt.Errorf("find rootfs directory: %w", err)
	}
	if !rootfsInfo.IsDir() {
		return fmt.Errorf("rootfs path %q is not a directory", rootfsSource)
	}
	rootfsPath := filepath.Join(bundlePath, "rootfs")
	if err := copyRootFS(rootfsSource, rootfsPath); err != nil {
		return fmt.Errorf("create workload rootfs: %w", err)
	}

	envKeys := make([]string, 0, len(env))
	for key := range env {
		envKeys = append(envKeys, key)
	}
	sort.Strings(envKeys)

	envPairs := make([]string, 0, len(env))
	for _, key := range envKeys {
		envPairs = append(envPairs, key+"="+env[key])
	}

	ociMounts := make([]specs.Mount, 0, len(mounts))
	mountParentModes := make(map[string]os.FileMode)
	sortedMounts := append([]engine.Mount(nil), mounts...)
	sort.Slice(sortedMounts, func(i, j int) bool { return sortedMounts[i].Target < sortedMounts[j].Target })
	for _, mount := range sortedMounts {
		sourceInfo, err := os.Stat(mount.Source)
		if err != nil {
			return fmt.Errorf("inspect bind mount source %q: %w", mount.Source, err)
		}
		if err := ensureMountTarget(rootfsPath, mount.Target, sourceInfo.IsDir(), mountParentModes); err != nil {
			return fmt.Errorf("prepare bind mount target %q: %w", mount.Target, err)
		}
		options := []string{"rbind", "nosuid", "nodev"}
		if mount.ReadOnly {
			options = append(options, "ro")
		} else {
			options = append(options, "rw")
		}
		ociMounts = append(ociMounts, specs.Mount{Destination: mount.Target, Type: "bind", Source: mount.Source, Options: options})
	}
	restoreDirs := make([]string, 0, len(mountParentModes))
	for directory := range mountParentModes {
		restoreDirs = append(restoreDirs, directory)
	}
	sort.Slice(restoreDirs, func(i, j int) bool {
		return strings.Count(restoreDirs[i], string(filepath.Separator)) > strings.Count(restoreDirs[j], string(filepath.Separator))
	})
	for _, directory := range restoreDirs {
		if err := os.Chmod(directory, mountParentModes[directory]); err != nil {
			return fmt.Errorf("restore rootfs directory permissions: %w", err)
		}
	}
	limits, err := resources.Parse(resourceLimits.Memory, resourceLimits.CPUs)
	if err != nil {
		return fmt.Errorf("invalid resource limits: %w", err)
	}
	linuxResources := &specs.LinuxResources{}
	if limits.MemoryBytes > 0 {
		linuxResources.Memory = &specs.LinuxMemory{Limit: &limits.MemoryBytes}
	}
	if limits.CPUQuota > 0 {
		period := resources.CPUPeriod
		linuxResources.CPU = &specs.LinuxCPU{Quota: &limits.CPUQuota, Period: &period}
	}
	linuxSpec := &specs.Linux{Resources: linuxResources, Namespaces: []specs.LinuxNamespace{
		{Type: specs.PIDNamespace},
		{Type: specs.NetworkNamespace},
		{Type: specs.MountNamespace},
		{Type: specs.IPCNamespace},
		{Type: specs.UTSNamespace},
	}}
	if os.Geteuid() != 0 {
		linuxSpec.Namespaces = append([]specs.LinuxNamespace{{Type: specs.UserNamespace}}, linuxSpec.Namespaces...)
		linuxSpec.UIDMappings = []specs.LinuxIDMapping{{ContainerID: 0, HostID: uint32(os.Getuid()), Size: 1}}
		linuxSpec.GIDMappings = []specs.LinuxIDMapping{{ContainerID: 0, HostID: uint32(os.Getgid()), Size: 1}}
	}
	config := specs.Spec{
		Version: specs.Version,
		Process: &specs.Process{
			User:            specs.User{UID: 0, GID: 0},
			Capabilities:    &specs.LinuxCapabilities{Bounding: []string{"CAP_NET_BIND_SERVICE"}, Effective: []string{"CAP_NET_BIND_SERVICE"}, Permitted: []string{"CAP_NET_BIND_SERVICE"}},
			Args:            append([]string(nil), command...),
			Env:             envPairs,
			Cwd:             workingDir,
			NoNewPrivileges: true,
		},
		Root: &specs.Root{
			Path:     "rootfs",
			Readonly: readOnlyRootFS,
		},
		Mounts: ociMounts,
		Linux:  linuxSpec,
	}

	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("encode OCI config: %w", err)
	}
	data, err = setExplicitCapabilities(data)
	if err != nil {
		return fmt.Errorf("set OCI capability policy: %w", err)
	}
	data = append(data, '\n')

	configPath := filepath.Join(bundlePath, "config.json")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		return fmt.Errorf("write OCI config: %w", err)
	}
	return nil
}

func setExplicitCapabilities(data []byte) ([]byte, error) {
	var config map[string]json.RawMessage
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	var process map[string]json.RawMessage
	if err := json.Unmarshal(config["process"], &process); err != nil {
		return nil, err
	}
	capabilities, err := json.Marshal(map[string][]string{
		"bounding":    {"CAP_NET_BIND_SERVICE"},
		"effective":   {"CAP_NET_BIND_SERVICE"},
		"inheritable": {},
		"permitted":   {"CAP_NET_BIND_SERVICE"},
		"ambient":     {},
	})
	if err != nil {
		return nil, err
	}
	process["capabilities"] = capabilities
	config["process"], err = json.Marshal(process)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(config, "", "  ")
}

func copyRootFS(source, destination string) error {
	rootInfo, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.Mkdir(destination, 0700); err != nil {
		return err
	}
	directoryModes := make(map[string]os.FileMode)
	err = filepath.WalkDir(source, func(current string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, current)
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		target := filepath.Join(destination, relative)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.Mkdir(target, 0700); err != nil {
				return err
			}
			directoryModes[relative] = info.Mode().Perm()
		case info.Mode().IsRegular():
			if err := copyFile(current, target, info.Mode().Perm()); err != nil {
				return fmt.Errorf("copy %q: %w", relative, err)
			}
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(current)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported rootfs entry type %s at %q", info.Mode().Type(), relative)
		}
		return nil
	})
	if err != nil {
		return err
	}
	directories := make([]string, 0, len(directoryModes))
	for directory := range directoryModes {
		directories = append(directories, directory)
	}
	sort.Slice(directories, func(i, j int) bool {
		return strings.Count(directories[i], string(filepath.Separator)) > strings.Count(directories[j], string(filepath.Separator))
	})
	for _, directory := range directories {
		if err := os.Chmod(filepath.Join(destination, directory), directoryModes[directory]); err != nil {
			return err
		}
	}
	return os.Chmod(destination, rootInfo.Mode().Perm())
}

func copyFile(source, destination string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chmod(destination, mode)
}

func ensureMountTarget(rootfs, destination string, sourceIsDir bool, changedModes map[string]os.FileMode) error {
	if !path.IsAbs(destination) || path.Clean(destination) != destination || destination == "/" {
		return fmt.Errorf("mount destination must be a clean absolute container path other than /")
	}
	relative := strings.TrimPrefix(destination, "/")
	target := filepath.Join(rootfs, filepath.FromSlash(relative))
	rootAbs, err := filepath.Abs(rootfs)
	if err != nil {
		return err
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("mount destination escapes rootfs")
	}
	parent := filepath.Dir(targetAbs)
	if err := ensureRootfsDirectories(rootAbs, parent, changedModes); err != nil {
		return err
	}
	info, err := os.Lstat(targetAbs)
	if err == nil {
		if sourceIsDir != info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("mount source and destination types do not match")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	if sourceIsDir {
		return os.Mkdir(targetAbs, 0755)
	}
	file, err := os.OpenFile(targetAbs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	return file.Close()
}

func ensureRootfsDirectories(root, target string, changedModes map[string]os.FileMode) error {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("mount parent escapes rootfs")
	}
	current := root
	if rel == "." {
		info, err := os.Lstat(root)
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0700 != 0700 {
			changedModes[root] = info.Mode().Perm()
			return os.Chmod(root, info.Mode().Perm()|0700)
		}
		return nil
	}
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(current, 0755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("mount parent traverses non-directory %q", current)
		}
		if info.Mode().Perm()&0700 != 0700 {
			changedModes[current] = info.Mode().Perm()
			if err := os.Chmod(current, info.Mode().Perm()|0700); err != nil {
				return err
			}
		}
	}
	return nil
}
