// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
)

// Level 1: the stats mapping, with no socket, no filesystem and no clock. The
// input sets every key to a distinct value, so two keys swapped in the mapping
// cannot both land on the right field.

const distinctStats = `{
  "read": "2026-12-03T21:46:03.219031274Z",
  "cpu_stats": {
    "cpu_usage": {"total_usage": 101, "usage_in_kernelmode": 102, "usage_in_usermode": 103, "percpu_usage": [104, 105, 106]},
    "system_cpu_usage": 107,
    "online_cpus": 108
  },
  "precpu_stats": {"cpu_usage": {"total_usage": 901}, "system_cpu_usage": 902, "online_cpus": 903},
  "memory_stats": {"usage": 201, "max_usage": 202, "limit": 203, "failcnt": 204, "stats": {"inactive_file": 205, "cache": 206, "anon": 0}},
  "networks": {
    "eth0": {"rx_bytes": 301, "rx_packets": 302, "tx_bytes": 303, "tx_packets": 304},
    "eth1": {"rx_bytes": 305, "tx_bytes": 306}
  },
  "blkio_stats": {
    "io_service_bytes_recursive": [
      {"major": 401, "minor": 402, "op": "read", "value": 403},
      {"major": 404, "minor": 405, "op": "Write", "value": 406}
    ],
    "io_serviced_recursive": [{"major": 907, "minor": 908, "op": "read", "value": 909}]
  }
}`

func decodeStats(t *testing.T, body string) container.StatsResponse {
	t.Helper()
	var s container.StatsResponse
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return s
}

func TestMapStatsDistinctValues(t *testing.T) {
	got := mapStats(decodeStats(t, distinctStats))
	want := Stats{
		Read: ts("2026-12-03T21:46:03.219031274Z"),
		CPU: CPUStats{
			TotalUsage:  101,
			SystemUsage: 107,
			OnlineCPUs:  108,
			PercpuUsage: []uint64{104, 105, 106},
		},
		Memory: MemoryStats{
			Usage: 201,
			Limit: 203,
			Stats: map[string]uint64{"inactive_file": 205, "cache": 206, "anon": 0},
		},
		Networks: map[string]NetworkIO{
			"eth0": {RxBytes: 301, TxBytes: 303},
			"eth1": {RxBytes: 305, TxBytes: 306},
		},
		BlockIO: []BlockIOEntry{
			{Major: 401, Minor: 402, Op: "read", Value: 403},
			{Major: 404, Minor: 405, Op: "Write", Value: 406},
		},
	}
	if !got.Read.Equal(want.Read) {
		t.Errorf("Read = %v, want %v", got.Read, want.Read)
	}
	got.Read, want.Read = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mapStats:\n got  %#v\n want %#v", got, want)
	}
}

