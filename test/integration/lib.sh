# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# Shared stand-up and tear-down for core's live harness. It runs two throwaway
# engines and never talks to any other:
#
#   - a Docker engine: a privileged docker:dind running dockerd on a plain unix
#     socket (DOCKER_TLS_CERTDIR empty, no TCP listener), its /var/run on the
#     core-itest-dind-sock volume, so the socket is docker.sock at that volume's
#     root.
#   - a Podman engine: a privileged quay.io/podman/stable run as the image's root
#     user, so rootful, serving `podman system service --time=0` on podman.sock
#     at the root of the core-itest-podman-sock volume. Its containers get
#     Podman's own defaults, a bridge network and a cgroup each, rather than the
#     image's nesting shortcuts (see CORE_ITEST_PODMAN_START).
#
# The fixture containers live inside those two engines, so tearing the engines
# down removes them too. Requests reach the sockets from a pinned curl helper
# that mounts both socket volumes, because a script may itself run in a
# container whose filesystem the host engine cannot see.
#
# Every object here is named core-itest-*, every volume carries the reap label,
# and every host container carries the label that keeps it out of the suite's
# own monitoring plus a memory cap. Only the two engines run privileged.
#
# Sourced, never executed. The sourcing script calls itest_install_trap first,
# then the stand-up functions it needs.

# Images, pinned by digest, with the version each digest was pulled as.
# Docker Engine 29.10.1:
CORE_ITEST_DIND_IMAGE='docker:29.10.1-dind@sha256:788c403e819858c41171119a6fa32ac79431d3ea5b50596a9712a5a7db5a1679'
# Podman 5.8.4:
CORE_ITEST_PODMAN_IMAGE='quay.io/podman/stable:v5.8.4@sha256:3c99be9108dacd2b25d2f343c91386abd14a5ceaca68aa3e8d7f6ee2ebd50a16'
# curl 8.23.0:
CORE_ITEST_CURL_IMAGE='curlimages/curl:8.23.0@sha256:3fb7e13e5d179a845c97d78204f3f1064d1907037f26a3ebf91710571151fd93'
# jq 1.8.2 (keeps number literals as written, so large counters survive):
CORE_ITEST_JQ_IMAGE='ghcr.io/jqlang/jq:1.8.2@sha256:b9c68867e5766576263a222e91db3de422d802069c7af70440e667a95344e486'

# Host objects.
CORE_ITEST_DIND=core-itest-dind
CORE_ITEST_DIND_SOCK_VOL=core-itest-dind-sock
CORE_ITEST_DIND_DATA_VOL=core-itest-dind-data
CORE_ITEST_PODMAN=core-itest-podman
CORE_ITEST_PODMAN_SOCK_VOL=core-itest-podman-sock
CORE_ITEST_PODMAN_DATA_VOL=core-itest-podman-data
# The Podman image declares this path a VOLUME too. A named volume over it
# keeps Docker from making an unlabelled anonymous one. Rootful Podman keeps its
# storage under /var/lib/containers instead.
CORE_ITEST_PODMAN_HOME_VOL=core-itest-podman-home
CORE_ITEST_CURL=core-itest-curl

# What the Podman engine runs. The image's /etc/containers/containers.conf puts
# every container in the engine's own network, cgroup, IPC, UTS and user
# namespaces and turns container cgroups off (cgroups="disabled"), so a
# container there has no cgroup and its stats call fails. Deleting those lines
# leaves the image's [engine] settings (cgroupfs, file events, crun) and its log
# driver, and gives containers Podman's defaults, as on a rootful Podman host.
# On cgroup v2 a cgroup hands controllers to its children only once it holds no
# processes, so the start moves this container's processes into a child cgroup
# and enables every controller below the root, the step the dind image takes
# for dockerd.
CORE_ITEST_PODMAN_START='set -e
sed -i -E "/^[[:space:]]*(netns|userns|ipcns|utsns|cgroupns|cgroups)[[:space:]]*=/d" /etc/containers/containers.conf
mkdir -p /sys/fs/cgroup/init
xargs -rn1 < /sys/fs/cgroup/cgroup.procs > /sys/fs/cgroup/init/cgroup.procs || :
sed -e "s/ / +/g" -e "s/^/+/" < /sys/fs/cgroup/cgroup.controllers > /sys/fs/cgroup/cgroup.subtree_control
exec podman system service --time=0 unix:///run/podman/podman.sock'

