package pg

import (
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
