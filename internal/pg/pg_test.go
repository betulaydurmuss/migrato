package pg

import (
	"bufio"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// fake is a tiny backend: it authenticates one way and answers queries
// from a table of canned replies.
type fake struct {
	t        *testing.T
	auth     string // "trust", "md5", "scram", "cleartext"
	password string
	replies  map[string][]msg
	got      chan string
}

type msg struct {
	t    byte
	body []byte
}

func cstr(s string) []byte { return append([]byte(s), 0) }

func i32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) } //nolint:gosec // test

func i16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) } //nolint:gosec // test

func rowDesc(cols ...string) msg {
	b := i16(len(cols))
	for _, c := range cols {
		b = append(b, cstr(c)...)
		b = append(b, make([]byte, 18)...)
	}
	return msg{'T', b}
}

func dataRow(vals ...*string) msg {
	b := i16(len(vals))
	for _, v := range vals {
		if v == nil {
			b = append(b, i32(-1)...)
			continue
		}
		b = append(b, i32(len(*v))...)
		b = append(b, *v...)
	}
	return msg{'D', b}
}

func complete(tag string) msg { return msg{'C', cstr(tag)} }

func errMsg(code, text string, pos string) msg {
	b := []byte{}
	for _, kv := range [][2]string{{"S", "ERROR"}, {"V", "ERROR"}, {"C", code}, {"M", text}, {"P", pos}} {
		if kv[1] != "" {
			b = append(b, kv[0][0])
			b = append(b, cstr(kv[1])...)
		}
	}
	return msg{'E', append(b, 0)}
}

func sp(s string) *string { return &s }

func (f *fake) start() string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(nc)
		}
	}()
	return ln.Addr().String()
}

func write(w io.Writer, ms ...msg) {
	for _, m := range ms {
		b := append([]byte{m.t}, i32(len(m.body)+4)...)
		_, _ = w.Write(append(b, m.body...))
	}
}

func readMsg(r *bufio.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	b := make([]byte, binary.BigEndian.Uint32(h[1:])-4)
	_, err := io.ReadFull(r, b)
	return h[0], b, err
}

func (f *fake) serve(nc net.Conn) {
	defer nc.Close()
	r := bufio.NewReader(nc)
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return
	}
	body := make([]byte, binary.BigEndian.Uint32(n[:])-4)
	if _, err := io.ReadFull(r, body); err != nil {
		return
	}
	switch binary.BigEndian.Uint32(body) {
	case 80877103: // TLS request: say no, then read the real startup.
		_, _ = nc.Write([]byte{'N'})
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return
		}
		body = make([]byte, binary.BigEndian.Uint32(n[:])-4)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
	case 80877102: // cancel
		f.got <- "cancel"
		return
	}
	params := map[string]string{}
	rd := reader(body[4:])
	for len(rd) > 1 {
		k := rd.cstring()
		params[k] = rd.cstring()
	}
	if !f.authenticate(nc, r, params["user"]) {
		return
	}
	write(nc, msg{'S', append(cstr("server_version"), cstr("17.6")...)}, msg{'K', append(i32(4242), i32(7)...)}, msg{'Z', []byte{'I'}})
	var pending string
	for {
		t, b, err := readMsg(r)
		if err != nil {
			return
		}
		switch t {
		case 'X':
			return
		case 'Q':
			q := strings.TrimSuffix(string(b), "\x00")
			f.got <- q
			write(nc, f.reply(q)...)
			write(nc, msg{'Z', []byte{'I'}})
		case 'P':
			rd := reader(b)
			rd.cstring()
			pending = rd.cstring()
			write(nc, msg{'1', nil})
		case 'B':
			rd := reader(b)
			rd.cstring()
			rd.cstring()
			rd.int16()
			np := rd.int16()
			var args []string
			for range np {
				l := rd.int32()
				if l < 0 {
					args = append(args, "NULL")
					continue
				}
				args = append(args, string(rd.bytes(l)))
			}
			f.got <- pending + " | " + strings.Join(args, ",")
			write(nc, msg{'2', nil})
		case 'D', 'E':
		case 'S':
			write(nc, f.reply(pending)...)
			write(nc, msg{'Z', []byte{'I'}})
		}
	}
}

func (f *fake) reply(q string) []msg {
	if ms, ok := f.replies[q]; ok {
		return ms
	}
	if strings.HasPrefix(q, "SELECT pg_sleep") {
		time.Sleep(300 * time.Millisecond)
		return []msg{errMsg(CodeQueryCanceled, "canceling statement due to user request", "")}
	}
	return []msg{complete("SELECT 0")}
}

