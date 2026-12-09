// Package pg is a small PostgreSQL client: the startup and authentication
// handshake, TLS, simple and parameterised queries, errors with positions,
// notices and cancellation. It is what migrato needs and nothing more.
package pg

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// SSLMode says whether and how the connection is encrypted.
type SSLMode string

// The modes follow libpq. require encrypts without checking the
// certificate; verify-full checks both the chain and the host name.
const (
	SSLDisable    SSLMode = "disable"
	SSLPrefer     SSLMode = "prefer"
	SSLRequire    SSLMode = "require"
	SSLVerifyFull SSLMode = "verify-full"
)

// Config says where to connect and as whom.
type Config struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string
	SSLMode  SSLMode
	// AppName shows in pg_stat_activity, so a lock holder can be named.
	AppName        string
	ConnectTimeout time.Duration
}

// ParseURL reads a postgres:// or postgresql:// URL. A missing password
// is taken from $PGPASSWORD.
func ParseURL(s string) (Config, error) {
	u, err := url.Parse(s)
	if err != nil {
		return Config{}, errors.New("database url: not a url")
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return Config{}, fmt.Errorf("database url: scheme %q, want postgres://", u.Scheme)
	}
	cfg := Config{Host: u.Hostname(), Port: 5432, SSLMode: SSLPrefer, AppName: "migrato", ConnectTimeout: 10 * time.Second}
	if cfg.Host == "" {
		cfg.Host = "localhost"
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return Config{}, fmt.Errorf("database url: port %q", p)
		}
		cfg.Port = n
	}
	if u.User != nil {
		cfg.User = u.User.Username()
		cfg.Password, _ = u.User.Password()
	}
	if cfg.User == "" {
		cfg.User = os.Getenv("PGUSER")
	}
	if cfg.User == "" {
		return Config{}, errors.New("database url: no user name")
	}
	if cfg.Password == "" {
		cfg.Password = os.Getenv("PGPASSWORD")
	}
	cfg.Database = strings.TrimPrefix(u.Path, "/")
	if cfg.Database == "" {
		cfg.Database = cfg.User
	}
	q := u.Query()
	for k := range q {
		v := q.Get(k)
		switch k {
		case "sslmode":
			switch m := SSLMode(v); m {
			case SSLDisable, SSLPrefer, SSLRequire, SSLVerifyFull:
				cfg.SSLMode = m
			default:
				return Config{}, fmt.Errorf("database url: sslmode %q, want disable, prefer, require or verify-full", v)
			}
		case "application_name":
			cfg.AppName = v
		case "connect_timeout":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return Config{}, fmt.Errorf("database url: connect_timeout %q", v)
			}
			cfg.ConnectTimeout = time.Duration(n) * time.Second
		default:
			return Config{}, fmt.Errorf("database url: unknown parameter %q", k)
		}
	}
	return cfg, nil
}

// Addr is host:port.
func (c Config) Addr() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

// String is the URL without the password, safe to print.
func (c Config) String() string {
	u := url.URL{Scheme: "postgres", User: url.User(c.User), Host: c.Addr(), Path: "/" + c.Database}
	return u.String()
}
