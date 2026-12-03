// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

// Package runtime abstracts a container runtime (Docker or Podman) behind the
// small set of operations a consumer needs: discover containers and their mounts,
// watch the socket for lifecycle changes, exec into a container to quiesce or
// dump it, and stop or start it for a cold backup.
//
// The interface is deliberately kept free of any tool-specific type. It was
// shaped against exactly one real consumer before being lifted into
// github.com/tagwright/core, which is the discipline that keeps the abstraction
// honest.
//
// The Docker adapter lands first. The Podman adapter follows behind the
// same interface, talking to Podman's Docker-compatible compat API and
// absorbing the socket-path and compose-label differences.
package runtime

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"time"

	cerrdefs "github.com/containerd/errdefs"
)

// ErrNotImplemented is returned by adapter methods that are not wired up yet.
var ErrNotImplemented = errors.New("runtime: not implemented")

// Runtime is a container runtime a consumer can drive. Implementations must be safe
// for concurrent use by multiple goroutines.
type Runtime interface {
	// List returns every container the runtime knows about, running or not.
	List(ctx context.Context) ([]Container, error)

	// Inspect returns a single container by ID or name.
	Inspect(ctx context.Context, id string) (Container, error)

	// Watch streams lifecycle events until ctx is cancelled. The error channel
	// carries a terminal error and is then closed alongside the event channel.
	Watch(ctx context.Context) (<-chan Event, <-chan error)

	// Exec runs a command inside a running container and returns a handle whose
	// Stdout the caller reads (for stream backups it is piped straight into the
	// engine's stdin) before calling Wait for the exit code.
	Exec(ctx context.Context, id string, spec ExecSpec) (*ExecHandle, error)

	// Stop stops a running container, waiting up to timeoutSeconds before a kill.
	Stop(ctx context.Context, id string, timeoutSeconds int) error

	// Start starts a stopped container.
	Start(ctx context.Context, id string) error

	// Kill sends a signal to a running container, e.g. "SIGHUP" to prompt a
	// collector to reload its configuration.
	Kill(ctx context.Context, id string, signal string) error

	// Restart restarts a container, using the runtime's default stop timeout.
	Restart(ctx context.Context, id string) error

	// Close releases the underlying client.
	Close() error
}

// NetworkInspector is an optional capability a Runtime implementation may
// satisfy in addition to Runtime. It is kept as a separate interface,
// rather than a new method on Runtime, so that adding it never breaks an
// existing consumer's mock or alternate implementation of Runtime: a
// consumer that wants network introspection type-asserts the value it got
// back from a constructor (or from Runtime) to NetworkInspector, and a
// consumer that does not care about networks is unaffected.
//
// DockerRuntime and PodmanRuntime both satisfy NetworkInspector.
type NetworkInspector interface {
	// ListNetworks returns every network the runtime knows about, with its
	// subnet CIDRs and whether it is marked internal.
	ListNetworks(ctx context.Context) ([]Network, error)
}

// StatsReader is an optional capability a Runtime implementation may satisfy
// in addition to Runtime, kept separate so adding it never breaks an existing
// implementation of Runtime. A consumer type-asserts the value a constructor
// returned to StatsReader.
//
// Stats takes one sample at once, without waiting for the engine's second
// sample (the request is stream=false and one-shot=true). It reports what the
// engine says and computes nothing: a CPU percentage between two samples, the
// page-cache subtraction from memory usage and any threshold stay with the
// caller.
//
// A container that does not exist returns an error the caller can classify as
// not-found. A body the engine sent that does not decode is an error, never a
// zero Stats with a nil error. For a container that is not running, both
// engines answer HTTP 200 (Docker with a zeroed sample, Podman with an error
// body), and Stats returns a zero Stats and a nil error for both, so a caller
// treats an all-zero sample as no sample.
//
// DockerRuntime and PodmanRuntime both satisfy StatsReader.
type StatsReader interface {
	Stats(ctx context.Context, id string) (Stats, error)
}

// VersionReader is an optional capability a Runtime implementation may satisfy
// in addition to Runtime, kept separate so adding it never breaks an existing
// implementation of Runtime. A consumer type-asserts the value a constructor
// returned to VersionReader.
//
// Version asks the engine for its version (GET /version). It is also the
// reachability probe: there is no separate Ping, and a successful Version means
// the engine answered. An engine that cannot be reached, or whose answer does
// not decode, is an error, never an empty EngineVersion with a nil error.
//
// DockerRuntime and PodmanRuntime both satisfy VersionReader.
type VersionReader interface {
	Version(ctx context.Context) (EngineVersion, error)
}

