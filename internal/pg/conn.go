package pg

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Conn is one connection. It is not safe for use by several goroutines
// at once, apart from Cancel.
type Conn struct {
	cfg    Config
	nc     net.Conn
	r      *bufio.Reader
	buf    []byte
	params map[string]string
	pid    uint32
	secret uint32
	status byte
	closed bool
	mu     sync.Mutex // guards closed against Close from a cancel watcher

	// OnNotice receives NOTICE and WARNING messages, such as "relation
	// already exists, skipping".
	OnNotice func(*Error)
}

// ErrClosed is returned once a connection has been closed or broken.
var ErrClosed = errors.New("pg: connection closed")

const protocolVersion = 3 << 16

// Connect dials, encrypts if asked to, and authenticates.
func Connect(ctx context.Context, cfg Config) (*Conn, error) {
	if cfg.ConnectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.ConnectTimeout)
		defer cancel()
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", cfg.Addr())
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = nc.SetDeadline(dl)
	}
	c := &Conn{cfg: cfg, nc: nc, params: map[string]string{}}
	if err := c.startTLS(); err != nil {
		nc.Close()
		return nil, err
	}
	c.r = bufio.NewReaderSize(c.nc, 16<<10)
	if err := c.startup(); err != nil {
		c.nc.Close()
		return nil, err
	}
	_ = c.nc.SetDeadline(time.Time{})
	return c, nil
}

func (c *Conn) startTLS() error {
	if c.cfg.SSLMode == SSLDisable || c.cfg.SSLMode == "" {
		return nil
	}
	var req [8]byte
	binary.BigEndian.PutUint32(req[0:], 8)
	binary.BigEndian.PutUint32(req[4:], 80877103)
	if _, err := c.nc.Write(req[:]); err != nil {
		return err
	}
	var answer [1]byte
	if _, err := io.ReadFull(c.nc, answer[:]); err != nil {
		return err
	}
	switch answer[0] {
	case 'S':
	case 'N':
		if c.cfg.SSLMode == SSLPrefer {
			return nil
		}
		return fmt.Errorf("pg: the server does not offer TLS and sslmode is %s", c.cfg.SSLMode)
	default:
		return fmt.Errorf("pg: unexpected answer %q to the TLS request", answer[0])
	}
	conf := &tls.Config{ServerName: c.cfg.Host, MinVersion: tls.VersionTLS12}
	if c.cfg.SSLMode != SSLVerifyFull {
		// libpq's require and prefer encrypt without checking who answers.
		conf.InsecureSkipVerify = true //nolint:gosec // sslmode=require semantics, documented
	}
	tc := tls.Client(c.nc, conf)
	if err := tc.Handshake(); err != nil {
		return fmt.Errorf("pg: tls: %w", err)
	}
	c.nc = tc
	return nil
}

func (c *Conn) startup() error {
	c.buf = c.buf[:0]
	c.buf = append(c.buf, 0, 0, 0, 0)
	c.buf = binary.BigEndian.AppendUint32(c.buf, protocolVersion)
	for _, kv := range [][2]string{{"user", c.cfg.User}, {"database", c.cfg.Database}, {"application_name", c.cfg.AppName}, {"client_encoding", "UTF8"}} {
		if kv[1] != "" {
			c.buf = append(append(append(append(c.buf, kv[0]...), 0), kv[1]...), 0)
		}
	}
	c.buf = append(c.buf, 0)
	binary.BigEndian.PutUint32(c.buf, uint32(len(c.buf))) //nolint:gosec // small
	if _, err := c.nc.Write(c.buf); err != nil {
		return err
	}
	if err := c.authenticate(); err != nil {
		return err
	}
	for {
		t, body, err := c.receive()
		if err != nil {
			return err
		}
		switch t {
		case 'S':
			c.parameter(body)
		case 'K':
			if len(body) >= 8 {
				c.pid = binary.BigEndian.Uint32(body)
				c.secret = binary.BigEndian.Uint32(body[4:])
			}
		case 'Z':
			c.status = body[0]
			return nil
		case 'E':
			return parseError(body)
		case 'N':
			c.notice(body)
		default:
			return fmt.Errorf("pg: unexpected message %q during startup", t)
		}
	}
}

