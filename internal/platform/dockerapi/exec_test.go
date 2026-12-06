package dockerapi

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"testing"
)

func TestExecCreateStartInspect(t *testing.T) {
	mux := http.NewServeMux()
	var created map[string]any
	var started map[string]any
	mux.HandleFunc("POST /v1.49/containers/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") == "gone" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such container: gone"}`)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"e1"}`)
	})
	mux.HandleFunc("POST /v1.49/exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&started); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /v1.49/exec/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "running":
			_, _ = io.WriteString(w, `{"ID":"running","Running":true,"ExitCode":null}`)
		case "failed":
			_, _ = io.WriteString(w, `{"ID":"failed","Running":false,"ExitCode":1}`)
		default:
			_, _ = io.WriteString(w, `{"ID":"e1","Running":false,"ExitCode":0}`)
		}
	})
	c := newFakeDaemon(t, "1.49", mux)
	ctx := t.Context()
	id, err := c.ExecCreate(ctx, "darkpanel-npm", ExecCreate{Cmd: []string{"nginx", "-t"}, User: "0:0"})
	if err != nil || id != "e1" {
		t.Fatalf("create = %q, %v", id, err)
	}
	wantCreate := map[string]any{"AttachStdin": false, "AttachStdout": false, "AttachStderr": false, "Cmd": []any{"nginx", "-t"}, "User": "0:0"}
	if !reflect.DeepEqual(created, wantCreate) {
		t.Fatalf("create body = %v", created)
	}
	if err := c.ExecStart(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(started, map[string]any{"Detach": true, "Tty": false}) {
		t.Fatalf("start body = %v", started)
	}
	for id, want := range map[string]ExecInspect{
		"running": {ID: "running", Running: true},
		"e1":      {ID: "e1", ExitCode: new(0)},
		"failed":  {ID: "failed", ExitCode: new(1)},
	} {
		got, err := c.ExecInspect(ctx, id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("inspect %s = %+v, %v; want %+v", id, got, err, want)
		}
	}
	if _, err := c.ExecCreate(ctx, "gone", ExecCreate{Cmd: []string{"x"}}); !IsNotFound(err) {
		t.Fatalf("create in a missing container err = %v", err)
	}
	if _, err := c.ExecCreate(ctx, "", ExecCreate{}); err == nil {
		t.Fatal("an empty container was accepted")
	}
	if err := c.ExecStart(ctx, ""); err == nil {
		t.Fatal("an empty exec id was accepted")
	}
}