// EngineVersion is what an engine reports about itself. Both fields are the
// engine's own text, unparsed.
type EngineVersion struct {
	// Version is the engine's version: the Docker Engine version, or the
	// Podman version on Podman.
	Version string
	// APIVersion is the version of the engine API the engine speaks: Docker's
	// API version, or Podman's compat API version (not the Podman version).
	APIVersion string
}

// IsNotFound reports whether err, or any error it wraps, is the engine's
// answer that the thing asked for does not exist (an HTTP 404). It is true for
// an Inspect, Stats or Exec on a container that is gone, which is how a caller
// that listed containers tells "removed since the list" from a real failure.
// It is false for a nil error, for an engine error of any other kind, for an
// unreachable socket and for a context deadline.
func IsNotFound(err error) bool {
	return cerrdefs.IsNotFound(err)
}

// Stats is the normalized view of one stats sample. Values are the engine's raw
// figures. A field the engine did not report is zero, or nil for a map or a
// slice.
type Stats struct {
	// Read is the engine's time for the sample. The zero time when the engine
	// reported none.
	Read time.Time
	CPU  CPUStats
	// Memory is the sample's memory figures.
	Memory MemoryStats
	// Networks is the byte counts per interface, nil when the engine reported
	// none.
	Networks map[string]NetworkIO
	// BlockIO is io_service_bytes_recursive in the engine's order, nil when the
	// engine reported none. An empty array (Podman) and a null one (Docker)
	// both map to nil.
	BlockIO []BlockIOEntry
}

// CPUStats is the CPU part of a Stats sample.
type CPUStats struct {
	// TotalUsage is cpu_usage.total_usage, the container's CPU time in
	// nanoseconds.
	TotalUsage uint64
	// SystemUsage is system_cpu_usage, the host's CPU time. 0 when absent. Its
	// scale differs widely between engines, so only a delta between two
	// samples from the same engine means anything.
	SystemUsage uint64
	// OnlineCPUs is online_cpus, 0 when absent.
	OnlineCPUs uint32
	// PercpuUsage is cpu_usage.percpu_usage, nil when absent.
	PercpuUsage []uint64
}

// MemoryStats is the memory part of a Stats sample.
type MemoryStats struct {
	// Usage is memory_stats.usage.
	Usage uint64
	// Limit is memory_stats.limit. With no limit set an engine reports the
	// host's memory, not zero.
	Limit uint64
	// Stats is memory_stats.stats as reported, nil when absent or empty. A key
	// the engine reported at 0 is present with the value 0, and a key it did not
	// report is absent, so a caller can tell the two apart. Podman does not
	// report it, so it is nil there.
	Stats map[string]uint64
}

// NetworkIO is one interface's byte counts.
type NetworkIO struct{ RxBytes, TxBytes uint64 }

// BlockIOEntry is one entry of io_service_bytes_recursive.
type BlockIOEntry struct {
	Major, Minor uint64
	// Op is as the engine reports it, "read" and "write" or "Read" and
	// "Write".
	Op    string
	Value uint64
}

// Network is the normalized view of a container network across runtimes.
type Network struct {
	Name     string
	ID       string
	Driver   string
	Internal bool

	// Subnets are the network's IPAM subnet CIDRs. In the moby api types the
	// IPAM subnet is a netip.Prefix, so an empty or absent subnet decodes to the
	// zero Prefix and is skipped, while a malformed subnet now fails JSON
	// decoding of the whole NetworkList response inside the client, before core's
	// mapping runs (finding 1b): a single malformed subnet from the daemon fails
	// the whole ListNetworks call rather than dropping one entry. A well-formed
	// daemon response never triggers this.
	Subnets []netip.Prefix

	Labels map[string]string
}

// ContainerNetwork is one network a container is attached to, along with
// the IP addresses it holds on that network.
type ContainerNetwork struct {
	Name string
	ID   string
	IPs  []netip.Addr
}

