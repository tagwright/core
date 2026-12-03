// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 techgaud

package runtime

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The exec rows of criterion 4 against the hermetic fake engine. The engine
// multiplexes stdout and stderr onto one hijacked stream in 8-byte-framed
// chunks, and the fake sends the chunks stdout "a", stderr "b", stdout "c", in
// that order, then ends the stream.

type frame struct {
	stream byte // 1 stdout, 2 stderr
	data   string
}

func writeFrames(w io.Writer, frames []frame) {
	for _, f := range frames {
		hdr := make([]byte, 8)
		hdr[0] = f.stream
		binary.BigEndian.PutUint32(hdr[4:], uint32(len(f.data)))
		_, _ = w.Write(hdr)
		_, _ = w.Write([]byte(f.data))
	}
}

func fakeExecEngine(t *testing.T, frames []frame, exitCode string) string {
	t.Helper()
	return startFakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"exec1"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/exec/exec1/start":
			// Read the request body first: closing a connection that still
			// holds unread request bytes resets it and loses the frames.
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			writeFrames(conn, frames)
		case r.Method == http.MethodGet && r.URL.Path == "/exec/exec1/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ID":"exec1","Running":false,"ExitCode":`+exitCode+`}`)
		default:
			http.NotFound(w, r)
		}
	})
}

var abcFrames = []frame{{1, "a"}, {2, "b"}, {1, "c"}}

func runExec(t *testing.T, engine, sock string, spec ExecSpec) (string, int, error) {
	t.Helper()
	var rt Runtime
	if engine == "podman" {
		rt = NewPodman(sock)
	} else {
		rt = NewDocker(sock)
	}
	h, err := rt.Exec(context.Background(), "ctr1", spec)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	out, err := io.ReadAll(h.Stdout)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	code, werr := h.Wait()
	return string(out), code, werr
}

// With CombinedOutput the stream reads back in arrival order, stdout and
// stderr together, on exit 0 and on a non-zero exit, and the non-zero error
// carries the exit code and no stderr text and no trailing colon.
func TestExecCombinedOutputInterleaves(t *testing.T) {
	for _, engine := range statsEngines {
		t.Run(engine+"/exit 0", func(t *testing.T) {
			sock := fakeExecEngine(t, abcFrames, "0")
			out, code, err := runExec(t, engine, sock, ExecSpec{Cmd: []string{"sh", "-c", "x"}, CombinedOutput: true})
			if out != "abc" || code != 0 || err != nil {
				t.Fatalf("out %q code %d err %v, want abc 0 nil", out, code, err)
			}
		})
		t.Run(engine+"/exit 3", func(t *testing.T) {
			sock := fakeExecEngine(t, abcFrames, "3")
			out, code, err := runExec(t, engine, sock, ExecSpec{Cmd: []string{"sh", "-c", "x"}, CombinedOutput: true})
			if out != "abc" || code != 3 {
				t.Fatalf("out %q code %d, want abc 3", out, code)
			}
			want := "runtime/" + engine + ": exec [sh -c x] on ctr1 exited 3"
			if err == nil || err.Error() != want {
				t.Fatalf("Wait error = %v, want %q", err, want)
			}
		})
	}
}

// CombinedOutput false keeps today's behavior exactly: stdout alone on the
// reader, stderr in the error of a non-zero exit.
func TestExecWithoutCombinedOutputKeepsStderrSeparate(t *testing.T) {
	for _, engine := range statsEngines {
		t.Run(engine, func(t *testing.T) {
			sock := fakeExecEngine(t, abcFrames, "3")
			out, code, err := runExec(t, engine, sock, ExecSpec{Cmd: []string{"sh", "-c", "x"}})
			if out != "ac" || code != 3 {
				t.Fatalf("out %q code %d, want ac 3", out, code)
			}
			want := "runtime/" + engine + ": exec [sh -c x] on ctr1 exited 3: b"
			if err == nil || err.Error() != want {
				t.Fatalf("Wait error = %v, want %q", err, want)
			}
			sock = fakeExecEngine(t, abcFrames, "0")
			out, code, err = runExec(t, engine, sock, ExecSpec{Cmd: []string{"sh", "-c", "x"}})
			if out != "ac" || code != 0 || err != nil {
				t.Fatalf("exit 0: out %q code %d err %v, want ac 0 nil", out, code, err)
			}
		})
	}
}
