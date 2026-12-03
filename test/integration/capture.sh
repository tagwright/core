#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 techgaud
#
# Re-captures core's real-engine fixtures into runtime/testdata/ and writes
# runtime/testdata/PROVENANCE.txt.
#
# It stands up the throwaway Docker and rootful Podman engines from lib.sh,
# creates the same fixture containers in each through the engine API, and saves
# each raw response the moby client would decode. Requests go to the API version
# the moby client negotiates: the engine's ping Api-Version, capped at the
# client's MaxAPIVersion. Every container, volume and engine it starts is
# removed on exit, success or failure. It never talks to any other engine.
#
# The fixture containers, all from alpine:3.20 and labelled
# com.tagwright.core.itest=1:
#
#   core-itest-running         writes and fsyncs 8 MiB, then sleeps, so its
#                              stats have file-backed memory and, where the
#                              engine counts it, block io to report
#   core-itest-created         created, never started
#   core-itest-failedstart     its command does not exist, so its start fails
#   core-itest-health          a 1s healthcheck that always fails with known
#                              output, retries 1, captured after a probe
#   core-itest-health-pending  the same check every hour, captured before its
#                              first probe
#   core-itest-autoremove      a sleeper created with HostConfig.AutoRemove
#   core-itest-stopped         a sleeper started, then stopped
#
# Podman schedules healthchecks with systemd timers, and its container here has
# no systemd. The script watches the 1s check for ten seconds, records whether a
# probe ran on its own, and when none did it runs one with
# `podman healthcheck run` inside the Podman engine.
#
# Each body is re-indented by jq, with number literals kept as sent. Two edits
# keep host details out of a public repo: every KernelVersion in a version
# response reads "redacted", and the /info responses are saved as projections
# of the keys that show the cgroup version and the rootful mode.
#
# Usage: test/integration/capture.sh

set -euo pipefail

HARNESS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HARNESS_DIR/../.." && pwd)"
TESTDATA="$REPO_ROOT/runtime/testdata"

# shellcheck source=lib.sh
source "$HARNESS_DIR/lib.sh"

if [ "$#" -ne 0 ]; then
  echo "usage: test/integration/capture.sh" >&2
  exit 2
fi

# The moby client's highest API version (client/v0.6.0, MaxAPIVersion). It
# never asks an engine for more than this.
CLIENT_MAX_API=1.56

FIXTURE_IMAGE=alpine
FIXTURE_TAG=3.20
LABEL=com.tagwright.core.itest
MISSING=core-itest-missing
PROBE_OUTPUT=core-itest-probe-output
# How long to watch for a healthcheck probe that runs on its own: ten intervals.
PROBE_WATCH_SECONDS=10

WORK="$(mktemp -d)"
# Fixtures land here first and move into runtime/testdata only when the whole
# capture has succeeded, so a failed run leaves the committed set untouched.
OUT="$WORK/out"
mkdir "$OUT"
PROVENANCE_BODY="$WORK/provenance-body"
: >"$PROVENANCE_BODY"
CAPTURED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
CAPTURED_DAY="${CAPTURED_AT%%T*}"

CORE_ITEST_TMP_DIRS+=("$WORK")
itest_install_trap

# --- request helpers ----------------------------------------------------------

socket_for() {
  case "$1" in
    docker) echo "$CORE_ITEST_DIND_SOCKET" ;;
    podman) echo "$CORE_ITEST_PODMAN_SOCKET" ;;
    *) itest_die "unknown engine $1" ;;
  esac
}

