<div align="center">

<h1 align="center"><code>Brain — workloads, under control</code></h1>

<samp>
Define a workload. Send it to the local daemon. Follow its lifecycle.
</samp>

<br />

<img src="https://img.shields.io/badge/Go-1.27%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white" alt="Go 1.27 or later" />
<img src="https://img.shields.io/badge/control%20plane-local-343A40?style=for-the-badge" alt="Local control plane" />
<img src="https://img.shields.io/badge/runtime-process%20%2B%20OCI%20proof%20of%20concept-E6A23C?style=for-the-badge" alt="Process runtime and OCI proof of concept" />

</div>

<br />

<p align="center"><samp>ꜱᴍᴀʟʟ ᴇɴɢɪɴᴇ · ᴄʟɪ + ᴅᴀᴇᴍᴏ · ᴏᴄɪ ɪꜱ ᴛʜᴇ ᴅɪʀᴇᴄᴛɪᴏɴ</samp></p>

---

## <samp>› what is brain?</samp>

Brain is a Go project for understanding the pieces behind a container engine: a CLI, a local control API, workload lifecycle management, persistent state, logs, and a runtime adapter boundary.

Today, Brain runs **ordinary host processes** through braind and has an OCI runtime proof of concept that uses `runc` on Linux. Container execution has not yet been accepted on Linux and must not be treated as a production security boundary.

<p align="center"><samp>⚠ process mode is not a container or a security boundary. Run only workloads you trust.</samp></p>

## <samp>› features</samp>

| Capability | What Brain does today |
|---|---|
| **YAML workloads** | Strictly validates versioned process and container workload definitions. |
| **Local daemon** | Exposes a versioned HTTP API over an owner-only Unix socket. |
| **Workload lifecycle** | Starts, lists, inspects, stops, and removes named workloads. |
| **Logs** | Captures stdout and stderr separately, rotates each stream, and supports follow mode. |
| **Persistent metadata** | Saves workload state and marks previously running workloads failed after restart, since process reattachment is not implemented. |
| **OCI container proof of concept** | Uses `runc` on Linux; supports pulled images, rootfs settings, bind mounts, resource limits, and loopback TCP publishing. Linux acceptance is pending. |

## <samp>› workload flow</samp>

<div align="center">
  <img src="assets/brain-container-flow.png" width="100%" alt="Brain container runtime architecture flow chart" />
</div>

<p align="center"><samp>CLI → local daemon → process runtime or Linux OCI proof of concept</samp></p>

The CLI validates each workload and sends it to `braind` over an owner-only Unix socket. The daemon manages its lifecycle and logs. Container mode is an OCI proof of concept for Linux and still needs Linux acceptance checks.

## <samp>› quick start</samp>

Requires **Go 1.27+**.

~~~bash
# Build the CLI and daemon
go build -o brain ./cmd/brain
go build -o braind ./cmd/braind
~~~

`make build` writes both binaries to `bin/`. `make release VERSION=v0.1.0` cross-builds Linux amd64/arm64 and macOS arm64 binaries into `dist/`; `make package VERSION=v0.1.0` also creates tarballs and SHA-256 checksums. Check the embedded version with `brain version` or `braind -version`.

Start the daemon from the repository root in one terminal:

~~~bash
./braind
~~~

In a second terminal, also from the repository root:

~~~bash
./brain validate examples/hello.yml
./brain run examples/hello.yml
./brain ps
./brain inspect hello
./brain logs hello
~~~

Stop and remove it when you’re done:

~~~bash
./brain stop hello
./brain rm hello
~~~

The daemon creates `./brain.sock` in its working directory and stores workload metadata under the user cache directory. Run the CLI from that same directory so it can find the socket. Ctrl+C shuts the daemon down and stops managed processes.

## <samp>› describe a workload</samp>

~~~yaml
apiVersion: brain.dev/v1alpha1
kind: Workload
metadata:
  name: hello
spec:
  runtime: process
  command: ["go", "version"]
  workingDir: .
  env:
    APP_ENV: development
~~~

`command` is an argument array and runs directly; Brain does not invoke a shell. Process workloads run on the host. Container workloads require Linux and `runc`. Pull an image before using it:

~~~bash
brain images pull busybox:latest
brain images list
~~~

Use `image: busybox:latest` in a container workload after pulling it. Examples: [container image](examples/container-image.yml), [bind mount](examples/container-mount.yml), and [resource limits and loopback port](examples/container-port.yml). Container mounts, networking, and cgroups still need Linux acceptance. Read the [security model](docs/security-model.md) before trying container mode.

## <samp>› resource parser benchmark</samp>

On macOS arm64 with an Apple M2, parsing memory and CPU limits took about 400 ns/op; parsing memory alone took about 81 ns/op. These results measure configuration parsing, not container performance or Linux cgroup enforcement.

![Terminal output from the resource limit parser benchmark on macOS arm64](assets/benchmark-parse-resource-limits.png)

## <samp>› commands</samp>

| Command | Action |
|---|---|
| `brain health` | Check daemon health |
| `brain validate FILE` | Parse and validate YAML |
| `brain run FILE` | Create and start a workload |
| `brain ps` | List workloads |
| `brain get NAME` | Inspect workload ID and state |
| `brain inspect NAME` | Show lifecycle metadata as JSON |
| `brain logs NAME` | Print captured output |
| `brain logs -f NAME` | Follow output (one-second polling) |
| `brain stop NAME` | Interrupt; force-kill after five seconds if needed |
| `brain rm NAME` | Remove a stopped workload and its logs |
| `brain images pull IMAGE` | Resolve and cache an OCI image and unpack its rootfs |
| `brain images list` | List locally cached image references |

Container execution, namespaces, cgroups, and networking require Linux verification. Brain is a learning project and not a production container engine or Docker replacement.


<p align="center"><samp>Go · YAML · Unix sockets · OCI proof of concept</samp></p>
