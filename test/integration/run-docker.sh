#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# Runs core's live Docker tests, TestProvisionerDockerRoundTrip and
# TestEngineReadsDockerLive, against a throwaway Docker engine.
#
# It stands up lib.sh's dind, builds the test image from Dockerfile.itest and
# runs the test binary in a container that mounts the dind's socket volume at
# /var/run. The socket lands at /var/run/docker.sock with DOCKER_HOST unset, so
# the tests reach the engine through NewDocker. (The self-hosted CI leg reaches
# its runner's dind through NewDockerFromEnv instead.)
#
# The tests run with CORE_ITEST_REQUIRE=1, so an engine they cannot reach fails
# them rather than skipping them, and the script fails unless the saved log
# holds a `--- PASS:` line for each of the two tests. Every container, volume
# and image it creates is removed on exit, success or failure. It never talks
# to any other engine.
#
# Usage: test/integration/run-docker.sh

set -euo pipefail

HARNESS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HARNESS_DIR/../.." && pwd)"

# shellcheck source=lib.sh
source "$HARNESS_DIR/lib.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: test/integration/run-docker.sh" >&2
  exit 2
fi

itest_install_trap

itest_dind_up
itest_build_test_image "$REPO_ROOT"
itest_run_tests "$CORE_ITEST_DIND_SOCK_VOL" /var/run ProvisionerDockerRoundTrip EngineReadsDockerLive
