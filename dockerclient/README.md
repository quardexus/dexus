# Module containers

`Probe` discovers the existing Docker CLI and its effective selected context
or `DOCKER_HOST`. It never installs or updates Docker, starts a daemon or changes
the selected context. `Environment` pins the real CLI path/hash, config path,
endpoint, daemon ID, OS/architecture and engine/OS version. Execution uses
explicit `--host`/`--config` arguments after checking that evidence again.
Only local Unix sockets and local Windows named pipes are supported. A remote
endpoint is reported as unavailable, even when the CLI can reach it.

`Client.Run` is an internal, bounded-argv interface for trusted build/lifecycle
code. It is not a public shell API. Its callers must prove ownership before
removing an image or container. It exposes no prune, daemon-management or
volume-removal operation. Killing a CLI process does not prove cancellation
of the operation already accepted by Docker.

Windows CLI/plugin processes enter a kill-on-close job before their suspended
primary thread is resumed. Completion and cancellation terminate remaining
owned descendants and wait for their process handles; job accounting alone
can precede release of executable files. Unix CLI/plugin processes have their
own process group. This boundary does not terminate daemon-owned containers.

`StartModule` requires the host's per-module cross-process mutation lease and
an archive verifier installed with `SetArchiveVerifier` (embedders use
`server.SetContainerArchiveVerifier`); without one it refuses before any
receipt or daemon call. The host supplies the image archive, exact image
ID/target, HTTP port, optional module data path and resource/shutdown
constraints. An image the daemon has already under this ID is used as it is.
Otherwise Dexus creates a private snapshot of the archive (at most
`MaxImageArchiveBytes`), checks it against the contract SHA-256, passes those
exact bytes to the host's verifier and loads them; installation never pulls a
registry image. The image of the previous version is removed after a successful
start, the last one with the module. Dexus has no package format of its own: the
verifier is where the host checks that the archive is the image its package
declares.
Container ingress is published only on `127.0.0.1:<host-port>`. There are no
host-directory mounts or privileged options. Image-declared volumes outside
the one declared module-owned data path are rejected before container creation.

Durable journals precede daemon mutations. Fixed names, random instance
labels and exact daemon/module/image identities reconcile lost create/start/
stop/remove replies. A foreign label or uncertain daemon outcome never permits
cleanup of another container. `Stop` removes only a confirmed stopped owned
container. Its named data volume survives stop and update, and also a move of
the installation: the receipts move with it and name the volume. A volume that
a container of another copy uses is refused. A receipt of a daemon that is no
longer selected does not hold up a start. Volume names and labels bind to host-protected `DataIdentity` (the module's persisted OriginID),
not just its alias: uninstall/new origin or another publisher cannot inherit
the old installation's data. Staging may omit that identity, but runtime
policy validation and Start require it before a data volume can be used.
Cleanup failure
retains the journal and the Dexus module mutation lease; repeating Stop first
reconciles the recorded identity. Status and stop are serialized per handle.
`Wait` returns when the container has ended; an unanswered question to Docker is
repeated for two minutes before it counts as an error. `Log` follows the output
from the most recent 200 timestamped lines on.

Only scoped `MULTIDEX_APP_NAME`, `MULTIDEX_APP_TOKEN`, `MULTIDEX_BUS_TOKEN`,
`DEXUS_INIT_TOKEN` and the container `PORT` are passed to the module. No host
loopback URL, host storage path or arbitrary host environment is exposed.
Inbound HTTP module API calls retain their scoped credentials, and no unsafe
host-wide callback listener is exposed to containers.

The present Dexus bridge rejects separate legacy `LaunchArgs`/`Environment`
overrides for container policies: the host's structured container policy is
the single launch source. Linux PID limits are supported; Windows PID limits are
explicitly unavailable. Memory and bounded graceful-stop values are sent to
Docker; a package that names no grace time gets five seconds. Runtime inspection remains authoritative about successful activation.

`module_test.go` tests journals, lost replies, cancellation, unknown cleanup,
foreign ownership, data-volume retention, image-volume rejection, scoped
loopback ingress, daemon drift and concurrent stop/status on a fake daemon;
`module_keep_test.go` tests what stays and what goes between starts,
`module_watch_test.go` waiting and the log, `archive_test.go` the data path rule
and the archive verifier hook.
Those tests do not claim native Docker support; verifying a real Docker daemon
requires running integration checks against each target daemon/OS/CPU
separately (a Linux daemon on Windows/macOS still proves a Linux container
target, not a Windows container target).

Dexus `tests/dockerclient/process_tree_windows_test.go` is a native spawned
helper check of Windows CLI descendants on normal completion/cancellation.
It uses an owned fake CLI, not an installed Docker daemon.
