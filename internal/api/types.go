package api

import "time"

type HealthResponse struct {
	Status string `json:"status"`
}

type CreateWorkloadRequest struct {
	Name           string            `json:"name"`
	Runtime        string            `json:"runtime"`
	Command        []string          `json:"command"`
	WorkingDir     string            `json:"workingDir"`
	Env            map[string]string `json:"env"`
	RootFS         string            `json:"rootfs,omitempty"`
	ReadOnlyRootFS bool              `json:"readOnlyRootFS,omitempty"`
	Mounts         []Mount           `json:"mounts,omitempty"`
	Resources      ResourceLimits    `json:"resources,omitempty"`
	Ports          []PortMapping     `json:"ports,omitempty"`
}

type ResourceLimits struct {
	Memory string `json:"memory,omitempty"`
	CPUs   string `json:"cpus,omitempty"`
}

type PortMapping struct {
	Host      int    `json:"host"`
	Container int    `json:"container"`
	Protocol  string `json:"protocol,omitempty"`
}

type Mount struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

type WorkloadResponse struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Status        string     `json:"status"`
	Runtime       string     `json:"runtime,omitempty"`
	CreatedAt     time.Time  `json:"createdAt,omitempty"`
	StartedAt     *time.Time `json:"startedAt,omitempty"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	ExitCode      *int       `json:"exitCode,omitempty"`
	FailureReason string     `json:"failureReason,omitempty"`
}

type WorkloadLogsResponse struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}