# api ENGINE METHOD PATH [JSON]: sends one request, leaves the body in
# $WORK/body and sets API_CODE, API_TYPE and API_SECONDS.
api() {
  local engine=$1 method=$2 path=$3 body=${4-}
  local args=(-sS --unix-socket "$(socket_for "$engine")" -X "$method"
    -w '\n%{http_code} %{time_total} %{content_type}')
  if [ -n "$body" ]; then
    args+=(-H 'Content-Type: application/json' --data-binary @-)
  fi
  local out meta
  out=$(printf '%s' "$body" | docker exec -i "$CORE_ITEST_CURL" curl "${args[@]}" "http://localhost$path")
  meta=${out##*$'\n'}
  printf '%s' "${out%$'\n'*}" >"$WORK/body"
  API_CODE=${meta%% *}
  meta=${meta#* }
  API_SECONDS=${meta%% *}
  API_TYPE=${meta#* }
  API_REQUEST="$method $path"
}

# api_ok ENGINE METHOD PATH [JSON]: api, failing unless the status is 2xx.
api_ok() {
  api "$@"
  case "$API_CODE" in
    2??) ;;
    *) itest_die "$API_REQUEST on $1 returned $API_CODE: $(head -c 400 "$WORK/body")" ;;
  esac
}

# negotiate ENGINE: prints the version the moby client would settle on.
negotiate() {
  local headers server
  headers=$(docker exec "$CORE_ITEST_CURL" curl -sS --unix-socket "$(socket_for "$1")" -D - -o /dev/null http://localhost/_ping)
  server=$(printf '%s\n' "$headers" | tr -d '\r' | sed -n 's/^[Aa][Pp][Ii]-[Vv]ersion: *//p' | head -1)
  [ -n "$server" ] || itest_die "$1: /_ping carried no Api-Version header"
  if [ "${server%%.*}" -lt "${CLIENT_MAX_API%%.*}" ] ||
    { [ "${server%%.*}" -eq "${CLIENT_MAX_API%%.*}" ] && [ "${server#*.}" -le "${CLIENT_MAX_API#*.}" ]; }; then
    echo "$server"
  else
    echo "$CLIENT_MAX_API"
  fi
}

# --- fixture helpers ----------------------------------------------------------

# save FILE [JQ]: writes the last body to runtime/testdata/FILE through jq.
save() {
  local file=$1 filter=${2:-.}
  itest_jq "$filter" <"$WORK/body" >"$OUT/$file" || itest_die "$file: body is not JSON: $(head -c 400 "$WORK/body")"
  [ -s "$OUT/$file" ] || itest_die "$file: the engine sent an empty body"
  SAVED_FILE=$file
}

# expect JQ WHAT: the saved fixture must satisfy JQ, the state the script set up.
expect() {
  itest_jq -e "$1" <"$OUT/$SAVED_FILE" >/dev/null || itest_die "$SAVED_FILE: expected $2"
}

# record ENGINE OBSERVED: writes the PROVENANCE entry for the last saved fixture.
record() {
  local engine=$1 observed=$2 header
  header="engine_header_$engine"
  {
    printf '%s\n' "$SAVED_FILE"
    printf '  engine: %s, captured %s by test/integration/capture.sh\n' "${!header}" "$CAPTURED_DAY"
    printf '  request: %s -> %s %s (%ss)\n' "$API_REQUEST" "$API_CODE" "${API_TYPE:-no content type}" "$API_SECONDS"
    printf '  observed: %s\n' "$observed"
  } >>"$PROVENANCE_BODY"
}

# observe JQ: prints JQ's one-line summary of the saved fixture.
observe() {
  itest_jq -r "$1" <"$OUT/$SAVED_FILE"
}

INSPECT_SUMMARY='"State.Status=\(.State.Status) State.StartedAt=\(.State.StartedAt|tojson) State.Error=\(.State.Error|tojson) State.ExitCode=\(.State.ExitCode) Health=\(if .State.Health == null then "absent" else "{Status=\(.State.Health.Status|tojson) Log=\(.State.Health.Log|if . == null then "null" else "\(length) entries" end)}" end) HostConfig.AutoRemove=\(.HostConfig.AutoRemove)"'
PROBE_SUMMARY='"last probe: " + (.State.Health.Log[-1] | "ExitCode=\(.ExitCode) Output=\(.Output|tojson) Start=\(.Start) End=\(.End)")'
STATS_SUMMARY='"read=\(.read) preread=\(.preread|tojson) cpu_usage.total_usage=\(.cpu_stats.cpu_usage.total_usage) system_cpu_usage=\(.cpu_stats.system_cpu_usage|tojson) online_cpus=\(.cpu_stats.online_cpus|tojson) percpu_usage=\(.cpu_stats.cpu_usage.percpu_usage|if . == null then "absent" else "\(length) entries" end) memory_stats.usage=\(.memory_stats.usage|tojson) memory_stats.limit=\(.memory_stats.limit|tojson) memory_stats.stats=\(.memory_stats|if has("stats") then (.stats|if . == null then "null" else "keys \(keys|map(select(. == "inactive_file" or . == "cache"))|tojson) of \(keys|length)" end) else "absent" end) precpu_stats=\(.precpu_stats|tojson) networks=\(.networks|if . == null then "absent" else (keys|tojson) end) blkio io_service_bytes_recursive=\(.blkio_stats.io_service_bytes_recursive|if . == null then "null" else (map(.op)|tojson) end)"'
ERROR_SUMMARY='"message=\(.message|tojson)"'

# --- the capture, per engine --------------------------------------------------

create() {
  local engine=$1 name=$2 json=$3
  api_ok "$engine" POST "/v$API/containers/create?name=$name" "$json"
}

sleeper_cmd='"Cmd":["sleep","3600"]'
labels="\"Labels\":{\"$LABEL\":\"1\"}"
health_labels="\"Labels\":{\"$LABEL\":\"1\",\"$LABEL.health\":\"1\"}"
health_test="\"Test\":[\"CMD-SHELL\",\"echo $PROBE_OUTPUT; exit 1\"]"

capture_engine() {
  local engine=$1 version_header cgroup rootful

  itest_log "$engine: negotiating"
  API=$(negotiate "$engine")

  # /version and /info first, so every PROVENANCE entry can name them.
  api_ok "$engine" GET "/v$API/version"
  save "${engine}_version.json" 'walk(if type == "object" and has("KernelVersion") then .KernelVersion = "redacted" else . end)'
  version_header=$(observe '"\(.Version), \(if .Platform.Name | test("Docker") then "" else "compat " end)API \(.ApiVersion) (min \(.MinAPIVersion))"')
  local version_req="$API_REQUEST" version_code="$API_CODE" version_type="$API_TYPE" version_secs="$API_SECONDS"

  api_ok "$engine" GET "/v$API/info"
  save "${engine}_info.json" '{ServerVersion, CgroupVersion, CgroupDriver, SecurityOptions}'
  cgroup=$(observe '"v\(.CgroupVersion) (\(.CgroupDriver))"')
  rootful=$(observe 'if any(.SecurityOptions[]; startswith("name=rootless")) then "rootless" else "rootful" end')
  local info_req="$API_REQUEST" info_code="$API_CODE" info_type="$API_TYPE" info_secs="$API_SECONDS"

  if [ "$engine" = podman ]; then
    api_ok podman GET "/v5.0.0/libpod/info"
    save podman_libpod_info.json '{host: {cgroupVersion: .host.cgroupVersion, cgroupManager: .host.cgroupManager, security: {rootless: .host.security.rootless}}, version: {Version: .version.Version, APIVersion: .version.APIVersion}}'
    rootful=$(observe 'if .host.security.rootless then "rootless" else "rootful" end')
    local libpod_req="$API_REQUEST" libpod_code="$API_CODE" libpod_type="$API_TYPE" libpod_secs="$API_SECONDS"
  fi

  case "$engine" in
    docker) printf -v "engine_header_$engine" 'Docker Engine %s, requests at /v%s, %s, cgroup %s' "$version_header" "$API" "$rootful" "$cgroup" ;;
    podman) printf -v "engine_header_$engine" 'Podman %s, requests at /v%s, %s, cgroup %s' "$version_header" "$API" "$rootful" "$cgroup" ;;
  esac

  SAVED_FILE="${engine}_version.json"
  API_REQUEST=$version_req API_CODE=$version_code API_TYPE=$version_type API_SECONDS=$version_secs
  record "$engine" "$(observe '"Version=\(.Version|tojson) ApiVersion=\(.ApiVersion|tojson) MinAPIVersion=\(.MinAPIVersion|tojson)"')"
  SAVED_FILE="${engine}_info.json"
  API_REQUEST=$info_req API_CODE=$info_code API_TYPE=$info_type API_SECONDS=$info_secs
  record "$engine" "projection {ServerVersion, CgroupVersion, CgroupDriver, SecurityOptions}: $(observe '"CgroupVersion=\(.CgroupVersion|tojson) CgroupDriver=\(.CgroupDriver|tojson) SecurityOptions=\(.SecurityOptions|tojson)"')"
  if [ "$engine" = podman ]; then
    SAVED_FILE=podman_libpod_info.json
    API_REQUEST=$libpod_req API_CODE=$libpod_code API_TYPE=$libpod_type API_SECONDS=$libpod_secs
    record podman "projection {host.cgroupVersion, host.cgroupManager, host.security.rootless, version}: $(observe '"host.cgroupVersion=\(.host.cgroupVersion|tojson) host.security.rootless=\(.host.security.rootless)"')"
  fi

  itest_log "$engine: pulling $FIXTURE_IMAGE:$FIXTURE_TAG"
  api_ok "$engine" POST "/v$API/images/create?fromImage=$FIXTURE_IMAGE&tag=$FIXTURE_TAG"
  if grep -q '"error' "$WORK/body"; then
    itest_die "$engine: pull failed: $(head -c 400 "$WORK/body")"
  fi

  itest_log "$engine: creating the fixture containers"
  create "$engine" core-itest-running "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",\"Cmd\":[\"sh\",\"-c\",\"dd if=/dev/zero of=/tmp/core-itest-io bs=1M count=8 conv=fsync 2>/dev/null; exec sleep 3600\"],$labels}"
  create "$engine" core-itest-created "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",$sleeper_cmd,$labels}"
  create "$engine" core-itest-failedstart "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",\"Cmd\":[\"core-itest-no-such-command\"],$labels}"
  create "$engine" core-itest-health "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",$sleeper_cmd,$health_labels,\"Healthcheck\":{$health_test,\"Interval\":1000000000,\"Timeout\":5000000000,\"Retries\":1}}"
  create "$engine" core-itest-health-pending "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",$sleeper_cmd,$health_labels,\"Healthcheck\":{$health_test,\"Interval\":3600000000000,\"Timeout\":5000000000,\"Retries\":1}}"
  create "$engine" core-itest-autoremove "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",$sleeper_cmd,$labels,\"HostConfig\":{\"AutoRemove\":true}}"
  create "$engine" core-itest-stopped "{\"Image\":\"$FIXTURE_IMAGE:$FIXTURE_TAG\",$sleeper_cmd,$labels}"

  itest_log "$engine: starting them"
  local c
  for c in core-itest-health-pending core-itest-health core-itest-running core-itest-autoremove core-itest-stopped; do
    api_ok "$engine" POST "/v$API/containers/$c/start"
  done

  # Before its first probe. The check runs hourly, so no probe can have landed.
  api_ok "$engine" GET "/v$API/containers/core-itest-health-pending/json"
  save "${engine}_inspect_health_pending.json"
  expect '.Config.Healthcheck.Test[0] == "CMD-SHELL" and ((.State.Health.Log // []) | length == 0)' "its healthcheck, with no probe yet"
  record "$engine" "$(observe "$INSPECT_SUMMARY")"

  # The failed start.
  api "$engine" POST "/v$API/containers/core-itest-failedstart/start"
  case "$API_CODE" in
    2??) itest_die "$engine: starting a container whose command does not exist returned $API_CODE" ;;
  esac
  local failed_code=$API_CODE failed_message
  failed_message=$(itest_jq -r '.message' <"$WORK/body")
  api_ok "$engine" GET "/v$API/containers/core-itest-failedstart/json"
  save "${engine}_inspect_failedstart.json"
  expect '.State.Running == false' "not running"
  record "$engine" "start returned $failed_code $(printf '%s' "$failed_message" | itest_jq -R -c .); inspect: $(observe "$INSPECT_SUMMARY")"

  # Never started.
  api_ok "$engine" GET "/v$API/containers/core-itest-created/json"
  save "${engine}_inspect_created.json"
  expect '.State.Running == false' "not running"
  record "$engine" "$(observe "$INSPECT_SUMMARY")"

  # Stopped, then stats on it.
  api_ok "$engine" POST "/v$API/containers/core-itest-stopped/stop?t=1"
  api_ok "$engine" GET "/v$API/containers/core-itest-stopped/json"
  save "${engine}_inspect_stopped.json"
  expect '.State.Status == "exited"' "status exited"
  record "$engine" "$(observe "$INSPECT_SUMMARY")"
  api "$engine" GET "/v$API/containers/core-itest-stopped/stats?one-shot=true&stream=false"
  save "${engine}_stats_stopped.json"
  # Recorded by the body's shape, not only the status: an engine can send an
  # error object after it has already sent 200.
  if itest_jq -e 'has("message")' <"$OUT/$SAVED_FILE" >/dev/null; then
    record "$engine" "an error body under HTTP $API_CODE: $(observe "$ERROR_SUMMARY")"
  else
    record "$engine" "a sample under HTTP $API_CODE: $(observe "$STATS_SUMMARY")"
  fi

  # A probe on the 1s check.
  itest_log "$engine: watching ${PROBE_WATCH_SECONDS}s for a probe that runs on its own"
  local probes=0 i
  for i in $(seq 1 "$PROBE_WATCH_SECONDS"); do
    sleep 1
    api_ok "$engine" GET "/v$API/containers/core-itest-health/json"
    probes=$(itest_jq '(.State.Health.Log // []) | length' <"$WORK/body")
    [ "$probes" -gt 0 ] && break
  done
  local probe_note
  if [ "$probes" -gt 0 ]; then
    probe_note="a probe ran on its own within ${i}s"
  else
    [ "$engine" = podman ] || itest_die "$engine: no healthcheck probe ran in ${PROBE_WATCH_SECONDS}s"
    probe_note="no probe ran on its own in ${PROBE_WATCH_SECONDS}s, so one ran with podman healthcheck run"
    local probe_out
    probe_out=$(docker exec "$CORE_ITEST_PODMAN" podman healthcheck run core-itest-health 2>&1 || true)
    probe_note="$probe_note (it printed $(printf '%s' "$probe_out" | itest_jq -R -s -c .))"
  fi
  api_ok "$engine" GET "/v$API/containers/core-itest-health/json"
  save "${engine}_inspect_health_probed.json"
  expect ".Config.Healthcheck.Test[0] == \"CMD-SHELL\" and ((.State.Health.Log // []) | length > 0 and any(.[]; .ExitCode == 1 and (.Output | contains(\"$PROBE_OUTPUT\"))))" "a failed probe carrying $PROBE_OUTPUT"
  record "$engine" "$probe_note; $(observe "$INSPECT_SUMMARY"); $(observe "$PROBE_SUMMARY")"

  # Auto-remove, through the create call the client makes.
  api_ok "$engine" GET "/v$API/containers/core-itest-autoremove/json"
  save "${engine}_inspect_autoremove.json"
  expect '.State.Status == "running"' "status running"
  record "$engine" "created with HostConfig.AutoRemove true; $(observe "$INSPECT_SUMMARY")"

  # Running, inspect and one-shot stats.
  api_ok "$engine" GET "/v$API/containers/core-itest-running/json"
  save "${engine}_inspect_running.json"
  expect '.State.Status == "running" and .HostConfig.NetworkMode == "bridge"' "status running on the engine's bridge network"
  record "$engine" "$(observe "$INSPECT_SUMMARY")"
  api_ok "$engine" GET "/v$API/containers/core-itest-running/stats?one-shot=true&stream=false"
  save "${engine}_stats_running.json"
  expect 'has("message") | not' "a sample, not an error body"
  record "$engine" "$(observe "$STATS_SUMMARY")"

  # Not found, for inspect, stats and exec create.
  api "$engine" GET "/v$API/containers/$MISSING/json"
  save "${engine}_inspect_missing.json"
  record "$engine" "$(observe "$ERROR_SUMMARY")"
  api "$engine" GET "/v$API/containers/$MISSING/stats?one-shot=true&stream=false"
  save "${engine}_stats_missing.json"
  record "$engine" "$(observe "$ERROR_SUMMARY")"
  api "$engine" POST "/v$API/containers/$MISSING/exec" '{"AttachStdout":true,"AttachStderr":true,"Cmd":["true"]}'
  save "${engine}_exec_create_missing.json"
  record "$engine" "$(observe "$ERROR_SUMMARY")"

  local image_id
  api_ok "$engine" GET "/v$API/images/$FIXTURE_IMAGE:$FIXTURE_TAG/json"
  image_id=$(itest_jq -r '.Id' <"$WORK/body")
  printf -v "image_$engine" '%s' "$image_id"
}