func TestMapStatsAbsentAndEmpty(t *testing.T) {
	cases := []struct {
		name string
		in   string
		chk  func(t *testing.T, s Stats)
	}{
		{"all absent", `{}`, func(t *testing.T, s Stats) {
			if !reflect.DeepEqual(s, Stats{}) {
				t.Fatalf("want the zero Stats, got %#v", s)
			}
		}},
		{"memory stats absent is nil", `{"memory_stats":{"usage":5,"limit":6}}`, func(t *testing.T, s Stats) {
			if s.Memory.Stats != nil || s.Memory.Usage != 5 || s.Memory.Limit != 6 {
				t.Fatalf("%#v", s.Memory)
			}
		}},
		{"memory stats empty is nil", `{"memory_stats":{"stats":{}}}`, func(t *testing.T, s Stats) {
			if s.Memory.Stats != nil {
				t.Fatalf("Memory.Stats = %#v, want nil", s.Memory.Stats)
			}
		}},
		{"inactive_file at zero stays present", `{"memory_stats":{"stats":{"inactive_file":0}}}`, func(t *testing.T, s Stats) {
			v, ok := s.Memory.Stats["inactive_file"]
			if !ok || v != 0 {
				t.Fatalf("inactive_file present=%v value=%d, want present at 0", ok, v)
			}
			if _, ok := s.Memory.Stats["cache"]; ok {
				t.Fatalf("cache is absent in the input and must be absent in the output")
			}
		}},
		{"cache only", `{"memory_stats":{"stats":{"cache":7}}}`, func(t *testing.T, s Stats) {
			if _, ok := s.Memory.Stats["inactive_file"]; ok || s.Memory.Stats["cache"] != 7 {
				t.Fatalf("%#v", s.Memory.Stats)
			}
		}},
		{"networks absent is nil", `{"cpu_stats":{"online_cpus":2}}`, func(t *testing.T, s Stats) {
			if s.Networks != nil {
				t.Fatalf("Networks = %#v, want nil", s.Networks)
			}
		}},
		{"networks empty is nil", `{"networks":{}}`, func(t *testing.T, s Stats) {
			if s.Networks != nil {
				t.Fatalf("Networks = %#v, want nil", s.Networks)
			}
		}},
		{"percpu absent is nil", `{"cpu_stats":{"cpu_usage":{"total_usage":1}}}`, func(t *testing.T, s Stats) {
			if s.CPU.PercpuUsage != nil || s.CPU.SystemUsage != 0 || s.CPU.OnlineCPUs != 0 {
				t.Fatalf("%#v", s.CPU)
			}
		}},
		{"percpu empty is nil", `{"cpu_stats":{"cpu_usage":{"percpu_usage":[]}}}`, func(t *testing.T, s Stats) {
			if s.CPU.PercpuUsage != nil {
				t.Fatalf("PercpuUsage = %#v, want nil", s.CPU.PercpuUsage)
			}
		}},
		{"blkio empty array is nil", `{"blkio_stats":{"io_service_bytes_recursive":[]}}`, func(t *testing.T, s Stats) {
			if s.BlockIO != nil {
				t.Fatalf("BlockIO = %#v, want nil", s.BlockIO)
			}
		}},
		{"blkio null is nil", `{"blkio_stats":{"io_service_bytes_recursive":null}}`, func(t *testing.T, s Stats) {
			if s.BlockIO != nil {
				t.Fatalf("BlockIO = %#v, want nil", s.BlockIO)
			}
		}},
		{"blkio op in both cases", `{"blkio_stats":{"io_service_bytes_recursive":[{"op":"read","value":1},{"op":"Write","value":2},{"op":"Read","value":3},{"op":"write","value":4}]}}`, func(t *testing.T, s Stats) {
			ops := []string{"read", "Write", "Read", "write"}
			if len(s.BlockIO) != 4 {
				t.Fatalf("BlockIO = %#v", s.BlockIO)
			}
			for i, op := range ops {
				if s.BlockIO[i].Op != op || s.BlockIO[i].Value != uint64(i+1) {
					t.Fatalf("entry %d = %#v, want op %q as reported", i, s.BlockIO[i], op)
				}
			}
		}},
		{"zero time", `{"read":"0001-01-01T00:00:00Z"}`, func(t *testing.T, s Stats) {
			if !s.Read.IsZero() {
				t.Fatalf("Read = %v", s.Read)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.chk(t, mapStats(decodeStats(t, c.in)))
		})
	}
}

// The mapped Stats must not alias the decoded response's slices or maps, so a
// consumer mutating its copy cannot reach shared state. The decoded value is
// private to one call today, so this pins the copy as a property, not a bug.
func TestMapStatsCopiesCollections(t *testing.T) {
	in := decodeStats(t, distinctStats)
	got := mapStats(in)
	got.Memory.Stats["inactive_file"] = 999
	got.CPU.PercpuUsage[0] = 999
	if in.MemoryStats.Stats["inactive_file"] == 999 || in.CPUStats.CPUUsage.PercpuUsage[0] == 999 {
		t.Fatalf("mapStats aliases the decoded response")
	}
}

// Fixtures from real engines (criterion 10): decoded through the moby api types
// exactly as the client decodes them, then mapped.

func TestStatsFixturesBothEngines(t *testing.T) {
	for _, engine := range []string{"docker", "podman"} {
		t.Run(engine+"/running", func(t *testing.T) {
			var raw container.StatsResponse
			readFixture(t, engine+"_stats_running.json", &raw)
			s := mapStats(raw)
			if s.Read.IsZero() || s.CPU.TotalUsage == 0 || s.CPU.SystemUsage == 0 || s.CPU.OnlineCPUs == 0 ||
				s.Memory.Usage == 0 || s.Memory.Limit == 0 {
				t.Fatalf("running sample has a zero field: %#v", s)
			}
			if _, ok := s.Networks["eth0"]; !ok || len(s.Networks) != 1 {
				t.Fatalf("Networks = %#v, want exactly eth0", s.Networks)
			}
			if s.Networks["eth0"].RxBytes != raw.Networks["eth0"].RxBytes || s.Networks["eth0"].TxBytes != raw.Networks["eth0"].TxBytes {
				t.Fatalf("eth0 = %#v, raw %#v", s.Networks["eth0"], raw.Networks["eth0"])
			}
			if s.CPU.TotalUsage != raw.CPUStats.CPUUsage.TotalUsage || s.Memory.Usage != raw.MemoryStats.Usage {
				t.Fatalf("totals differ from the raw sample")
			}
		})
	}
	t.Run("docker/blockio has read and write", func(t *testing.T) {
		var raw container.StatsResponse
		readFixture(t, "docker_stats_running.json", &raw)
		s := mapStats(raw)
		ops := map[string]bool{}
		for _, e := range s.BlockIO {
			ops[e.Op] = true
		}
		if !ops["read"] || !ops["write"] {
			t.Fatalf("BlockIO = %#v, want read and write entries", s.BlockIO)
		}
		if _, ok := s.Memory.Stats["inactive_file"]; !ok {
			t.Fatalf("Docker's memory_stats.stats keys were not kept: %#v", s.Memory.Stats)
		}
	})
	t.Run("podman/memory stats nil and blockio nil", func(t *testing.T) {
		var raw container.StatsResponse
		readFixture(t, "podman_stats_running.json", &raw)
		s := mapStats(raw)
		if s.Memory.Stats != nil {
			t.Fatalf("Podman Memory.Stats = %#v, want nil", s.Memory.Stats)
		}
		if s.BlockIO != nil {
			t.Fatalf("Podman reports [] for io_service_bytes_recursive, BlockIO = %#v, want nil", s.BlockIO)
		}
	})
	t.Run("docker/stopped is the zero sample", func(t *testing.T) {
		var raw container.StatsResponse
		readFixture(t, "docker_stats_stopped.json", &raw)
		if s := mapStats(raw); !reflect.DeepEqual(s, Stats{}) {
			t.Fatalf("stopped sample = %#v, want zero", s)
		}
	})
}

// Level 2 and criterion 12(a), the stats rows: the real adapters through Stats,
// against the hermetic fake engine.

var statsEngines = []string{"docker", "podman"}

func statsVia(engine, sock, id string) (Stats, error) {
	var r StatsReader
	if engine == "podman" {
		r = NewPodman(sock)
	} else {
		r = NewDocker(sock)
	}
	return r.Stats(context.Background(), id)
}

func serveFixture(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	})
}

