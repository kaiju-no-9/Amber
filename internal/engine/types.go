package engine

import "time"

type State string

const (
	StateCreated  State = "created"
	StateStarting State = "Starting"
	StateRunning  State = "running"
	StateExited   State = "Exited"
	StateFailed   State = "Failed"
	StateStopped  State = "Stopped"
)

type Spec struct {
	Name           string
	Runtime        string
	Command        []string
	WorkingDir     string
	Env            map[string]string
	RootFS         string
	ReadOnlyRootFS bool
	Mounts         []Mount
	Resources      ResourceLimits
	Ports          []PortMapping
}

type ResourceLimits struct {
	Memory string
	CPUs   string
}

type PortMapping struct {
	Host      int
	Container int
	Protocol  string
}

type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
}

type Workload struct {
	ID            string
	Name          string
	Runtime       string
	State         State
	CreatedAt     time.Time
	StartedAt     *time.Time
	FinishedAt    *time.Time
	ExitCode      *int
	FailureReason string
}