# --- run ----------------------------------------------------------------------

itest_dind_up
itest_podman_up
itest_curl_up

capture_engine docker
capture_engine podman

itest_log "replacing the captured fixtures in runtime/testdata"
# Remove what the previous capture listed, so a fixture this version no longer
# makes does not linger, then move the new set in.
if [ -f "$TESTDATA/PROVENANCE.txt" ]; then
  grep -E '^[a-z0-9_]+\.json$' "$TESTDATA/PROVENANCE.txt" | while read -r old; do
    rm -f "$TESTDATA/$old"
  done
fi
mv "$OUT"/*.json "$TESTDATA"/
{
  cat <<EOF
Provenance of the fixtures in runtime/testdata/. JSON carries no comment, so
this file is where each one's origin is recorded.

test/integration/capture.sh writes this file. Re-run the script rather than
editing it. The last section, on the fixtures the script does not produce, is
fixed text in the script.

Invocation: test/integration/capture.sh
Captured: $CAPTURED_AT
Docker engine: $engine_header_docker
Podman engine: $engine_header_podman
Images:
  $CORE_ITEST_DIND_IMAGE
    (privileged, DOCKER_TLS_CERTDIR empty, unix socket only)
  $CORE_ITEST_PODMAN_IMAGE
    (privileged, run as root, so rootful. lib.sh removes the image's
    containers.conf namespace and cgroup lines, so containers get Podman's
    defaults, and delegates the cgroup controllers.)
  $CORE_ITEST_CURL_IMAGE (every request)
  $CORE_ITEST_JQ_IMAGE (formatting)
  fixture containers: $FIXTURE_IMAGE:$FIXTURE_TAG, $image_docker on Docker, $image_podman on Podman
Fixture containers run with no memory limit, so memory_stats.limit is what each
engine reports for an unlimited container. The engine containers themselves run
under a 4 GiB cap, which that figure does not reflect.

Format: each body is the engine's response re-indented by jq, with number
literals kept as sent. Two edits: in *_version.json every KernelVersion reads
"redacted" (the host's kernel), and *_info.json and podman_libpod_info.json
hold only the keys named on their entries. A request that failed has its error
body saved, and its status is on the entry.

Fixtures:

EOF
  cat "$PROVENANCE_BODY"
  cat <<'EOF'

Not written by capture.sh:

podman_container_inspect.json, podman_containers_list.json, podman_networks_list.json
  Added with the v0.9.0 Podman decode tests (runtime/podman_fixture_test.go) as
  Podman compat-API responses. No engine version, rootful or rootless mode,
  cgroup version or capture date was recorded with them.

inspect_malformed.json, inspect_malformed_startedat.json
  Negative fixtures for the fail-closed tests (runtime/inspect_fields_test.go),
  written by hand and not captured from any engine. The first is an inspect
  body cut off mid-object, so it is not valid JSON. The second is the Docker
  running-container inspect with State.StartedAt set to "not-a-time".

stats_malformed.json
  Negative fixture for the stats fail-closed tests (runtime/stats_test.go),
  written by hand and not captured from any engine. A stats body cut off
  mid-object, so it is not valid JSON.

version_malformed.json
  Negative fixture for the version fail-closed tests (runtime/version_test.go),
  written by hand and not captured from any engine. A /version body cut off
  mid-object, so it is not valid JSON.
EOF
} >"$TESTDATA/PROVENANCE.txt"

itest_log "saved"
grep -E '^[a-z0-9_]+\.json$' "$TESTDATA/PROVENANCE.txt" | sort