# Where the curl helper sees each socket.
CORE_ITEST_DIND_SOCKET=/sock/docker/docker.sock
CORE_ITEST_PODMAN_SOCKET=/sock/podman/podman.sock

# Flags every host container carries.
CORE_ITEST_RUN_FLAGS=(--label autogatus.enable=false --label com.tagwright.core.itest=1 --memory 4g --memory-swap 4g)

# The image the live tests run in, built from Dockerfile.itest, and the
# container that runs them.
CORE_ITEST_TEST_IMAGE=core-itest-runtime:local
CORE_ITEST_RUNNER=core-itest-runner

# What this run created, so teardown removes exactly that and nothing else.
CORE_ITEST_CREATED_CONTAINERS=()
CORE_ITEST_CREATED_VOLUMES=()
CORE_ITEST_CREATED_IMAGES=()
# Local scratch directories the sourcing script registers for removal.
CORE_ITEST_TMP_DIRS=()

itest_log() { printf '\n=== %s ===\n' "$1" >&2; }
itest_die() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }

# itest_teardown removes every container, then every volume, then every image
# this run created. It runs on EXIT, success or failure.
itest_teardown() {
  local status=$?
  local c v d i
  for d in "${CORE_ITEST_TMP_DIRS[@]}"; do
    rm -rf "$d"
  done
  if [ "${#CORE_ITEST_CREATED_CONTAINERS[@]}" -gt 0 ] || [ "${#CORE_ITEST_CREATED_VOLUMES[@]}" -gt 0 ] ||
    [ "${#CORE_ITEST_CREATED_IMAGES[@]}" -gt 0 ]; then
    itest_log "teardown"
  fi
  for c in "${CORE_ITEST_CREATED_CONTAINERS[@]}"; do
    docker rm -f -v "$c" >/dev/null 2>&1 || true
  done
  for v in "${CORE_ITEST_CREATED_VOLUMES[@]}"; do
    docker volume rm -f "$v" >/dev/null 2>&1 || true
  done
  for i in "${CORE_ITEST_CREATED_IMAGES[@]}"; do
    docker image rm -f "$i" >/dev/null 2>&1 || true
  done
  for i in "${CORE_ITEST_CREATED_IMAGES[@]}"; do
    if docker image inspect "$i" >/dev/null 2>&1; then
      printf 'teardown: image %s is still present\n' "$i" >&2
      status=1
    fi
  done
  for c in "${CORE_ITEST_CREATED_CONTAINERS[@]}"; do
    if docker container inspect "$c" >/dev/null 2>&1; then
      printf 'teardown: container %s is still present\n' "$c" >&2
      status=1
    fi
  done
  for v in "${CORE_ITEST_CREATED_VOLUMES[@]}"; do
    if docker volume inspect "$v" >/dev/null 2>&1; then
      printf 'teardown: volume %s is still present\n' "$v" >&2
      status=1
    fi
  done
  exit "$status"
}