func (c *Conn) parameter(body []byte) {
	r := reader(body)
	k, v := r.cstring(), r.cstring()
	c.params[k] = v
}

func (c *Conn) notice(body []byte) {
	if c.OnNotice != nil {
		c.OnNotice(parseError(body))
	}
}

// Parameter reports a server parameter, such as server_version.
func (c *Conn) Parameter(name string) string { return c.params[name] }

// PID is the backend process id, as pg_stat_activity shows it.
func (c *Conn) PID() uint32 { return c.pid }

// InTransaction reports whether a transaction block is open, failed or not.
func (c *Conn) InTransaction() bool { return c.status == 'T' || c.status == 'E' }

// Config is what the connection was made with.
func (c *Conn) Config() Config { return c.cfg }

// Close says goodbye and closes the socket.
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	_ = c.nc.SetWriteDeadline(time.Now().Add(time.Second))
	_, _ = c.nc.Write([]byte{'X', 0, 0, 0, 4})
	return c.nc.Close()
}

func (c *Conn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Cancel asks the server, over a second connection, to stop whatever this
// connection is running.
func (c *Conn) Cancel(ctx context.Context) error {
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", c.cfg.Addr())
	if err != nil {
		return err
	}
	defer nc.Close()
	var m [16]byte
	binary.BigEndian.PutUint32(m[0:], 16)
	binary.BigEndian.PutUint32(m[4:], 80877102)
	binary.BigEndian.PutUint32(m[8:], c.pid)
	binary.BigEndian.PutUint32(m[12:], c.secret)
	_, err = nc.Write(m[:])
	return err
}

// receive reads one message.
func (c *Conn) receive() (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		return 0, nil, c.broken(err)
	}
	n := int(binary.BigEndian.Uint32(head[1:])) - 4
	if n < 0 || n > 1<<30 {
		return 0, nil, c.broken(fmt.Errorf("pg: message length %d", n))
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(c.r, body); err != nil {
		return 0, nil, c.broken(err)
	}
	return head[0], body, nil
}

func (c *Conn) broken(err error) error {
	if c.isClosed() {
		return ErrClosed
	}
	return fmt.Errorf("pg: connection lost: %w", err)
}

// message starts a frontend message of type t in c.buf.
func (c *Conn) message(t byte) {
	c.buf = append(c.buf, t, 0, 0, 0, 0)
}

// finish fills in the length of the message that starts at from.
func (c *Conn) finish(from int) {
	binary.BigEndian.PutUint32(c.buf[from+1:], uint32(len(c.buf)-from-1)) //nolint:gosec // bounded by the message
}

func (c *Conn) flush() error {
	_, err := c.nc.Write(c.buf)
	c.buf = c.buf[:0]
	if err != nil {
		return c.broken(err)
	}
	return nil
}

// reader walks a message body.
type reader []byte

func (r *reader) cstring() string {
	for i, b := range *r {
		if b == 0 {
			s := string((*r)[:i])
			*r = (*r)[i+1:]
			return s
		}
	}
	s := string(*r)
	*r = nil
	return s
}

func (r *reader) int16() int {
	if len(*r) < 2 {
		*r = nil
		return 0
	}
	v := int(int16(binary.BigEndian.Uint16(*r))) //nolint:gosec // wire format
	*r = (*r)[2:]
	return v
}

func (r *reader) int32() int {
	if len(*r) < 4 {
		*r = nil
		return 0
	}
	v := int(int32(binary.BigEndian.Uint32(*r))) //nolint:gosec // wire format
	*r = (*r)[4:]
	return v
}

func (r *reader) bytes(n int) []byte {
	if n < 0 || n > len(*r) {
		*r = nil
		return nil
	}
	v := (*r)[:n]
	*r = (*r)[n:]
	return v
}
