package dockerapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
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
// to serve and closes it, and inspect answers exitCode.
func attachDaemon(t *testing.T, exitCode int, created *map[string]any, serve func(conn net.Conn, rw *bufio.ReadWriter)) *Client {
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
		serve(conn, rw)
		_ = rw.Flush()
	})
	mux.HandleFunc("GET /v1.49/exec/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ID":"e1","Running":false,"ExitCode":%d}`, exitCode)
	})
	return newFakeDaemon(t, "1.49", mux)
}

func TestExecAttachDemux(t *testing.T) {
	var created map[string]any
	c := attachDaemon(t, 2, &created, func(_ net.Conn, rw *bufio.ReadWriter) {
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
	c := attachDaemon(t, 0, &created, func(_ net.Conn, rw *bufio.ReadWriter) {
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

// The daemon can lose the end of an input that ends as the command starts.
func TestExecAttachEndsAnEmptyInputOnceTheCommandReadsIt(t *testing.T) {
	broken := errors.New("no dump")
	for name, tt := range map[string]struct {
		in   io.Reader
		want error
	}{"empty": {strings.NewReader(""), nil}, "failed": {iotest.ErrReader(broken), broken}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var looks, ran atomic.Int64
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1.49/containers/{id}/exec", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"Id":"e1"}`)
			})
			ended := make(chan struct{})
			mux.HandleFunc("GET /v1.49/exec/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
				select {
				case <-ended:
					_, _ = io.WriteString(w, `{"ID":"e1","Running":false,"ExitCode":0,"Pid":42}`)
					return
				default:
				}
				pid := 0
				if looks.Add(1) == 3 {
					pid = 42
					ran.Store(time.Now().UnixNano())
				}
				_, _ = fmt.Fprintf(w, `{"ID":"e1","Running":true,"ExitCode":null,"Pid":%d}`, pid)
			})
			mux.HandleFunc("POST /v1.49/exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = conn.Close() }()
				_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
				_ = rw.Flush()
				n, err := io.Copy(io.Discard, rw)
				if since := time.Since(time.Unix(0, ran.Load())); n != 0 || err != nil || looks.Load() != 3 || since < emptyInputWait {
					t.Errorf("the input ended with %d bytes, %v, after %d looks and %v; want its end once the command reads it", n, err, looks.Load(), since)
				}
				close(ended)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			code, _, err := newFakeDaemon(t, "1.49", mux).ExecAttach(ctx, "db", ExecCreate{Cmd: []string{"psql"}, AttachStdin: true}, tt.in, nil)
			if code != 0 || !errors.Is(err, tt.want) {
				t.Errorf("ExecAttach = %d, %v; want 0, %v", code, err, tt.want)
			}
		})
	}
}

func TestExecAttachStderrCap(t *testing.T) {
	var created map[string]any
	c := attachDaemon(t, 1, &created, func(_ net.Conn, rw *bufio.ReadWriter) {
		_, _ = rw.Write(frame(2, bytes.Repeat([]byte("a"), 136<<10)))
		_, _ = rw.Write(frame(2, bytes.Repeat([]byte("b"), 64<<10)))
	})
	var all bytes.Buffer
	_, tail, err := c.ExecAttach(t.Context(), "db", ExecCreate{Cmd: []string{"x"}, Stderr: &all}, nil, io.Discard)
	if err != nil || len(tail) != 64<<10 || bytes.Contains(tail, []byte("a")) {
		t.Fatalf("tail %d bytes (holds 'a': %v), %v; want the last 64 KiB", len(tail), bytes.Contains(tail, []byte("a")), err)
	}
	if all.Len() != 200<<10 || !bytes.HasSuffix(all.Bytes(), tail) || !bytes.HasPrefix(all.Bytes(), []byte("a")) {
		t.Errorf("Stderr got %d bytes, want all 200 KiB in order", all.Len())
	}
}

