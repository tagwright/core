#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# Runs core's live Podman tests, TestProvisionerPodmanRoundTrip and
# TestEngineReadsPodmanLive, against a throwaway rootful Podman.
#
# It stands up lib.sh's nested Podman, which starts through
# CORE_ITEST_PODMAN_START (without it a stats call on a container there is a
# 500, because the image turns container cgroups off). It builds the test image
# from Dockerfile.itest and runs the test binary in a container that mounts the
# Podman socket volume at /run/podman, where NewPodman finds podman.sock.
#
# Podman schedules healthcheck probes with systemd timers, and the nested
# Podman has no systemd, so no probe runs on its own there. For the life of the
# tests a ticker inside the Podman engine runs `podman healthcheck run` once a
# second on every running container labelled com.tagwright.core.itest.health=1.
# It runs in the engine's container, so it ends when teardown removes that.
#
# The tests run with CORE_ITEST_REQUIRE=1, so an engine they cannot reach fails
# them rather than skipping them, and the script fails unless the saved log
# holds a `--- PASS:` line for each of the two tests. Every container, volume
# and image it creates is removed on exit, success or failure. It never talks
# to any other engine.
#
# Usage: test/integration/run-podman.sh

set -euo pipefail

HARNESS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HARNESS_DIR/../.." && pwd)"

# shellcheck source=lib.sh
source "$HARNESS_DIR/lib.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: test/integration/run-podman.sh" >&2
  exit 2
fi

# What the ticker runs inside the Podman engine.
PROBE_TICKER='while :; do
  for c in $(podman ps -q --filter label=com.tagwright.core.itest.health=1); do
    podman healthcheck run "$c" >/dev/null 2>&1 || :
  done
  sleep 1
done'

itest_install_trap

itest_podman_up
itest_log "starting the healthcheck probe ticker in $CORE_ITEST_PODMAN"
docker exec -d "$CORE_ITEST_PODMAN" sh -c "$PROBE_TICKER"
itest_build_test_image "$REPO_ROOT"
itest_run_tests "$CORE_ITEST_PODMAN_SOCK_VOL" /run/podman ProvisionerPodmanRoundTrip EngineReadsPodmanLive