// Port is one published host binding of a container port, as the runtime's
// inspect reports it.
//
// One Port is emitted per host binding, mirroring what inspect's
// NetworkSettings.Ports carries: a container port published to two host
// interfaces (a v4 0.0.0.0 binding and a v6 :: binding, say) yields two
// entries, and a container port that is exposed but not published to the host
// carries no binding and so contributes no Port at all. A consumer deciding
// whether a service is reachable from off-host reads HostPort together with
// HostIP: an empty or 0.0.0.0 HostIP means "every interface", a loopback
// HostIP (127.0.0.1 or ::1) means host-only.
type Port struct {
	// ContainerPort is the container-side port number, e.g. 80, read from the
	// inspect key. In the moby api types that key is a strongly-typed
	// network.Port, so a malformed key no longer yields 0 here: it fails JSON
	// decoding of the whole ContainerInspect response inside the client, before
	// core's mapping runs (the finding 1b whole-response-fail behavior, shared
	// with Network.Subnets). A well-formed engine response is therefore the only
	// case this mapping sees.
	ContainerPort int

	// HostPort is the host-side published port number the binding maps to. It
	// is 0 only when the binding carries no host port, which in practice does
	// not occur (an exposed-but-unpublished port has no binding and so yields
	// no Port at all).
	HostPort int

	// Protocol is the port's protocol, "tcp", "udp", or "sctp", read off the
	// inspect key's suffix.
	Protocol string

	// HostIP is the host interface the port is bound on, as inspect provides
	// it: an explicit address, "0.0.0.0"/"::" for all interfaces, or "" when the
	// binding is unbound. In the moby api types the binding's host address is a
	// netip.Addr, so an unbound binding carries the zero Addr, which core maps to
	// "" (not the literal "invalid IP" that netip.Addr{}.String() returns; this
	// is the finding 1a contract a reachability consumer relies on).
	HostIP string
}

// Container is the normalized view of a container across runtimes.
type Container struct {
	ID      string
	Name    string
	State   string // running, exited, paused, ...
	Labels  map[string]string
	Mounts  []Mount
	Project string // com.docker.compose.project, empty if not a compose service
	Service string // com.docker.compose.service, empty if not a compose service

	// Image is the container's image reference. Populated on both List and
	// Inspect.
	Image string

	// LogDriver is the effective logging driver, e.g. "json-file", "local",
	// "journald". Inspect-only (the list summary carries no HostConfig), and
	// empty when unknown.
	LogDriver string

	// Env holds the container's environment entries as KEY=VALUE strings.
	// Inspect-only. Core surfaces the raw slice: callers that only need the
	// names must split it themselves and must not log the values.
	Env []string

	// Health is the container health status when a HEALTHCHECK is defined,
	// e.g. "healthy", "unhealthy", "starting". Empty when the container has no
	// healthcheck. Inspect-only. A container with a healthcheck reads
	// "starting" until its first probe has run, with no probe log yet, on both
	// engines (Docker sends Log [] and Podman Log null, and both map to a nil
	// HealthLog), so "starting" with a nil HealthLog is the state before the
	// first probe, not the absence of a healthcheck. HealthLog carries the
	// probes themselves.
	Health string

	// HealthLog is the engine's State.Health.Log in the engine's order, oldest
	// first, so the last entry is the most recent probe. It is nil when the
	// container has no healthcheck or no probe has run yet, and a nil entry in
	// the engine's list is skipped. Inspect-only. The Output of each probe is
	// raw, neither trimmed nor cut, and the engine itself caps how many
	// entries it keeps.
	HealthLog []HealthProbe

	// StartedAt is when the container's main process last started, read off
	// State.StartedAt. It is the zero time.Time for a container that has never
	// run (the engine's 0001-01-01T00:00:00Z, or an empty value), so a consumer
	// asks "has it run" with StartedAt.IsZero(). A non-empty value that does
	// not parse as RFC 3339 fails Inspect with an error naming State.StartedAt
	// instead of reading as "never started". Inspect-only.
	StartedAt time.Time

	// StateError is the raw State.Error, empty when there is none. A container
	// whose start failed (a command that does not exist) reads State "created"
	// with a non-empty StateError. Podman writes start, attach and stop errors
	// into the same field, so the name is the field's, not "start".
	// Inspect-only.
	StateError string

	// AutoRemove reports whether the container was created to be removed when
	// it exits (docker run --rm), read off HostConfig.AutoRemove. Inspect-only,
	// and false when HostConfig is absent.
	AutoRemove bool

	// ExitCode is the exit code of the container's main process from its last
	// run, read off Docker's inspect State.ExitCode. It is 0 for a container
	// that is still running or that exited cleanly, so a consumer treating a
	// non-zero value as a failure must pair it with the State ("exited") or a
	// die event rather than reading it in isolation. Inspect-only.
	ExitCode int

	// OOMKilled reports whether the container's last exit was the kernel OOM
	// killer reaping it, read off Docker's inspect State.OOMKilled. Inspect-only.
	OOMKilled bool

	// RestartCount is how many times the runtime has restarted this container
	// under its restart policy, read off Docker's inspect RestartCount. A
	// consumer watching for a crash loop reads this alongside the start events
	// from Watch; core surfaces the count and leaves the loop policy to the
	// consumer. Inspect-only.
	RestartCount int

	// Networks lists the container's network attachments and the IP
	// addresses it holds on each. Unlike Image/LogDriver/Env/Health, the
	// list summary carries this data at no extra cost (it is already part
	// of the same API response), so Networks is populated on both List and
	// Inspect.
	Networks []ContainerNetwork

	// Ports lists the container's published host port bindings, one entry per
	// binding, read off Docker's inspect NetworkSettings.Ports. HostConfig is
	// not needed for these (the bindings live on NetworkSettings), but the
	// list summary's port view is thinner, so core populates Ports on Inspect
	// only and leaves it nil on List. It is nil when the container publishes
	// nothing. See Port for the per-binding shape and the reachability
	// interpretation of HostIP.
	Ports []Port

	// RestartPolicy is the container's configured restart policy name, e.g.
	// "no", "always", "unless-stopped", "on-failure", read off Docker's
	// inspect HostConfig.RestartPolicy.Name. Unlike RestartCount (a live
	// counter), this is the policy the container was created with. It is
	// Inspect-only (the list summary carries no HostConfig) and empty when
	// unknown. A consumer distinguishes a long-running service from a one-shot
	// job by reading this rather than inferring it from State.
	RestartPolicy string
}

