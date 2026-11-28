package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"strings"

	"brain/internal/images"
	"brain/internal/resources"
	"gopkg.in/yaml.v3"
)

const apiVersion = "brain.dev/v1alpha1"

var (
	workloadName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	envName      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type Workload struct {
	APIVersion string   `yaml:"apiVersion"`
	Kind       string   `yaml:"kind"`
	Metadata   Metadata `yaml:"metadata"`
	Spec       Spec     `yaml:"spec"`
}

type Metadata struct {
	Name string `yaml:"name"`
}

type Spec struct {
	Runtime        string            `yaml:"runtime"`
	Command        []string          `yaml:"command"`
	WorkingDir     string            `yaml:"workingDir"`
	Env            map[string]string `yaml:"env"`
	RootFS         string            `yaml:"rootfs"`
	Image          string            `yaml:"image"`
	ReadOnlyRootFS bool              `yaml:"readOnlyRootFS"`
	Mounts         []Mount           `yaml:"mounts"`
	Resources      ResourceLimits    `yaml:"resources"`
	Ports          []PortMapping     `yaml:"ports"`
}

type ResourceLimits struct {
	Memory string `yaml:"memory"`
	CPUs   string `yaml:"cpus"`
}

type PortMapping struct {
	Host      int    `yaml:"host"`
	Container int    `yaml:"container"`
	Protocol  string `yaml:"protocol,omitempty"`
}

type Mount struct {
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"readOnly,omitempty"`
}

func Load(path string) (Workload, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Workload{}, fmt.Errorf("read workload file: %w", err)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var workload Workload
	if err := decoder.Decode(&workload); err != nil {
		return Workload{}, fmt.Errorf("decode workload YAML: %w", err)
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Workload{}, errors.New("workload file must contain exactly one YAML document")
		}
		return Workload{}, fmt.Errorf("decode trailing YAML: %w", err)
	}
	if err := workload.Validate(); err != nil {
		return Workload{}, err
	}

	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Workload{}, fmt.Errorf("resolve workload file directory: %w", err)
	}
	if workload.Spec.Runtime == "container" {
		if workload.Spec.WorkingDir == "" {
			workload.Spec.WorkingDir = "/"
		}
		if !pathpkg.IsAbs(workload.Spec.WorkingDir) {
			return Workload{}, errors.New("spec.workingDir must be an absolute path inside the container")
		}
		if workload.Spec.RootFS != "" && !filepath.IsAbs(workload.Spec.RootFS) {
			workload.Spec.RootFS = filepath.Join(base, workload.Spec.RootFS)
		}
		if workload.Spec.RootFS != "" {
			workload.Spec.RootFS, err = filepath.EvalSymlinks(workload.Spec.RootFS)
			if err != nil {
				return Workload{}, fmt.Errorf("resolve spec.rootfs: %w", err)
			}
			rootfsInfo, err := os.Stat(workload.Spec.RootFS)
			if err != nil {
				return Workload{}, fmt.Errorf("inspect spec.rootfs: %w", err)
			}
			if !rootfsInfo.IsDir() {
				return Workload{}, fmt.Errorf("spec.rootfs %q is not a directory", workload.Spec.RootFS)
			}
		}
		for i := range workload.Spec.Mounts {
			source := workload.Spec.Mounts[i].Source
			if !filepath.IsAbs(source) {
				source = filepath.Join(base, source)
			}
			source, err = filepath.Abs(source)
			if err != nil {
				return Workload{}, fmt.Errorf("resolve spec.mounts[%d].source: %w", i, err)
			}
			source, err = filepath.EvalSymlinks(source)
			if err != nil {
				return Workload{}, fmt.Errorf("resolve spec.mounts[%d].source: %w", i, err)
			}
			if _, err := os.Stat(source); err != nil {
				return Workload{}, fmt.Errorf("inspect spec.mounts[%d].source: %w", i, err)
			}
			workload.Spec.Mounts[i].Source = source
		}
	} else {
		if workload.Spec.WorkingDir == "" {
			workload.Spec.WorkingDir = "."
		}
		if !filepath.IsAbs(workload.Spec.WorkingDir) {
			workload.Spec.WorkingDir = filepath.Join(base, workload.Spec.WorkingDir)
		}
	}

	return workload, nil
}

func (w Workload) Validate() error {
	var problems []string

	if w.APIVersion != apiVersion {
		problems = append(problems, "apiVersion must be "+apiVersion)
	}
	if w.Kind != "Workload" {
		problems = append(problems, "kind must be Workload")
	}
	if !workloadName.MatchString(w.Metadata.Name) {
		problems = append(problems, "metadata.name must be 1-63 lowercase letters, digits, or internal hyphens")
	}
	switch w.Spec.Runtime {
	case "process":
		if w.Spec.RootFS != "" || w.Spec.Image != "" || w.Spec.ReadOnlyRootFS || len(w.Spec.Mounts) > 0 || w.Spec.Resources.Memory != "" || w.Spec.Resources.CPUs != "" || len(w.Spec.Ports) > 0 {
			problems = append(problems, "container options are only valid when spec.runtime is container")
		}
	case "container":
		if len(w.Spec.Ports) > 1 {
			problems = append(problems, "spec.ports supports one TCP mapping per workload")
		}
		for i, port := range w.Spec.Ports {
			if port.Host < 1024 || port.Host > 65535 {
				problems = append(problems, fmt.Sprintf("spec.ports[%d].host must be between 1024 and 65535", i))
			}
			if port.Container < 1 || port.Container > 65535 {
				problems = append(problems, fmt.Sprintf("spec.ports[%d].container must be between 1 and 65535", i))
			}
			if port.Protocol != "" && port.Protocol != "tcp" {
				problems = append(problems, fmt.Sprintf("spec.ports[%d].protocol only supports tcp", i))
			}
		}
		if (w.Spec.RootFS == "") == (w.Spec.Image == "") {
			problems = append(problems, "set exactly one of spec.rootfs or spec.image when spec.runtime is container")
		}
		if w.Spec.Image != "" {
			if _, err := images.ParseReference(w.Spec.Image); err != nil {
				problems = append(problems, "spec.image is invalid: "+err.Error())
			}
		}
		if _, err := resources.Parse(w.Spec.Resources.Memory, w.Spec.Resources.CPUs); err != nil {
			problems = append(problems, "spec.resources: "+err.Error())
		}
		seenTargets := make([]string, 0, len(w.Spec.Mounts))
		for i, mount := range w.Spec.Mounts {
			if mount.Source == "" {
				problems = append(problems, fmt.Sprintf("spec.mounts[%d].source is required", i))
			}
			if mount.Target == "" || !pathpkg.IsAbs(mount.Target) || pathpkg.Clean(mount.Target) != mount.Target || mount.Target == "/" {
				problems = append(problems, fmt.Sprintf("spec.mounts[%d].target must be a clean absolute container path other than /", i))
				continue
			}
			for _, previous := range seenTargets {
				if previous == mount.Target || strings.HasPrefix(mount.Target, strings.TrimSuffix(previous, "/")+"/") || strings.HasPrefix(previous, strings.TrimSuffix(mount.Target, "/")+"/") {
					problems = append(problems, fmt.Sprintf("spec.mounts[%d].target overlaps another mount target", i))
					break
				}
			}
			seenTargets = append(seenTargets, mount.Target)
		}
	default:
		problems = append(problems, "spec.runtime must be process or container")
	}
	if len(w.Spec.Command) == 0 || w.Spec.Command[0] == "" {
		problems = append(problems, "spec.command must contain a program")
	}
	for key := range w.Spec.Env {
		if !envName.MatchString(key) {
			problems = append(problems, fmt.Sprintf("invalid environment variable name %q", key))
		}
	}

	if len(problems) > 0 {
		return errors.New("invalid workload:\n - " + strings.Join(problems, "\n - "))
	}
	return nil
}
