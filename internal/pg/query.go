package pg

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Result is what a statement returned. Values are in PostgreSQL's text
// format; a nil pointer is NULL.
type Result struct {
	Columns []string
	Rows    [][]*string
	Tag     string // the command tag, such as "INSERT 0 1"
}

// Affected is the row count at the end of the command tag.
func (r *Result) Affected() int64 {
	i := strings.LastIndexByte(r.Tag, ' ')
	n, _ := strconv.ParseInt(r.Tag[i+1:], 10, 64)
	return n
}

// watch cancels the running query on the server if ctx ends first.
func (c *Conn) watch(ctx context.Context) func() {
	if ctx.Done() == nil {
		return func() {}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if c.Cancel(cctx) != nil {
				// The server could not be told; break the connection
				// instead so the caller is not left waiting.
				_ = c.Close()
			}
			cancel()
		case <-done:
		}
	}()
	return func() { close(done); <-stopped }
}

// Exec runs one or more statements with the simple query protocol and
// returns the result of each. Without an explicit BEGIN the server runs
// them all in one implicit transaction. On error the results so far are
// returned with it.
func (c *Conn) Exec(ctx context.Context, sql string) ([]Result, error) {
	if c.isClosed() {
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	start := len(c.buf)
	c.message('Q')
	c.buf = append(append(c.buf, sql...), 0)
	c.finish(start)
	stop := c.watch(ctx)
	defer stop()
	if err := c.flush(); err != nil {
		return nil, err
	}
	return c.results(ctx)
}

// Query runs one statement with parameters $1, $2... using the extended
// protocol. Arguments may be nil, string, []byte, bool, integers, floats
// or time.Time; they are sent as text.
func (c *Conn) Query(ctx context.Context, sql string, args ...any) (*Result, error) {
	if c.isClosed() {
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	params := make([]*string, len(args))
	for i, a := range args {
		v, err := encode(a)
		if err != nil {
			return nil, fmt.Errorf("pg: argument $%d: %w", i+1, err)
		}
		params[i] = v
	}
	// Parse
	start := len(c.buf)
	c.message('P')
	c.buf = append(c.buf, 0)
	c.buf = append(append(c.buf, sql...), 0)
	c.buf = append(c.buf, 0, 0)
	c.finish(start)
	// Bind
	start = len(c.buf)
	c.message('B')
	c.buf = append(c.buf, 0, 0, 0, 0)
	c.buf = append(c.buf, byte(len(params)>>8), byte(len(params)))
	for _, p := range params {
		if p == nil {
			c.buf = appendInt32(c.buf, -1)
			continue
		}
		c.buf = appendInt32(c.buf, len(*p))
		c.buf = append(c.buf, *p...)
	}
	c.buf = append(c.buf, 0, 0)
	c.finish(start)
	// Describe the portal, execute it, sync.
	start = len(c.buf)
	c.message('D')
	c.buf = append(c.buf, 'P', 0)
	c.finish(start)
	start = len(c.buf)
	c.message('E')
	c.buf = append(c.buf, 0, 0, 0, 0, 0)
	c.finish(start)
	start = len(c.buf)
	c.message('S')
	c.finish(start)

	stop := c.watch(ctx)
	defer stop()
	if err := c.flush(); err != nil {
		return nil, err
	}
	res, err := c.results(ctx)
	if err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return &Result{}, nil
	}
	return &res[0], nil
}

// results reads until ReadyForQuery, gathering each statement's result
// and the first error.
func (c *Conn) results(ctx context.Context) ([]Result, error) {
	var (
		out      []Result
		cur      *Result
		firstErr error
	)
	for {
		t, body, err := c.receive()
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			return out, err
		}
		switch t {
		case 'T':
			r := reader(body)
			n := r.int16()
			cur = &Result{Columns: make([]string, 0, n)}
			for range n {
				cur.Columns = append(cur.Columns, r.cstring())
				r.bytes(18)
			}
		case 'D':
			if cur == nil {
				cur = &Result{}
			}
			r := reader(body)
			n := r.int16()
			row := make([]*string, n)
			for i := range n {
				l := r.int32()
				if l < 0 {
					continue
				}
				s := string(r.bytes(l))
				row[i] = &s
			}
			cur.Rows = append(cur.Rows, row)
		case 'C':
			if cur == nil {
				cur = &Result{}
			}
			r := reader(body)
			cur.Tag = r.cstring()
			out = append(out, *cur)
			cur = nil
		case 'I':
			out = append(out, Result{})
			cur = nil
		case 'E':
			if firstErr == nil {
				firstErr = parseError(body)
			}
			cur = nil
		case 'N':
			c.notice(body)
		case 'S':
			c.parameter(body)
		case 'Z':
			c.status = body[0]
			if firstErr != nil && ctx.Err() != nil && IsCode(firstErr, CodeQueryCanceled) {
				return out, fmt.Errorf("%w: %w", ctx.Err(), firstErr)
			}
			return out, firstErr
		case '1', '2', 'n', 't', 's', 'A':
			// ParseComplete, BindComplete, NoData, ParameterDescription,
			// PortalSuspended, notifications: nothing to keep.
		default:
			return out, fmt.Errorf("pg: unexpected message %q", t)
		}
	}
}

func encode(a any) (*string, error) {
	var s string
	switch v := a.(type) {
	case nil:
		return nil, nil
	case string:
		s = v
	case []byte:
		s = `\x` + fmt.Sprintf("%x", v)
	case bool:
		s = strconv.FormatBool(v)
	case int:
		s = strconv.Itoa(v)
	case int32:
		s = strconv.FormatInt(int64(v), 10)
	case int64:
		s = strconv.FormatInt(v, 10)
	case uint32:
		s = strconv.FormatUint(uint64(v), 10)
	case float64:
		s = strconv.FormatFloat(v, 'g', -1, 64)
	case time.Time:
		s = v.UTC().Format("2006-01-02 15:04:05.999999Z07:00")
	case time.Duration:
		s = strconv.FormatInt(v.Microseconds(), 10) + " microseconds"
	default:
		return nil, fmt.Errorf("unsupported type %T", a)
	}
	return &s, nil
}

// QuoteIdent quotes a name for use in SQL, such as a table name taken
// from a flag. A dotted name is quoted part by part.
func QuoteIdent(name string) string {
	parts := strings.Split(name, ".")
	for i, p := range parts {
		parts[i] = `"` + strings.ReplaceAll(p, `"`, `""`) + `"`
	}
	return strings.Join(parts, ".")
}

// QuoteLiteral quotes a string for use in SQL.
func QuoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// ParseTime reads a timestamptz in PostgreSQL's ISO output.
func ParseTime(s string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04:05.999999-07", "2006-01-02 15:04:05.999999-07:00", "2006-01-02 15:04:05.999999-07:00:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("pg: unreadable timestamp " + strconv.Quote(s))
}
