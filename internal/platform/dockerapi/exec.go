package dockerapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ExecCreate is the command an exec instance runs, the user it runs as
// ("uid:gid", or empty for the container's user), its extra environment
// (KEY=VALUE) and whether ExecAttach feeds it stdin. Stderr, when set, gets
// all of the command's stderr from ExecAttach as it arrives, for a command
// whose first complaint counts more than its last.
type ExecCreate struct {
	Cmd         []string
	Env         []string
	User        string
	AttachStdin bool
	Stderr      io.Writer
}

// ExecInspect is the state of an exec instance. ExitCode is nil until the
// command has exited: the daemon answers null while it runs. Pid is 0 until it
// has started.
type ExecInspect struct {
	ID       string
	Running  bool
	Pid      int
	ExitCode *int
}

// TopResult is the process listing of a container: the ps column titles and,
// per process, one value for each title.
type TopResult struct {
	Titles    []string
	Processes [][]string
}

// ExecCreate sets up a detached command in a running container and returns
// the exec instance's ID; nothing runs until ExecStart.
func (c *Client) ExecCreate(ctx context.Context, container string, o ExecCreate) (string, error) {
	return c.execCreate(ctx, container, o, false)
}

func (c *Client) execCreate(ctx context.Context, container string, o ExecCreate, attach bool) (string, error) {
	if err := requireID("container", container); err != nil {
		return "", err
	}
	body := struct {
		AttachStdin  bool
		AttachStdout bool
		AttachStderr bool
		Cmd          []string
		Env          []string `json:",omitempty"`
		User         string   `json:",omitempty"`
	}{AttachStdin: attach && o.AttachStdin, AttachStdout: attach, AttachStderr: attach, Cmd: o.Cmd, Env: o.Env, User: o.User}
	var out struct {
		ID string `json:"Id"`
	}
	_, err := c.call(ctx, request{method: http.MethodPost, path: "/containers/" + url.PathEscape(container) + "/exec", body: body}, &out)
	return out.ID, err
}

// ExecStart starts an exec instance detached; it returns once the command
// has started, not when it ends.
func (c *Client) ExecStart(ctx context.Context, id string) error {
	if err := requireID("exec", id); err != nil {
		return err
	}
	body := struct {
		Detach bool
		Tty    bool
	}{Detach: true}
	_, err := c.call(ctx, request{method: http.MethodPost, path: "/exec/" + url.PathEscape(id) + "/start", body: body}, nil)
	return err
}

// ExecInspect reads the state of an exec instance.
func (c *Client) ExecInspect(ctx context.Context, id string) (ExecInspect, error) {
	if err := requireID("exec", id); err != nil {
		return ExecInspect{}, err
	}
	var out ExecInspect
	_, err := c.call(ctx, request{method: http.MethodGet, path: "/exec/" + url.PathEscape(id) + "/json"}, &out)
	return out, err
}

// ContainerTop lists a running container's processes by running ps with
// psArgs on the daemon's host; an empty psArgs is the daemon's default.
func (c *Client) ContainerTop(ctx context.Context, container, psArgs string) (TopResult, error) {
	if err := requireID("container", container); err != nil {
		return TopResult{}, err
	}
	var q url.Values
	if psArgs != "" {
		q = url.Values{"ps_args": {psArgs}}
	}
	var out TopResult
	_, err := c.call(ctx, request{method: http.MethodGet, path: "/containers/" + url.PathEscape(container) + "/top", query: q}, &out)
	return out, err
}

// maxExecStderr is how much of an attached command's stderr ExecAttach keeps.
const maxExecStderr = 64 << 10

// ErrInputLeft is the error of an attached command that ended before it took
// its whole input; the exit code beside it is the command's.
var ErrInputLeft = errors.New("the command ended before its input did")

