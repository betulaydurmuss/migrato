package pg

import (
	"crypto/md5" //nolint:gosec // the server asks for md5; it is the protocol, not our choice
	"encoding/hex"
	"errors"
	"fmt"
)

func (c *Conn) authenticate() error {
	for {
		t, body, err := c.receive()
		if err != nil {
			return err
		}
		if t == 'E' {
			return parseError(body)
		}
		if t != 'R' {
			return fmt.Errorf("pg: unexpected message %q during authentication", t)
		}
		r := reader(body)
		switch code := r.int32(); code {
		case 0:
			return nil
		case 3:
			if c.cfg.Password == "" {
				return errors.New("pg: the server asks for a password and none was given")
			}
			c.password([]byte(c.cfg.Password + "\x00"))
		case 5:
			if c.cfg.Password == "" {
				return errors.New("pg: the server asks for a password and none was given")
			}
			c.password([]byte(md5Password(c.cfg.User, c.cfg.Password, r.bytes(4)) + "\x00"))
		default:
			return fmt.Errorf("pg: unsupported authentication method %d", code)
		}
		if err := c.flush(); err != nil {
			return err
		}
	}
}

func (c *Conn) password(b []byte) {
	start := len(c.buf)
	c.message('p')
	c.buf = append(c.buf, b...)
	c.finish(start)
}

func appendInt32(b []byte, v int) []byte {
	return append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func md5Password(user, password string, salt []byte) string {
	inner := md5.Sum([]byte(password + user)) //nolint:gosec // protocol
	h := md5.New()                            //nolint:gosec // protocol
	h.Write([]byte(hex.EncodeToString(inner[:])))
	h.Write(salt)
	return "md5" + hex.EncodeToString(h.Sum(nil))
}