func TestStatsThroughAdaptersRunning(t *testing.T) {
	for _, engine := range statsEngines {
		t.Run(engine, func(t *testing.T) {
			sock := serveFixture(t, engine+"_stats_running.json")
			s, err := statsVia(engine, sock, "x")
			if err != nil {
				t.Fatal(err)
			}
			if s.CPU.TotalUsage == 0 || s.CPU.SystemUsage == 0 || s.Memory.Usage == 0 || s.Memory.Limit == 0 || s.Read.IsZero() {
				t.Fatalf("running sample: %#v", s)
			}
		})
	}
}

// The one-shot request, recorded: path after the version prefix, and the query.
func TestStatsRequestIsOneShot(t *testing.T) {
	for _, engine := range statsEngines {
		t.Run(engine, func(t *testing.T) {
			var mu sync.Mutex
			var path, method string
			var q url.Values
			sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				path, method, q = r.URL.Path, r.Method, r.URL.Query()
				mu.Unlock()
				_, _ = w.Write([]byte(`{}`))
			})
			if _, err := statsVia(engine, sock, "abc123"); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if method != http.MethodGet || path != "/containers/abc123/stats" {
				t.Fatalf("request = %s %s, want GET /containers/abc123/stats", method, path)
			}
			if q.Get("one-shot") != "true" || q.Get("stream") != "false" || len(q) != 2 {
				t.Fatalf("query = %v, want one-shot=true and stream=false only", q)
			}
		})
	}
}

func TestStatsStoppedContainerDefault(t *testing.T) {
	// Docker answers a stopped container with a zeroed sample under 200.
	// Podman answers 200 with no content type and an error body. Both map to a
	// zero Stats and a nil error, the engines' 200 decoded as the moby client
	// decodes it. This row is the open default and changes if the ruling does.
	for _, engine := range statsEngines {
		t.Run(engine, func(t *testing.T) {
			sock := serveFixture(t, engine+"_stats_stopped.json")
			s, err := statsVia(engine, sock, "x")
			if err != nil || !reflect.DeepEqual(s, Stats{}) {
				t.Fatalf("stopped: Stats %#v, err %v, want the zero Stats and nil", s, err)
			}
		})
	}
	t.Run("podman body served with no content type", func(t *testing.T) {
		sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = nil // suppress the sniffed type
			_, _ = w.Write([]byte(`{"cause":"container is stopped","message":"container is stopped","response":500}`))
		})
		s, err := statsVia("podman", sock, "x")
		if err != nil || !reflect.DeepEqual(s, Stats{}) {
			t.Fatalf("Stats %#v, err %v, want the zero Stats and nil", s, err)
		}
	})
}

