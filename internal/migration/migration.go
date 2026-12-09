// Package migration reads migration files: a numbered name, an up
// section, an optional down section and a few directives.
//
//	-- migrate:no-transaction
//	-- migrate:up
//	CREATE INDEX CONCURRENTLY orders_customer_idx ON orders (customer_id);
//
//	-- migrate:down
//	DROP INDEX CONCURRENTLY orders_customer_idx;
package migration

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Migration is one file.
type Migration struct {
	Version int64  `json:"version"`
	Name    string `json:"name"`
	File    string `json:"file"`
	Up      string `json:"up"`
	Down    string `json:"down,omitempty"`
	// UpLine and DownLine are the file lines each section's SQL starts on,
	// so a server error position can be shown as file:line.
	UpLine   int  `json:"up_line"`
	DownLine int  `json:"down_line,omitempty"`
	NoTx     bool `json:"no_transaction"`
	// Checksum covers the up section. A file whose checksum differs from
	// the one recorded when it was applied has been edited since.
	Checksum string `json:"checksum"`
}

// Reversible reports whether there is a down section with something in it.
func (m *Migration) Reversible() bool { return strings.TrimSpace(StripComments(m.Down)) != "" }

// Title is "0007 add_order_notes".
func (m *Migration) Title() string { return fmt.Sprintf("%04d %s", m.Version, m.Name) }

var fileName = regexp.MustCompile(`^([0-9]{1,18})_([a-z0-9][a-z0-9_]*)\.sql$`)

// ParseName splits "0007_add_order_notes.sql" into 7 and "add_order_notes".
func ParseName(file string) (int64, string, error) {
	m := fileName.FindStringSubmatch(file)
	if m == nil {
		return 0, "", fmt.Errorf("%s: name it <number>_<words>.sql, such as 0001_create_users.sql (lower case, digits and _)", file)
	}
	v, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || v == 0 {
		return 0, "", fmt.Errorf("%s: the version must be a positive number", file)
	}
	return v, m[2], nil
}

const marker = "-- migrate:"

// Parse reads one file's contents.
func Parse(file string, src []byte) (*Migration, error) {
	v, name, err := ParseName(file)
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	m := &Migration{Version: v, Name: name, File: file}
	lines := strings.Split(text, "\n")
	section := ""
	var up, down []string
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if d, ok := strings.CutPrefix(t, marker); ok {
			switch strings.TrimSpace(d) {
			case "up":
				if section != "" {
					return nil, fmt.Errorf("%s:%d: -- migrate:up must come once, before -- migrate:down", file, i+1)
				}
				section, m.UpLine = "up", i+2
				continue
			case "down":
				if section != "up" {
					return nil, fmt.Errorf("%s:%d: -- migrate:down must follow -- migrate:up", file, i+1)
				}
				section, m.DownLine = "down", i+2
				continue
			case "no-transaction":
				if section != "" {
					return nil, fmt.Errorf("%s:%d: put -- migrate:no-transaction above -- migrate:up", file, i+1)
				}
				m.NoTx = true
				continue
			default:
				return nil, fmt.Errorf("%s:%d: unknown directive %q (known: up, down, no-transaction)", file, i+1, t)
			}
		}
		switch section {
		case "":
			if t != "" && !strings.HasPrefix(t, "--") {
				return nil, fmt.Errorf("%s:%d: SQL before -- migrate:up", file, i+1)
			}
		case "up":
			up = append(up, line)
		case "down":
			down = append(down, line)
		}
	}
	if section == "" {
		return nil, fmt.Errorf("%s: no -- migrate:up line", file)
	}
	m.Up = strings.Join(up, "\n")
	m.Down = strings.Join(down, "\n")
	if strings.TrimSpace(StripComments(m.Up)) == "" {
		return nil, fmt.Errorf("%s: the up section is empty", file)
	}
	m.Checksum = Checksum(m.Up)
	return m, nil
}

// Checksum is a hex sha256 of the SQL with line endings and surrounding
// blank space evened out, so a checkout on Windows matches one on Linux.
func Checksum(sql string) string {
	sql = strings.ReplaceAll(sql, "\r\n", "\n")
	lines := strings.Split(strings.TrimSpace(sql), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// Load reads every *.sql file in dir, sorted by version. Other files are
// ignored; two files with one version are an error.
func Load(fsys fs.FS, dir string) ([]*Migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []*Migration
	var errs []error
	seen := map[int64]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		src, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		m, err := Parse(e.Name(), src)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if other, ok := seen[m.Version]; ok {
			errs = append(errs, fmt.Errorf("%s: version %d is also used by %s", m.File, m.Version, other))
			continue
		}
		seen[m.Version] = m.File
		out = append(out, m)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// LoadDir reads migrations from a directory on disk.
func LoadDir(dir string) ([]*Migration, error) {
	return Load(os.DirFS(dir), ".")
}

var slug = regexp.MustCompile(`[^a-z0-9]+`)

// Create writes a new, empty migration in dir, numbered after the newest
// one there: the next integer for small numbers, the time for timestamps.
func Create(dir, name string, now time.Time) (string, error) {
	name = strings.Trim(slug.ReplaceAllString(strings.ToLower(name), "_"), "_")
	if name == "" {
		return "", errors.New("give the migration a name of letters or digits")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	// Only names count here: the newest file may still be half written.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var last int64
	lastFile := ""
	for _, e := range entries {
		if v, _, err := ParseName(e.Name()); err == nil && v > last {
			last, lastFile = v, e.Name()
		}
	}
	version := int64(1)
	width := 4
	switch {
	case last >= 19000101000000:
		version = max(stamp(now), last+1)
		width = 14
	case last > 0:
		version = last + 1
		width = len(strings.SplitN(lastFile, "_", 2)[0])
	}
	file := filepath.Join(dir, fmt.Sprintf("%0*d_%s.sql", width, version, name))
	body := "-- migrate:up\n\n\n-- migrate:down\n\n"
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640) //nolint:gosec // a path the user chose
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		return "", err
	}
	return file, f.Close()
}

func stamp(t time.Time) int64 {
	v, _ := strconv.ParseInt(t.UTC().Format("20060102150405"), 10, 64)
	return v
}
