// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"fmt"

	"github.com/moby/moby/client"
)

// Compose label keys Docker attaches to a container that a compose file
// brought up. Their presence (and value) is how a consumer recovers the
// project/service grouping without parsing any compose YAML itself.
const (
	composeProjectLabel = "com.docker.compose.project"
	composeServiceLabel = "com.docker.compose.service"
)

// defaultDockerSocket is the conventional Docker Engine API socket path,
// used when NewDocker is called with an empty socket argument.
const defaultDockerSocket = "/var/run/docker.sock"

// DockerRuntime is the Docker adapter for Runtime. It talks to the Docker
// Engine API over the socket a consumer mounts read-only, using the request and
// mapping machinery in engine.go that it shares with PodmanRuntime.
//
// The client is created lazily on first use and cached, so constructing a
// DockerRuntime never touches the socket: nothing fails until a method that
// actually needs the daemon is called.
type DockerRuntime struct {
	*engineClient
}

// NewDocker returns a Docker adapter bound to the given API socket path. An
// empty socket resolves to the conventional /var/run/docker.sock, matching
// what a consumer means by "empty uses the runtime default" and mirroring
// NewPodman's own empty-socket handling. A non-empty socket is used verbatim,
// exactly as before, so this never builds a bare "unix://" the moby client
// cannot parse.
func NewDocker(socket string) *DockerRuntime {
	if socket == "" {
		socket = defaultDockerSocket
	}
	return &DockerRuntime{engineClient: &engineClient{
		engine:   "docker",
		socket:   socket,
		identity: dockerComposeIdentity,
	}}
}

// NewDockerFromEnv returns a Docker adapter configured from the environment,
// the way the docker CLI and docker-py's from_env are. It reads DOCKER_HOST,
// DOCKER_TLS_VERIFY, DOCKER_CERT_PATH (which holds ca.pem, cert.pem and
// key.pem) and DOCKER_API_VERSION once, at construction, through the moby
// client's own environment handling, and touches no network. The client it
// builds serves every later call, including calls after Close, so changing the
// environment afterwards has no effect. With every variable unset it reaches
// /var/run/docker.sock, as NewDocker("") does.
//
// A malformed DOCKER_HOST, an unparseable DOCKER_API_VERSION or an unreadable
// certificate directory returns a nil runtime and an error starting
// "runtime/docker: new client from environment:". An engine that cannot be reached is not an error here: it
// surfaces on the first call that needs it.
//
// core does not set these variables and does not change how the moby client
// reads them. DOCKER_CERT_PATH without DOCKER_TLS_VERIFY presents the client
// certificate but does not verify the server. DOCKER_TLS_VERIFY without
// DOCKER_CERT_PATH configures no TLS at all. Set both for a verified TLS host.
// DOCKER_API_VERSION pins the API version and turns negotiation off.
func NewDockerFromEnv() (*DockerRuntime, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, fmt.Errorf("runtime/docker: new client from environment: %w", err)
	}
	return &DockerRuntime{engineClient: &engineClient{
		engine:   "docker",
		identity: dockerComposeIdentity,
		prebuilt: cli,
	}}, nil
}

// compile-time assertion that the adapter satisfies the interface.
var _ Runtime = (*DockerRuntime)(nil)

// compile-time assertion that the adapter also satisfies the optional
// NetworkInspector capability, via engineClient.ListNetworks.
var _ NetworkInspector = (*DockerRuntime)(nil)

// compile-time assertion that the adapter also satisfies the optional
// Provisioner capability, via the create/remove methods on engineClient
// (provision.go). This is the surface a consumer's verify or restore flow
// drives to stand up and tear down a throwaway restore sandbox.
var _ Provisioner = (*DockerRuntime)(nil)

// compile-time assertion that the adapter also satisfies the optional
// StatsReader capability, via engineClient.Stats.
var _ StatsReader = (*DockerRuntime)(nil)

// compile-time assertion that the adapter also satisfies the optional
// VersionReader capability, via engineClient.Version.
var _ VersionReader = (*DockerRuntime)(nil)

// dockerComposeIdentity resolves compose project/service names from
// Docker's own com.docker.compose.* labels.
func dockerComposeIdentity(labels map[string]string) (project, service string) {
	return labels[composeProjectLabel], labels[composeServiceLabel]
}
