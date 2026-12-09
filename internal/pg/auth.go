package pg

import (
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // the server asks for md5; it is the protocol, not our choice
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func (c *Conn) authenticate() error {
	var sc *scram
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
		case 10:
			var mechs []string
			for len(r) > 1 {
				mechs = append(mechs, r.cstring())
			}
			if !slices.Contains(mechs, "SCRAM-SHA-256") {
				return fmt.Errorf("pg: the server offers %s; only SCRAM-SHA-256 is supported", strings.Join(mechs, ", "))
			}
			if c.cfg.Password == "" {
				return errors.New("pg: the server asks for a password and none was given")
			}
			sc = newScram(c.cfg.Password)
			first := sc.clientFirst()
			start := len(c.buf)
			c.message('p')
			c.buf = append(c.buf, "SCRAM-SHA-256\x00"...)
			c.buf = appendInt32(c.buf, len(first))
			c.buf = append(c.buf, first...)
			c.finish(start)
		case 11:
			if sc == nil {
				return errors.New("pg: SCRAM continue before it began")
			}
			final, err := sc.clientFinal(string(r))
			if err != nil {
				return err
			}
			c.password([]byte(final))
		case 12:
			if sc == nil {
				return errors.New("pg: SCRAM final before it began")
			}
			if err := sc.verify(string(r)); err != nil {
				return err
			}
			continue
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

// scram runs the client side of SCRAM-SHA-256 (RFC 5802, RFC 7677)
// without channel binding.
type scram struct {
	password    string
	nonce       string
	clientBare  string
	authMessage string
	salted      []byte
}

func newScram(password string) *scram {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return &scram{password: password, nonce: base64.RawStdEncoding.EncodeToString(b)}
}

func (s *scram) clientFirst() string {
	// The user name is sent empty: PostgreSQL uses the one from startup.
	s.clientBare = "n=,r=" + s.nonce
	return "n,," + s.clientBare
}

func (s *scram) clientFinal(serverFirst string) (string, error) {
	var nonce, salt string
	iter := 0
	for _, part := range strings.Split(serverFirst, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "r":
			nonce = v
		case "s":
			salt = v
		case "i":
			iter, _ = strconv.Atoi(v)
		}
	}
	if !strings.HasPrefix(nonce, s.nonce) || len(nonce) == len(s.nonce) {
		return "", errors.New("pg: SCRAM: the server's nonce does not extend ours")
	}
	saltBytes, err := base64.StdEncoding.DecodeString(salt)
	if err != nil || len(saltBytes) == 0 {
		return "", errors.New("pg: SCRAM: bad salt")
	}
	if iter < 1 {
		return "", errors.New("pg: SCRAM: bad iteration count")
	}
	s.salted, err = pbkdf2.Key(sha256.New, s.password, saltBytes, iter, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("pg: SCRAM: %w", err)
	}
	withoutProof := "c=biws,r=" + nonce
	s.authMessage = s.clientBare + "," + serverFirst + "," + withoutProof
	clientKey := hmacSum(s.salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	sig := hmacSum(stored[:], s.authMessage)
	proof := make([]byte, len(clientKey))
	for i := range clientKey {
		proof[i] = clientKey[i] ^ sig[i]
	}
	return withoutProof + ",p=" + base64.StdEncoding.EncodeToString(proof), nil
}

func (s *scram) verify(serverFinal string) error {
	if e, ok := strings.CutPrefix(serverFinal, "e="); ok {
		return fmt.Errorf("pg: SCRAM: server error %s", e)
	}
	v, ok := strings.CutPrefix(serverFinal, "v=")
	if !ok {
		return errors.New("pg: SCRAM: no server signature")
	}
	got, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return errors.New("pg: SCRAM: bad server signature")
	}
	want := hmacSum(hmacSum(s.salted, "Server Key"), s.authMessage)
	if !hmac.Equal(got, want) {
		return errors.New("pg: SCRAM: the server's signature is wrong; it does not know the password")
	}
	return nil
}

func hmacSum(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}
