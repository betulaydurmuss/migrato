package pg

import (
	"errors"
	"strconv"
	"strings"
)

// Error is an ErrorResponse or NoticeResponse from the server.
type Error struct {
	Severity   string
	Code       string // SQLSTATE, such as 42P07
	Message    string
	Detail     string
	Hint       string
	Position   int // 1-based character offset into the query, 0 if none
	Where      string
	Schema     string
	Table      string
	Column     string
	Constraint string
}

func (e *Error) Error() string {
	var b strings.Builder
	if e.Severity != "" {
		b.WriteString(e.Severity)
		b.WriteString(": ")
	}
	b.WriteString(e.Message)
	if e.Code != "" {
		b.WriteString(" (SQLSTATE ")
		b.WriteString(e.Code)
		b.WriteString(")")
	}
	return b.String()
}

func parseError(body []byte) *Error {
	e := &Error{}
	r := reader(body)
	for len(r) > 0 {
		k := r[0]
		r = r[1:]
		if k == 0 {
			break
		}
		v := r.cstring()
		switch k {
		case 'V':
			e.Severity = v
		case 'S':
			if e.Severity == "" {
				e.Severity = v
			}
		case 'C':
			e.Code = v
		case 'M':
			e.Message = v
		case 'D':
			e.Detail = v
		case 'H':
			e.Hint = v
		case 'P':
			e.Position, _ = strconv.Atoi(v)
		case 'W':
			e.Where = v
		case 's':
			e.Schema = v
		case 't':
			e.Table = v
		case 'c':
			e.Column = v
		case 'n':
			e.Constraint = v
		}
	}
	return e
}

// Some SQLSTATE codes migrato reacts to.
const (
	CodeLockNotAvailable = "55P03"
	CodeQueryCanceled    = "57014"
	CodeActiveSQLTx      = "25001" // "cannot run inside a transaction block"
	CodeUndefinedTable   = "42P01"
)

// IsCode reports whether err is a server error with the given SQLSTATE.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