// ExecAttach runs a command in a running container attached: stdin, when
// ec.AttachStdin, is copied to the command and the write side then closed,
// so the command reads its end; stdout is copied to stdout as it arrives;
// the last 64 KiB of stderr are returned with the exit code ExecInspect
// reports. The input's end reaches the command whether stdin ended or
// failed: a caller loading data must check the returned error. The exit
// code is the command's beside an error that wraps stdin's own or
// ErrInputLeft, and 0 beside any other. After ErrInputLeft one more read of
// stdin may still be under way. ctx ending closes the connection; the
// command itself may run on in the container.
func (c *Client) ExecAttach(ctx context.Context, container string, ec ExecCreate, stdin io.Reader, stdout io.Writer) (exitCode int, stderrTail []byte, err error) {
	id, err := c.execCreate(ctx, container, ec, true)
	if err != nil {
		return 0, nil, err
	}
	if c.dial == nil {
		return 0, nil, errZeroClient
	}
	v, err := c.APIVersion(ctx)
	if err != nil {
		return 0, nil, err
	}
	conn, err := c.dial(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("dockerapi: exec attach: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	path := "/v" + v + "/exec/" + url.PathEscape(id) + "/start"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+path, strings.NewReader(`{"Detach":false,"Tty":false}`))
	if err != nil {
		return 0, nil, fmt.Errorf("dockerapi: POST %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if err := req.Write(conn); err != nil {
		return 0, nil, c.attachErr(ctx, path, err)
	}
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, req)
	if err != nil {
		return 0, nil, c.attachErr(ctx, path, err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols && res.StatusCode != http.StatusOK {
		defer func() { _ = res.Body.Close() }()
		return 0, nil, readAPIError(res)
	}

	attached, ended := context.WithCancel(ctx)
	defer ended()
	fed := make(chan error, 1)
	if ec.AttachStdin && stdin != nil {
		go func() {
			in := &inputReader{r: stdin}
			n, err := io.Copy(conn, in)
			if err != nil && in.err == nil {
				err = ErrInputLeft
			}
			// Told before the command can see the input's end, so that one
			// that read to it never counts as one that left some.
			fed <- err
			if n == 0 {
				c.awaitExec(attached, id)
			}
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
		}()
	} else {
		fed <- nil
	}
	tail := &tailBuffer{limit: maxExecStderr}
	var stderr io.Writer = tail
	if ec.Stderr != nil {
		stderr = io.MultiWriter(tail, ec.Stderr)
	}
	if err := demux(br, stdout, stderr); err != nil {
		return 0, tail.bytes(), c.attachErr(ctx, path, err)
	}
	var fedErr error
	select {
	case fedErr = <-fed:
	default:
		// The daemon keeps the connection of a command that ended early for
		// a minute or more and reads nothing from it.
		_ = conn.Close()
		fedErr = ErrInputLeft
	}
	code, err := c.execExitCode(ctx, id)
	if err == nil && fedErr != nil {
		err = fmt.Errorf("dockerapi: exec attach: stdin: %w", fedErr)
	}
	return code, tail.bytes(), err
}

// emptyInputWait is how long after a command's start an input that held nothing
// ends.
const emptyInputWait = time.Second

// awaitExec waits until a command has started and can read its input. The daemon
// reports the start a moment before it has connected the input, loses the end of one
// that ends until then, and the command waits for it forever. Input that holds
// something needs no wait: the daemon passes it on only once the command can read it,
// and its end after it.
func (c *Client) awaitExec(ctx context.Context, id string) {
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	for wait(10 * time.Millisecond) {
		st, err := c.ExecInspect(ctx, id)
		if err != nil || st.ExitCode != nil {
			return
		}
		if st.Pid != 0 {
			wait(emptyInputWait)
			return
		}
	}
}

// inputReader keeps what reading a command's input failed with, which tells
// that failure from one of the connection.
type inputReader struct {
	r   io.Reader
	err error
}

func (i *inputReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		i.err = err
	}
	return n, err
}

func (c *Client) attachErr(ctx context.Context, path string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("dockerapi: POST %s: %w", path, context.Cause(ctx))
	}
	return fmt.Errorf("dockerapi: POST %s: %w", path, err)
}

// execExitCode reads a finished exec's exit code. The daemon may still
// report the command running for a moment after its stream ended.
func (c *Client) execExitCode(ctx context.Context, id string) (int, error) {
	for range 100 {
		st, err := c.ExecInspect(ctx, id)
		if err != nil {
			return 0, err
		}
		if !st.Running && st.ExitCode != nil {
			return *st.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 0, context.Cause(ctx)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return 0, fmt.Errorf("dockerapi: exec %s still running after its stream ended", id)
}

// demux copies an attach stream's frames to stdout and stderr until the
// stream ends: an 8-byte header (stream, three zero bytes, big-endian
// length) then the payload. Stream 0 is stdin echoed back, written to
// stdout as the daemon's own client does.
func demux(r io.Reader, stdout, stderr io.Writer) error {
	var h [8]byte
	for {
		if n, err := io.ReadFull(r, h[:]); err != nil {
			// A daemon that closes the connection with some of the command's
			// input unread resets it, which shows only behind all it sent.
			if errors.Is(err, io.EOF) || n == 0 && errors.Is(err, syscall.ECONNRESET) {
				return nil
			}
			return err
		}
		n := int64(binary.BigEndian.Uint32(h[4:]))
		var w io.Writer
		switch h[0] {
		case 0, 1:
			w = stdout
		case 2:
			w = stderr
		default:
			return fmt.Errorf("dockerapi: exec attach: unknown stream %d", h[0])
		}
		if w == nil {
			w = io.Discard
		}
		if _, err := io.CopyN(w, r, n); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n >= t.limit {
		t.buf.Reset()
		p = p[n-t.limit:]
	} else if drop := t.buf.Len() + n - t.limit; drop > 0 {
		t.buf.Next(drop)
	}
	t.buf.Write(p)
	return n, nil
}

func (t *tailBuffer) bytes() []byte { return bytes.Clone(t.buf.Bytes()) }