// Docker closes the output of a command that ended and keeps the connection,
// from which it reads no more; a daemon may also close it at once.
func TestExecAttachEndsEarly(t *testing.T) {
	never, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	tooMuch := func() io.Reader { return bytes.NewReader(make([]byte, 32<<20)) }
	for _, tt := range []struct {
		name string
		in   io.Reader
		held bool
	}{
		{"its input does not fit into the connection", tooMuch(), true},
		{"its input is still to come", never, true},
		{"the connection is closed", tooMuch(), false},
		{"the connection is closed with input in it", io.MultiReader(strings.NewReader("left"), never), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			held := make(chan struct{})
			var created map[string]any
			c := attachDaemon(t, 3, &created, func(conn net.Conn, rw *bufio.ReadWriter) {
				_, _ = rw.Write(frame(1, []byte("out")))
				_, _ = rw.Write(frame(2, []byte("no such database")))
				_ = rw.Flush()
				if tt.held {
					_ = conn.(*net.UnixConn).CloseWrite()
					<-held
					return
				}
				// Closing with input unread resets the connection.
				raw, _ := conn.(*net.UnixConn).SyscallConn()
				_ = raw.Read(func(fd uintptr) bool {
					n, _, err := syscall.Recvfrom(int(fd), make([]byte, 1), syscall.MSG_PEEK)
					return n > 0 || !errors.Is(err, syscall.EAGAIN)
				})
			})
			t.Cleanup(func() { close(held) })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var out bytes.Buffer
			start := time.Now()
			code, tail, err := c.ExecAttach(ctx, "db", ExecCreate{Cmd: []string{"pg_restore"}, AttachStdin: true}, tt.in, &out)
			if code != 3 || !errors.Is(err, ErrInputLeft) || out.String() != "out" || string(tail) != "no such database" {
				t.Errorf("ExecAttach = %d, %q, %v; stdout %q; want the command's own 3, its output and ErrInputLeft", code, tail, err, out.String())
			}
			if took := time.Since(start); took > time.Second {
				t.Errorf("the call ended %s after its command", took)
			}
		})
	}
}

// A reset is the output's end behind a whole frame only.
func TestExecAttachStreamIsReset(t *testing.T) {
	whole := frame(1, []byte("out"))
	for name, tt := range map[string]struct {
		sent []byte
		ends bool
	}{
		"behind a frame": {whole, true},
		"in a header":    {append(bytes.Clone(whole), 1, 0), false},
		"in a payload":   {whole[:len(whole)-1], false},
	} {
		err := demux(io.MultiReader(bytes.NewReader(tt.sent), iotest.ErrReader(syscall.ECONNRESET)), io.Discard, io.Discard)
		if (err == nil) != tt.ends {
			t.Errorf("a reset %s answers %v, want the end %t", name, err, tt.ends)
		}
	}
}

// lateClose comes back from closing its write side after the daemon saw it.
type lateClose struct{ *net.UnixConn }

func (c lateClose) CloseWrite() error {
	err := c.UnixConn.CloseWrite()
	time.Sleep(time.Millisecond)
	return err
}

// A command that reads its input to the end sees that end only after the
// client has counted the input as taken.
func TestExecAttachReadToTheEnd(t *testing.T) {
	var created map[string]any
	c := attachDaemon(t, 0, &created, func(_ net.Conn, rw *bufio.ReadWriter) { _, _ = io.Copy(io.Discard, rw) })
	dial := c.dial
	c.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := dial(ctx)
		if err != nil {
			return nil, err
		}
		return lateClose{conn.(*net.UnixConn)}, nil
	}
	for i := range 200 {
		code, _, err := c.ExecAttach(t.Context(), "db", ExecCreate{Cmd: []string{"psql"}, AttachStdin: true}, bytes.NewReader(make([]byte, 100_000)), io.Discard)
		if err != nil || code != 0 {
			t.Fatalf("call %d: ExecAttach = %d, %v; want 0 and no error", i, code, err)
		}
	}
}

// What the caller's own reader failed with is told beside the exit status:
// the command saw a shorter input that ended well.
func TestExecAttachInputFails(t *testing.T) {
	var created map[string]any
	c := attachDaemon(t, 4, &created, func(_ net.Conn, rw *bufio.ReadWriter) { _, _ = io.Copy(io.Discard, rw) })
	cut := errors.New("the repository is gone")
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("half"))
		_ = pw.CloseWithError(cut)
	}()
	code, _, err := c.ExecAttach(t.Context(), "db", ExecCreate{Cmd: []string{"psql"}, AttachStdin: true}, pr, io.Discard)
	if code != 4 || !errors.Is(err, cut) || errors.Is(err, ErrInputLeft) {
		t.Errorf("ExecAttach = %d, %v; want the command's 4 and %q", code, err, cut)
	}
}
