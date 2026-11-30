# Security model and known limits

Brain is an educational workload manager. Treat all workloads, images, and bind-mounted files as trusted. It is not a production container engine or a security boundary for hostile code.

## Control API

- `braind` listens on a Unix domain socket. It sets the socket mode to `0600`, so only the daemon's user can access the API.
- A caller with socket access can ask the daemon to execute arbitrary commands as the daemon's user. Do not expose the socket through a proxy or change its permissions to make it multi-user.
- The create endpoint limits JSON request bodies to 1 MiB, rejects unknown fields, and requires one JSON object.
- Workload names and environment keys are validated again by the engine, including for requests that bypass the YAML CLI.

## Process runtime

`runtime: process` starts an ordinary host process with the daemon user's permissions. It does not use namespaces, cgroups, seccomp, or a sandbox. Only run commands you trust.

## OCI runtime proof of concept

- Container execution requires Linux and `runc`. It has not completed Linux acceptance or security review.
- OCI namespaces and cgroup limits are requests to the Linux runtime. Their enforcement depends on kernel support, `runc`, privileges, and delegated controllers.
- When the daemon is non-root, Brain requests a user namespace mapping container UID/GID 0 to the daemon user's host UID/GID. When the daemon is root, container UID 0 is host UID 0. Rootless support depends on the host allowing unprivileged user namespaces and has not completed Linux acceptance. Run only trusted container workloads; this is not a security boundary for hostile code.
- The OCI process capability set is explicitly limited to `CAP_NET_BIND_SERVICE`, with `noNewPrivileges` enabled. There is no seccomp profile or LSM policy, and workloads needing other capabilities may fail.
- Root filesystem copying does not preserve file ownership, extended attributes, or hardlinks, and rejects special files. Bind mount sources are host paths the daemon can access; writable mounts are possible unless `readOnly: true` is set.
- Image digest checks verify downloaded layer bytes, but do not establish that an image publisher is trustworthy.
- `resources.memory` and `resources.cpus` are sent to `runc`; missing controllers or permissions should cause container startup to fail. Verify this behavior on the target Linux host.
- A `ports` mapping binds TCP only to `127.0.0.1` on the host. The implementation enters the container network namespace and enables its loopback device; it requires `CAP_SYS_ADMIN` to enter the namespace and `CAP_NET_ADMIN` to enable loopback. Port publishing is rejected when the daemon is rootless. It does not configure a bridge, outbound access, DNS, or external interface.

## Data and cleanup

Workload metadata (including environment values), logs, bundles, and image cache are stored under local user-controlled directories. Do not put secrets in workload environment values or share these directories with untrusted users. `brain rm` removes a stopped workload's private bundle and logs; it does not remove the source rootfs or bind-mount source.

## Before production use

Complete a threat review and Linux integration checks, add user-namespace support and an explicit capability policy, verify cgroup enforcement, and test port conflict/cleanup behavior. No production guarantee is made until those steps are complete.