func (f *fake) authenticate(nc net.Conn, r *bufio.Reader, user string) bool {
	switch f.auth {
	case "trust":
	case "cleartext":
		write(nc, msg{'R', i32(3)})
		_, b, err := readMsg(r)
		if err != nil || string(b) != f.password+"\x00" {
			write(nc, errMsg("28P01", "password authentication failed for user \""+user+"\"", ""))
			return false
		}
	case "md5":
		salt := []byte{1, 2, 3, 4}
		write(nc, msg{'R', append(i32(5), salt...)})
		_, b, err := readMsg(r)
		if err != nil || string(b) != md5Password(user, f.password, salt)+"\x00" {
			write(nc, errMsg("28P01", "password authentication failed for user \""+user+"\"", ""))
			return false
		}
	case "scram":
		write(nc, msg{'R', append(i32(10), append(cstr("SCRAM-SHA-256"), 0)...)})
		_, b, err := readMsg(r)
		if err != nil {
			return false
		}
		rd := reader(b)
		if rd.cstring() != "SCRAM-SHA-256" {
			return false
		}
		first := string(rd.bytes(rd.int32()))
		bare := strings.TrimPrefix(first, "n,,")
		cnonce := strings.TrimPrefix(bare, "n=,r=")
		salt := []byte("pepper-salt")
		serverFirst := "r=" + cnonce + "srv,s=" + base64.StdEncoding.EncodeToString(salt) + ",i=4096"
		write(nc, msg{'R', append(i32(11), serverFirst...)})
		_, b, err = readMsg(r)
		if err != nil {
			return false
		}
		final := string(b)
		i := strings.LastIndex(final, ",p=")
		proof, _ := base64.StdEncoding.DecodeString(final[i+3:])
		salted, _ := pbkdf2.Key(sha256.New, f.password, salt, 4096, 32)
		stored := sha256.Sum256(hmacSum(salted, "Client Key"))
		auth := bare + "," + serverFirst + "," + final[:i]
		sig := hmacSum(stored[:], auth)
		key := make([]byte, len(proof))
		for j := range proof {
			key[j] = proof[j] ^ sig[j%len(sig)]
		}
		if sum := sha256.Sum256(key); sum != stored {
			write(nc, errMsg("28P01", "password authentication failed for user \""+user+"\"", ""))
			return false
		}
		write(nc, msg{'R', append(i32(12), ("v=" + base64.StdEncoding.EncodeToString(hmacSum(hmacSum(salted, "Server Key"), auth)))...)})
	}
	write(nc, msg{'R', i32(0)})
	return true
}

func dial(t *testing.T, f *fake, password string) (*Conn, error) {
	t.Helper()
	addr := f.start()
	host, port, _ := net.SplitHostPort(addr)
	cfg, err := ParseURL("postgres://app:" + password + "@" + host + ":" + port + "/shop")
	if err != nil {
		t.Fatal(err)
	}
	return Connect(context.Background(), cfg)
}

func newFake(t *testing.T, auth string) *fake {
	return &fake{t: t, auth: auth, password: "s3cret", replies: map[string][]msg{}, got: make(chan string, 64)}
}

func TestAuthentication(t *testing.T) {
	for _, auth := range []string{"trust", "cleartext", "md5", "scram"} {
		t.Run(auth, func(t *testing.T) {
			c, err := dial(t, newFake(t, auth), "s3cret")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if c.Parameter("server_version") != "17.6" || c.PID() != 4242 {
				t.Fatalf("params %v pid %d", c.params, c.PID())
			}
			if auth == "trust" {
				return
			}
			_, err = dial(t, newFake(t, auth), "wrong")
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != "28P01" {
				t.Fatalf("wrong password: %v", err)
			}
		})
	}
}