// HealthProbe is one run of a container's healthcheck, read off an entry of
// State.Health.Log. Output is the probe's combined output exactly as the engine
// reports it.
type HealthProbe struct {
	Start    time.Time
	End      time.Time
	ExitCode int
	Output   string
}

// MountType distinguishes the kinds of mount a consumer cares about.
type MountType string

const (
	MountVolume MountType = "volume"
	MountBind   MountType = "bind"
	MountTmpfs  MountType = "tmpfs"
)

// Mount is one filesystem mount attached to a container.
type Mount struct {
	Type        MountType
	Name        string // named-volume name, empty for binds and tmpfs
	Source      string // host-side path, empty for tmpfs
	Destination string // container-side path
	ReadOnly    bool
}

// EventType is a container lifecycle transition.
type EventType string

const (
	EventStart   EventType = "start"
	EventStop    EventType = "stop"
	EventDie     EventType = "die"
	EventDestroy EventType = "destroy"

	// EventOOM is the kernel OOM killer reaping a container's main process,
	// from Docker's "oom" event action. It arrives on its own, ahead of the
	// "die" the reaped process then triggers, so a consumer that wants to
	// distinguish an out-of-memory kill from an ordinary non-zero exit keys on
	// this rather than inferring it from the die alone.
	EventOOM EventType = "oom"

	// EventHealthStatusHealthy and EventHealthStatusUnhealthy are a container's
	// healthcheck transitioning, from Docker's "health_status: healthy" and
	// "health_status: unhealthy" event actions. Docker emits one only when the
	// aggregated health state changes, not on every probe, so each event is an
	// edge a consumer can act on directly. The bare "health_status" action
	// (with no healthy/unhealthy suffix) is not one of these and is not
	// surfaced.
	EventHealthStatusHealthy   EventType = "health_status: healthy"
	EventHealthStatusUnhealthy EventType = "health_status: unhealthy"
)

// Event is a single lifecycle change on the socket.
type Event struct {
	Type   EventType
	ID     string
	Name   string
	Labels map[string]string
}

// ExecSpec describes a command to run inside a container.
type ExecSpec struct {
	Cmd  []string
	User string // empty means the container's default user

	// Stdin, when non-nil, is attached to the command's standard input and
	// copied to completion, after which the write side is closed so the
	// command sees EOF. It is nil for the common case (a quiesce or a
	// dump-producing command that reads nothing on stdin); a stream-restore
	// sets it to pipe a backup dump into the restoring process. When nil, Exec
	// behaves exactly as it always has, so this field is backward compatible
	// with every existing caller.
	Stdin io.Reader

	// CombinedOutput, when true, makes ExecHandle.Stdout carry the command's
	// standard output and standard error interleaved, in the order the engine's
	// frames arrive, and Wait's error on a non-zero exit then carries no
	// stderr text. When false, which is the zero value, Exec behaves exactly as
	// it always has: Stdout is standard output only and standard error goes
	// into Wait's error.
	CombinedOutput bool
}

// ExecHandle is a running exec. The caller reads Stdout to completion, then
// calls Wait to learn the exit code. Unless ExecSpec.CombinedOutput was set,
// Stderr is captured separately and returned in the error Wait gives on a
// non-zero exit. With CombinedOutput, Stderr is interleaved into Stdout and
// that error carries no stderr text.
type ExecHandle struct {
	Stdout io.Reader
	Wait   func() (exitCode int, err error)
}
