# Linux acceptance checklist

Run these checks on a disposable Linux VM with `runc` installed. Use a dedicated non-production machine and a throwaway workload rootfs.

1. Start the daemon and confirm the Unix socket is accessible only to its owner.
2. Run a container without limits, then with `memory: 64Mi` and `cpus: "0.5"`. Inspect the generated OCI config and cgroup files to confirm the limits are applied. Also verify startup reports missing controllers or permissions.
3. Run a TCP service on container port 8080 with `ports: [{host: 18080, container: 8080}]`. Confirm `curl http://127.0.0.1:18080` reaches it and a request from another host cannot reach it.
4. Start a second workload using host port 18080. Confirm it fails with an address-in-use error and leaves no running container or listener behind.
5. Stop the first workload. Confirm the listener closes and the host port can be reused.
6. Try port publishing without the namespace privileges required by `setns` and loopback setup. Confirm startup fails and cleans up the container.
7. Repeat normal exit, failed startup, daemon shutdown, and daemon restart. Check workload state, logs, private bundle cleanup, and listener cleanup.
8. Verify read-only rootfs and bind mount behavior against the target kernel and `runc` version.

Passing these checks is required before marking OCI execution, cgroup limits, or port publishing accepted. macOS cross-compilation does not verify Linux behavior.