func TestContainerTop(t *testing.T) {
	mux := http.NewServeMux()
	var query string
	mux.HandleFunc("GET /v1.49/containers/{id}/top", func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"Titles":["PID","PPID","COMMAND"],"Processes":[["10","1","nginx: master process nginx"],["11","10","nginx: worker process"]]}`)
	})
	c := newFakeDaemon(t, "1.49", mux)
	got, err := c.ContainerTop(t.Context(), "darkpanel-npm", "-eo pid,ppid,args")
	if err != nil {
		t.Fatal(err)
	}
	want := TopResult{Titles: []string{"PID", "PPID", "COMMAND"}, Processes: [][]string{{"10", "1", "nginx: master process nginx"}, {"11", "10", "nginx: worker process"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("top = %+v", got)
	}
	if query != "ps_args=-eo+pid%2Cppid%2Cargs" {
		t.Fatalf("query = %q", query)
	}
	if _, err := c.ContainerTop(t.Context(), "", ""); err == nil {
		t.Fatal("an empty container was accepted")
	}
}

// frame is one multiplexed attach frame: stream 1 stdout, 2 stderr.
func frame(stream byte, data []byte) []byte {
	h := []byte{stream, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(h[4:], uint32(len(data))) //nolint:gosec // G115: test frames are small
	return append(h, data...)
}

// attachDaemon fakes the exec routes: start hijacks the connection, hands it
// to serve, and inspect answers exitCode.
func attachDaemon(t *testing.T, exitCode int, created *map[string]any, serve func(rw *bufio.ReadWriter)) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1.49/containers/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(created); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"e1"}`)
	})
	mux.HandleFunc("POST /v1.49/exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		var start map[string]any
		if err := json.NewDecoder(r.Body).Decode(&start); err != nil || start["Detach"] != false || r.Header.Get("Upgrade") != "tcp" {
			t.Errorf("start body %v (%v), Upgrade %q; want an attached start asking to upgrade", start, err, r.Header.Get("Upgrade"))
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		_ = rw.Flush()
		serve(rw)
		_ = rw.Flush()
	})
	mux.HandleFunc("GET /v1.49/exec/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ID":"e1","Running":false,"ExitCode":%d}`, exitCode)
	})
	return newFakeDaemon(t, "1.49", mux)
}

func TestExecAttachDemux(t *testing.T) {
	var created map[string]any
	c := attachDaemon(t, 2, &created, func(rw *bufio.ReadWriter) {
		_, _ = rw.Write(frame(1, []byte("out-a")))
		_, _ = rw.Write(frame(2, []byte("err")))
		_, _ = rw.Write(frame(1, []byte("out-b")))
	})
	var out bytes.Buffer
	code, tail, err := c.ExecAttach(t.Context(), "db", ExecCreate{Cmd: []string{"pg_dump"}, Env: []string{"PGPASSWORD=x"}, User: "999"}, nil, &out)
	if err != nil || code != 2 || out.String() != "out-aout-b" || string(tail) != "err" {
		t.Fatalf("ExecAttach = %d, %q, %v; stdout %q; want 2, err, nil, out-aout-b", code, tail, err, out.String())
	}
	want := map[string]any{"AttachStdin": false, "AttachStdout": true, "AttachStderr": true, "Cmd": []any{"pg_dump"}, "Env": []any{"PGPASSWORD=x"}, "User": "999"}
	if !reflect.DeepEqual(created, want) {
		t.Errorf("create body = %v, want %v", created, want)
	}
}

func TestExecAttachStdin(t *testing.T) {
	var created map[string]any
	var got int64
	var sawEOF bool
	c := attachDaemon(t, 0, &created, func(rw *bufio.ReadWriter) {
		n, err := io.Copy(io.Discard, rw)
		got, sawEOF = n, err == nil
		_, _ = rw.Write(frame(1, []byte("loaded")))
	})
	in := bytes.NewReader(bytes.Repeat([]byte("d"), 4<<20))
	var out bytes.Buffer
	code, _, err := c.ExecAttach(t.Context(), "db", ExecCreate{Cmd: []string{"psql"}, AttachStdin: true}, in, &out)
	if err != nil || code != 0 || out.String() != "loaded" {
		t.Fatalf("ExecAttach = %d, %v; stdout %q", code, err, out.String())
	}
	if got != 4<<20 || !sawEOF {
		t.Errorf("the Engine read %d bytes (EOF %v), want 4 MiB then the write half-close", got, sawEOF)
	}
	if created["AttachStdin"] != true {
		t.Errorf("create body = %v, want AttachStdin", created)
	}
}

func TestExecAttachStderrCap(t *testing.T) {
	var created map[string]any
	c := attachDaemon(t, 1, &created, func(rw *bufio.ReadWriter) {
		_, _ = rw.Write(frame(2, bytes.Repeat([]byte("a"), 136<<10)))
		_, _ = rw.Write(frame(2, bytes.Repeat([]byte("b"), 64<<10)))
	})
	_, tail, err := c.ExecAttach(t.Context(), "db", ExecCreate{Cmd: []string{"x"}}, nil, io.Discard)
	if err != nil || len(tail) != 64<<10 || bytes.Contains(tail, []byte("a")) {
		t.Fatalf("tail %d bytes (holds 'a': %v), %v; want the last 64 KiB", len(tail), bytes.Contains(tail, []byte("a")), err)
	}
}