itest_install_trap() {
  trap itest_teardown EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

# itest_fresh_container NAME refuses to reuse a name: a leftover from an
# earlier run is removed only if it carries the core itest label.
itest_fresh_container() {
  local name=$1 label
  if docker container inspect "$name" >/dev/null 2>&1; then
    label=$(docker container inspect --format '{{index .Config.Labels "com.tagwright.core.itest"}}' "$name")
    [ "$label" = 1 ] || itest_die "container $name exists and is not a core itest object; refusing to touch it"
    docker rm -f -v "$name" >/dev/null
  fi
}

# itest_fresh_image NAME refuses to reuse an image name the same way: a
# leftover is removed only if it carries the core itest label.
itest_fresh_image() {
  local name=$1 label
  if docker image inspect "$name" >/dev/null 2>&1; then
    label=$(docker image inspect --format '{{index .Config.Labels "com.tagwright.core.itest"}}' "$name")
    [ "$label" = 1 ] || itest_die "image $name exists and is not a core itest object; refusing to touch it"
    docker image rm -f "$name" >/dev/null
  fi
}

# itest_volume NAME creates a fresh labelled volume and records it for teardown.
itest_volume() {
  local name=$1 label
  if docker volume inspect "$name" >/dev/null 2>&1; then
    label=$(docker volume inspect --format '{{index .Labels "com.tagwright.core.itest"}}' "$name")
    [ "$label" = 1 ] || itest_die "volume $name exists and is not a core itest object; refusing to touch it"
    docker volume rm -f "$name" >/dev/null
  fi
  docker volume create --label org.techgaud.reap=ttl --label com.tagwright.core.itest=1 "$name" >/dev/null
  CORE_ITEST_CREATED_VOLUMES+=("$name")
}

# itest_wait WHAT SECONDS CMD... retries CMD once a second until it succeeds.
itest_wait() {
  local what=$1 secs=$2 i
  shift 2
  for i in $(seq 1 "$secs"); do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  itest_die "$what not ready after ${secs}s"
}

itest_dind_up() {
  itest_log "standing up the Docker engine ($CORE_ITEST_DIND)"
  itest_fresh_container "$CORE_ITEST_DIND"
  itest_volume "$CORE_ITEST_DIND_SOCK_VOL"
  itest_volume "$CORE_ITEST_DIND_DATA_VOL"
  CORE_ITEST_CREATED_CONTAINERS=("$CORE_ITEST_DIND" "${CORE_ITEST_CREATED_CONTAINERS[@]}")
  docker run -d --name "$CORE_ITEST_DIND" --privileged \
    "${CORE_ITEST_RUN_FLAGS[@]}" \
    -e DOCKER_TLS_CERTDIR= \
    -v "$CORE_ITEST_DIND_SOCK_VOL":/var/run \
    -v "$CORE_ITEST_DIND_DATA_VOL":/var/lib/docker \
    "$CORE_ITEST_DIND_IMAGE" \
    dockerd --host=unix:///var/run/docker.sock >/dev/null
  itest_wait "dockerd in $CORE_ITEST_DIND" 90 docker exec "$CORE_ITEST_DIND" docker version
}

itest_podman_up() {
  itest_log "standing up the rootful Podman engine ($CORE_ITEST_PODMAN)"
  itest_fresh_container "$CORE_ITEST_PODMAN"
  itest_volume "$CORE_ITEST_PODMAN_SOCK_VOL"
  itest_volume "$CORE_ITEST_PODMAN_DATA_VOL"
  itest_volume "$CORE_ITEST_PODMAN_HOME_VOL"
  CORE_ITEST_CREATED_CONTAINERS=("$CORE_ITEST_PODMAN" "${CORE_ITEST_CREATED_CONTAINERS[@]}")
  docker run -d --name "$CORE_ITEST_PODMAN" --privileged --init --user root \
    "${CORE_ITEST_RUN_FLAGS[@]}" \
    -v "$CORE_ITEST_PODMAN_SOCK_VOL":/run/podman \
    -v "$CORE_ITEST_PODMAN_DATA_VOL":/var/lib/containers \
    -v "$CORE_ITEST_PODMAN_HOME_VOL":/home/podman/.local/share/containers \
    --entrypoint sh \
    "$CORE_ITEST_PODMAN_IMAGE" \
    -c "$CORE_ITEST_PODMAN_START" >/dev/null
  itest_wait "podman service in $CORE_ITEST_PODMAN" 180 \
    docker exec "$CORE_ITEST_PODMAN" podman --url unix:///run/podman/podman.sock version
}

# itest_curl_up starts the request helper with whichever socket volumes exist.
itest_curl_up() {
  local mounts=()
  itest_log "starting the request helper ($CORE_ITEST_CURL)"
  itest_fresh_container "$CORE_ITEST_CURL"
  if docker volume inspect "$CORE_ITEST_DIND_SOCK_VOL" >/dev/null 2>&1; then
    mounts+=(-v "$CORE_ITEST_DIND_SOCK_VOL":/sock/docker:ro)
  fi
  if docker volume inspect "$CORE_ITEST_PODMAN_SOCK_VOL" >/dev/null 2>&1; then
    mounts+=(-v "$CORE_ITEST_PODMAN_SOCK_VOL":/sock/podman:ro)
  fi
  CORE_ITEST_CREATED_CONTAINERS=("$CORE_ITEST_CURL" "${CORE_ITEST_CREATED_CONTAINERS[@]}")
  docker run -d --name "$CORE_ITEST_CURL" --init --network none --user 0:0 \
    "${CORE_ITEST_RUN_FLAGS[@]}" \
    "${mounts[@]}" \
    --entrypoint sleep \
    "$CORE_ITEST_CURL_IMAGE" 86400 >/dev/null
}

# itest_jq runs the pinned jq with stdin and stdout passed through.
itest_jq() {
  docker run --rm -i --network none "${CORE_ITEST_RUN_FLAGS[@]}" "$CORE_ITEST_JQ_IMAGE" "$@"
}

# itest_build_test_image REPO_ROOT builds the image the live tests run in from
# Dockerfile.itest. The build context is a tar of the module (go.mod, go.sum,
# runtime/) and the Dockerfile, sent over the engine API, so the build works on
# an engine that cannot see this checkout and takes nothing else from the work
# tree.
itest_build_test_image() {
  local root=$1
  itest_log "building the test image ($CORE_ITEST_TEST_IMAGE)"
  itest_fresh_image "$CORE_ITEST_TEST_IMAGE"
  CORE_ITEST_CREATED_IMAGES+=("$CORE_ITEST_TEST_IMAGE")
  tar -C "$root" -cf - go.mod go.sum runtime test/integration/Dockerfile.itest |
    docker build -q --label com.tagwright.core.itest=1 \
      -f test/integration/Dockerfile.itest -t "$CORE_ITEST_TEST_IMAGE" - >/dev/null
}

# itest_run_tests VOLUME MOUNTPOINT TEST... runs the named tests from the test
# image, with the engine's socket volume mounted read-only at MOUNTPOINT and
# CORE_ITEST_REQUIRE=1, so an engine the tests cannot reach fails them. The
# container has no network: it reaches the engine through the socket alone. The
# log goes to the terminal and to a file, and the run fails unless the tests
# exited 0 and the file holds a `--- PASS:` line for every named test.
itest_run_tests() {
  local vol=$1 dest=$2
  shift 2
  local names dir log status t missing=0
  names=$(IFS='|'; printf '%s' "$*")
  dir=$(mktemp -d)
  CORE_ITEST_TMP_DIRS+=("$dir")
  log="$dir/go-test.log"

  itest_log "running ^Test($names)\$ against $vol"
  itest_fresh_container "$CORE_ITEST_RUNNER"
  CORE_ITEST_CREATED_CONTAINERS=("$CORE_ITEST_RUNNER" "${CORE_ITEST_CREATED_CONTAINERS[@]}")
  set +e
  docker run --rm --name "$CORE_ITEST_RUNNER" --network none \
    "${CORE_ITEST_RUN_FLAGS[@]}" \
    -v "$vol":"$dest":ro \
    -e CORE_ITEST_REQUIRE=1 \
    "$CORE_ITEST_TEST_IMAGE" \
    -test.v -test.count=1 -test.timeout=8m -test.run "^Test($names)\$" 2>&1 | tee "$log"
  status=${PIPESTATUS[0]}
  set -e

  itest_log "checking the log for a PASS line per test"
  for t in "$@"; do
    if grep -E "^--- PASS: Test$t \(" "$log" >/dev/null; then
      printf 'found: --- PASS: Test%s\n' "$t" >&2
    else
      printf 'missing: --- PASS: Test%s\n' "$t" >&2
      missing=1
    fi
  done
  [ "$status" -eq 0 ] || itest_die "the tests exited $status"
  [ "$missing" -eq 0 ] || itest_die "a named test has no PASS line"
  itest_log "PASS: every named test passed"
}
