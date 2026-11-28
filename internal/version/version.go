// Package version exposes the build version shared by the CLI and daemon.
package version

// Version is set by release builds through go build -ldflags.
var Version = "dev"
