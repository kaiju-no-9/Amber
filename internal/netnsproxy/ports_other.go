//go:build !linux

package netnsproxy

import (
	"context"
	"fmt"
	"io"

	"brain/internal/engine"
)

func Publish(context.Context, int, []engine.PortMapping) (io.Closer, error) {
	return nil, fmt.Errorf("TCP port publishing requires Linux network namespaces")
}
