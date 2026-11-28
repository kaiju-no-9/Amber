//go:build linux

package netnsproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"brain/internal/engine"
	"golang.org/x/sys/unix"
)

type forwarder struct {
	cancel    context.CancelFunc
	ns        *os.File
	listeners []net.Listener
	mu        sync.Mutex
	conns     map[net.Conn]struct{}
	wg        sync.WaitGroup
}

// Publish opens loopback-only TCP listeners and forwards them into the
// container's network namespace. The namespace must have a process with pid.
func Publish(ctx context.Context, pid int, ports []engine.PortMapping) (io.Closer, error) {
	if len(ports) == 0 {
		return noOpCloser{}, nil
	}
	ns, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", pid))
	if err != nil {
		return nil, fmt.Errorf("open container network namespace: %w", err)
	}
	listeners := make([]net.Listener, 0, len(ports))
	closeListeners := func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}
	for _, port := range ports {
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port.Host)))
		if err != nil {
			closeListeners()
			_ = ns.Close()
			return nil, fmt.Errorf("reserve loopback host port %d: %w", port.Host, err)
		}
		listeners = append(listeners, listener)
	}
	if err := inNetworkNamespace(ns.Fd(), func() error { return bringLoopbackUp() }); err != nil {
		closeListeners()
		_ = ns.Close()
		return nil, fmt.Errorf("enable container loopback interface (network namespace access may require CAP_SYS_ADMIN): %w", err)
	}
	serveCtx, cancel := context.WithCancel(ctx)
	f := &forwarder{cancel: cancel, ns: ns, listeners: listeners, conns: make(map[net.Conn]struct{})}
	for index, listener := range listeners {
		port := ports[index]
		f.wg.Add(1)
		go f.accept(serveCtx, listener, port.Container)
	}
	return f, nil
}

func (f *forwarder) accept(ctx context.Context, listener net.Listener, containerPort int) {
	defer f.wg.Done()
	for {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		f.track(connection, true)
		f.wg.Add(1)
		go f.proxy(ctx, connection, containerPort)
	}
}

func (f *forwarder) proxy(ctx context.Context, incoming net.Conn, containerPort int) {
	defer f.wg.Done()
	defer f.track(incoming, false)
	outgoing, err := dialInNamespace(ctx, f.ns.Fd(), net.JoinHostPort("127.0.0.1", strconv.Itoa(containerPort)))
	if err != nil {
		return
	}
	f.track(outgoing, true)
	defer f.track(outgoing, false)
	finished := make(chan struct{}, 2)
	copyStream := func(destination, source net.Conn) {
		_, _ = io.Copy(destination, source)
		if tcp, ok := destination.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		finished <- struct{}{}
	}
	go copyStream(outgoing, incoming)
	go copyStream(incoming, outgoing)
	select {
	case <-ctx.Done():
	case <-finished:
	}
	_ = incoming.Close()
	_ = outgoing.Close()
}

func (f *forwarder) track(connection net.Conn, add bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if add {
		f.conns[connection] = struct{}{}
	} else {
		delete(f.conns, connection)
	}
}

func (f *forwarder) Close() error {
	f.cancel()
	var closeErr error
	for _, listener := range f.listeners {
		closeErr = errors.Join(closeErr, listener.Close())
	}
	f.mu.Lock()
	for connection := range f.conns {
		_ = connection.Close()
	}
	f.mu.Unlock()
	f.wg.Wait()
	closeErr = errors.Join(closeErr, f.ns.Close())
	return closeErr
}

func dialInNamespace(ctx context.Context, namespaceFD uintptr, address string) (net.Conn, error) {
	type result struct {
		connection net.Conn
		err        error
	}
	done := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		hostNamespace, err := os.Open("/proc/self/ns/net")
		if err != nil {
			runtime.UnlockOSThread()
			done <- result{err: err}
			return
		}
		defer hostNamespace.Close()
		if err := unix.Setns(int(namespaceFD), unix.CLONE_NEWNET); err != nil {
			runtime.UnlockOSThread()
			done <- result{err: err}
			return
		}
		dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		connection, dialErr := (&net.Dialer{}).DialContext(dialCtx, "tcp4", address)
		cancel()
		if restoreErr := unix.Setns(int(hostNamespace.Fd()), unix.CLONE_NEWNET); restoreErr != nil {
			if connection != nil {
				_ = connection.Close()
			}
			done <- result{err: fmt.Errorf("restore host network namespace: %w", restoreErr)}
			// A thread left in the container namespace must never return to Go's scheduler.
			runtime.Goexit()
		}
		runtime.UnlockOSThread()
		done <- result{connection: connection, err: dialErr}
	}()
	response := <-done
	return response.connection, response.err
}

func inNetworkNamespace(namespaceFD uintptr, action func() error) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		hostNamespace, err := os.Open("/proc/self/ns/net")
		if err != nil {
			runtime.UnlockOSThread()
			done <- err
			return
		}
		defer hostNamespace.Close()
		if err := unix.Setns(int(namespaceFD), unix.CLONE_NEWNET); err != nil {
			runtime.UnlockOSThread()
			done <- err
			return
		}
		actionErr := action()
		if restoreErr := unix.Setns(int(hostNamespace.Fd()), unix.CLONE_NEWNET); restoreErr != nil {
			done <- errors.Join(actionErr, fmt.Errorf("restore host network namespace: %w", restoreErr))
			runtime.Goexit()
		}
		runtime.UnlockOSThread()
		done <- actionErr
	}()
	return <-done
}

func bringLoopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	request, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, request); err != nil {
		return err
	}
	request.SetUint16(request.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, request)
}

type noOpCloser struct{}

func (noOpCloser) Close() error { return nil }