func TestStatsBlockIOEmptyAndNullViaAdapter(t *testing.T) {
	for _, body := range []string{
		`{"blkio_stats":{"io_service_bytes_recursive":[]}}`,
		`{"blkio_stats":{"io_service_bytes_recursive":null}}`,
	} {
		sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		})
		for _, engine := range statsEngines {
			s, err := statsVia(engine, sock, "x")
			if err != nil || s.BlockIO != nil {
				t.Fatalf("%s %s: BlockIO %#v, err %v, want nil and nil", engine, body, s.BlockIO, err)
			}
		}
	}
}

func TestStatsMissingContainerIsNotFound(t *testing.T) {
	for _, engine := range statsEngines {
		t.Run(engine, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("testdata", engine+"_stats_missing.json"))
			if err != nil {
				t.Fatal(err)
			}
			sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write(body)
			})
			s, err := statsVia(engine, sock, "gone")
			if err == nil {
				t.Fatalf("want an error, got %#v", s)
			}
			if !cerrdefs.IsNotFound(err) {
				t.Fatalf("error %v is not a not-found", err)
			}
			if !reflect.DeepEqual(s, Stats{}) {
				t.Fatalf("Stats %#v on error, want zero", s)
			}
		})
	}
}

// Criterion 12(a), stats: a malformed body, a 500 and a dropped connection each
// fail closed, with a non-nil error and the zero Stats.
func TestStatsFailsClosed(t *testing.T) {
	malformed, err := os.ReadFile(filepath.Join("testdata", "stats_malformed.json"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		handler func(w http.ResponseWriter, r *http.Request)
	}{
		{"malformed body", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(malformed)
		}},
		{"wrong type", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"cpu_stats":{"cpu_usage":{"total_usage":"lots"}}}`))
		}},
		{"empty body", func(w http.ResponseWriter, r *http.Request) {}},
		{"500", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		}},
		{"dropped connection", func(w http.ResponseWriter, r *http.Request) { dropConnection(w) }},
	}
	for _, c := range cases {
		for _, engine := range statsEngines {
			t.Run(engine+"/"+c.name, func(t *testing.T) {
				sock := startFakeEngine(t, c.handler)
				s, err := statsVia(engine, sock, "x")
				if err == nil {
					t.Fatalf("want an error, got Stats %#v and nil", s)
				}
				if !reflect.DeepEqual(s, Stats{}) {
					t.Fatalf("Stats %#v returned beside an error, want the zero value", s)
				}
			})
		}
	}
}

func TestStatsUnreachableSocket(t *testing.T) {
	s, err := NewDocker("/nonexistent/core-test.sock").Stats(context.Background(), "x")
	if err == nil || !reflect.DeepEqual(s, Stats{}) {
		t.Fatalf("Stats %#v, err %v, want the zero Stats and an error", s, err)
	}
}

// The body is closed on every path. A body left open holds its HTTP connection,
// and the transport keeps two goroutines per held connection, so a leaked body
// is a leaked connection per call. The served bodies carry a tail the decoder
// never reaches (64 KB of trailing white space, which fits the socket buffer so the handler returns), so a body that is closed
// without being read to the end is what releases the connection: a body fully
// read would return its connection to the pool on its own and hide the leak.
func TestStatsClosesBodyOnEveryPath(t *testing.T) {
	good, _ := os.ReadFile(filepath.Join("testdata", "docker_stats_running.json"))
	malformed, _ := os.ReadFile(filepath.Join("testdata", "stats_malformed.json"))
	tail := bytes.Repeat([]byte(" "), 64<<10)
	paths := map[string][]byte{
		"decoded":     append(append([]byte{}, good...), tail...),
		"decode fail": append(append([]byte{}, malformed...), append([]byte("\n]]]"), tail...)...),
	}
	for name, body := range paths {
		t.Run(name, func(t *testing.T) {
			sock := startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			})
			rt := NewDocker(sock)
			// Warm the negotiation and the transport so the baseline already
			// holds their own goroutines.
			_, _ = rt.Stats(context.Background(), "x")
			time.Sleep(100 * time.Millisecond)
			base := goruntime.NumGoroutine()
			for i := 0; i < 50; i++ {
				_, _ = rt.Stats(context.Background(), "x")
			}
			time.Sleep(100 * time.Millisecond)
			if n := goruntime.NumGoroutine(); n > base+2 {
				t.Fatalf("goroutines after 50 calls = %d, baseline %d: the body leaked", n, base)
			}
		})
	}
}