func TestExec(t *testing.T) {
	f := newFake(t, "trust")
	f.replies["SELECT 1 AS one, NULL AS nothing; CREATE TABLE t()"] = []msg{rowDesc("one", "nothing"), dataRow(sp("1"), nil), complete("SELECT 1"), complete("CREATE TABLE")}
	f.replies["CREATE TABLE t()"] = []msg{errMsg("42P07", `relation "t" already exists`, "14")}
	c, err := dial(t, f, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	res, err := c.Exec(ctx, "SELECT 1 AS one, NULL AS nothing; CREATE TABLE t()")
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Columns[1] != "nothing" || *res[0].Rows[0][0] != "1" || res[0].Rows[0][1] != nil || res[1].Tag != "CREATE TABLE" {
		t.Fatalf("%+v", res)
	}
	if res[0].Affected() != 1 {
		t.Fatalf("affected %d", res[0].Affected())
	}
	_, err = c.Exec(ctx, "CREATE TABLE t()")
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != "42P07" || pe.Position != 14 || !strings.Contains(pe.Error(), "already exists") {
		t.Fatalf("%v", err)
	}
	// The connection is still usable after an error.
	if _, err := c.Exec(ctx, "SELECT 2"); err != nil {
		t.Fatal(err)
	}
}

func TestQueryParameters(t *testing.T) {
	f := newFake(t, "trust")
	f.replies["SELECT $1, $2, $3, $4"] = []msg{rowDesc("a"), dataRow(sp("x")), complete("SELECT 1")}
	c, err := dial(t, f, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	res, err := c.Query(context.Background(), "SELECT $1, $2, $3, $4", "it's", int64(7), nil, at)
	if err != nil {
		t.Fatal(err)
	}
	if *res.Rows[0][0] != "x" {
		t.Fatalf("%+v", res)
	}
	if got := <-f.got; got != "SELECT $1, $2, $3, $4 | it's,7,NULL,2026-03-01 12:00:00Z" {
		t.Fatalf("bound %q", got)
	}
	if _, err := c.Query(context.Background(), "SELECT $1", struct{}{}); err == nil {
		t.Fatal("struct argument accepted")
	}
}

func TestCancel(t *testing.T) {
	f := newFake(t, "trust")
	c, err := dial(t, f, "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = c.Exec(ctx, "SELECT pg_sleep(10)")
	if !errors.Is(err, context.DeadlineExceeded) || !IsCode(err, CodeQueryCanceled) {
		t.Fatalf("%v", err)
	}
	seen := false
	for len(f.got) > 0 {
		if <-f.got == "cancel" {
			seen = true
		}
	}
	if !seen {
		t.Fatal("no cancel request reached the server")
	}
}

func TestClosed(t *testing.T) {
	c, err := dial(t, newFake(t, "trust"), "")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.Close()
	if _, err := c.Exec(context.Background(), "SELECT 1"); !errors.Is(err, ErrClosed) {
		t.Fatalf("%v", err)
	}
}

func TestParseURL(t *testing.T) {
	cfg, err := ParseURL("postgresql://ada:p%40ss@db.internal:6543/shop?sslmode=verify-full&application_name=deploy&connect_timeout=3")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "ada" || cfg.Password != "p@ss" || cfg.Host != "db.internal" || cfg.Port != 6543 || cfg.Database != "shop" || cfg.SSLMode != SSLVerifyFull || cfg.AppName != "deploy" || cfg.ConnectTimeout != 3*time.Second {
		t.Fatalf("%+v", cfg)
	}
	if s := cfg.String(); s != "postgres://ada@db.internal:6543/shop" {
		t.Fatalf("redacted %q", s)
	}
	cfg, _ = ParseURL("postgres://bob@/")
	if cfg.Host != "localhost" || cfg.Database != "bob" || cfg.SSLMode != SSLPrefer {
		t.Fatalf("defaults %+v", cfg)
	}
	for in, want := range map[string]string{
		"mysql://a@b/c":                    "scheme",
		"postgres://a@b:99999/c":           "port",
		"postgres://a@b/c?sslmode=maybe":   "sslmode",
		"postgres://a@b/c?pool_max_conns=": "unknown parameter",
	} {
		if _, err := ParseURL(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	t.Setenv("PGUSER", "")
	if _, err := ParseURL("postgres://db/c"); err == nil {
		t.Error("no user accepted")
	}
}

func TestQuote(t *testing.T) {
	if got := QuoteIdent(`ops.migrato"history`); got != `"ops"."migrato""history"` {
		t.Fatal(got)
	}
	if got := QuoteLiteral("it's"); got != "'it''s'" {
		t.Fatal(got)
	}
	at, err := ParseTime("2026-03-01 12:00:00.25+03")
	if err != nil || !at.Equal(time.Date(2026, 3, 1, 9, 0, 0, 250e6, time.UTC)) {
		t.Fatal(at, err)
	}
}

// TestServer runs against a real PostgreSQL when MIGRATO_TEST_DATABASE_URL
// names one.
func TestServer(t *testing.T) {
	dsn := os.Getenv("MIGRATO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("MIGRATO_TEST_DATABASE_URL not set")
	}
	cfg, err := ParseURL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var notices []string
	c.OnNotice = func(e *Error) { notices = append(notices, e.Message) }
	if _, err := c.Exec(ctx, "DROP TABLE IF EXISTS pg_test_nothing_here"); err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 {
		t.Fatalf("notices %v", notices)
	}
	res, err := c.Query(ctx, "SELECT $1::int + 1, $2::text, $3::timestamptz", 41, "ok", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if *res.Rows[0][0] != "42" || *res.Rows[0][1] != "ok" {
		t.Fatalf("%+v", res)
	}
	if _, err := ParseTime(*res.Rows[0][2]); err != nil {
		t.Fatal(err)
	}
	_, err = c.Exec(ctx, "SELECT 1;\nSELEC 2")
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != "42601" || pe.Position != 11 {
		t.Fatalf("%v %+v", err, pe)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := c.Exec(short, "SELECT pg_sleep(5)"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if _, err := c.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("after cancel: %v", err)
	}
}
