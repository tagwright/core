// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"fmt"
	"os"
	"path/filepath"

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
// core does not set these variables. DOCKER_CERT_PATH without
// DOCKER_TLS_VERIFY presents the client certificate but does not verify the
// server, as the moby client does. DOCKER_TLS_VERIFY set and non-empty with
// DOCKER_CERT_PATH unset or empty uses <home>/.docker as the certificate
// directory, as the docker CLI and docker-py do (the moby client would
// configure no TLS at all there). The home directory comes from
// os.UserHomeDir. If it cannot be found, or ca.pem, cert.pem or key.pem is
// missing from that directory, construction fails with an error naming the
// path and saying to set DOCKER_CERT_PATH. It never falls through to plain
// HTTP. DOCKER_API_VERSION pins the API version and turns negotiation off.
func NewDockerFromEnv() (*DockerRuntime, error) {
	opts := []client.Opt{client.FromEnv}
	if os.Getenv(client.EnvTLSVerify) != "" && os.Getenv(client.EnvOverrideCertPath) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("runtime/docker: new client from environment: %s is set but %s is not, and the home directory for the default certificate path is unknown (set %s): %w",
				client.EnvTLSVerify, client.EnvOverrideCertPath, client.EnvOverrideCertPath, err)
		}
		dir := filepath.Join(home, ".docker")
		for _, f := range []string{"ca.pem", "cert.pem", "key.pem"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				return nil, fmt.Errorf("runtime/docker: new client from environment: %s is set but %s is not, and the default certificate path %s is unusable (set %s): %w",
					client.EnvTLSVerify, client.EnvOverrideCertPath, dir, client.EnvOverrideCertPath, err)
			}
		}
		opts = append(opts, client.WithTLSClientConfig(
			filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")))
	}
	cli, err := client.New(opts...)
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
