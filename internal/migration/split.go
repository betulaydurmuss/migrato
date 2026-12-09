package migration

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Statement is one statement of a section.
type Statement struct {
	SQL string `json:"sql"`
	// Line is the section line the statement's first word is on, 1-based.
	Line int `json:"line"`
	// Comments are the -- comments directly above it, without the dashes.
	Comments []string `json:"comments,omitempty"`
}

// scanner walks SQL, knowing where strings, quoted names, dollar quotes
// and comments begin and end.
type scanner struct {
	s string
	i int
}

// skip moves past a string, quoted name, dollar quote or comment that
// starts at i, reporting whether there was one.
func (sc *scanner) skip() bool {
	s, i := sc.s, sc.i
	switch {
	case strings.HasPrefix(s[i:], "--"):
		if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
			sc.i = i + j
		} else {
			sc.i = len(s)
		}
	case strings.HasPrefix(s[i:], "/*"):
		depth, j := 0, i
		for j < len(s) {
			switch {
			case strings.HasPrefix(s[j:], "/*"):
				depth++
				j += 2
			case strings.HasPrefix(s[j:], "*/"):
				depth--
				j += 2
			default:
				j++
			}
			if depth == 0 {
				break
			}
		}
		sc.i = j
	case s[i] == '\'':
		escapes := i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i == 1 || !isWord(s[i-2]))
		j := i + 1
		for j < len(s) {
			if escapes && s[j] == '\\' {
				j += 2
				continue
			}
			if s[j] == '\'' {
				if j+1 < len(s) && s[j+1] == '\'' {
					j += 2
					continue
				}
				j++
				break
			}
			j++
		}
		sc.i = min(j, len(s))
	case s[i] == '"':
		j := i + 1
		for j < len(s) {
			if s[j] == '"' {
				if j+1 < len(s) && s[j+1] == '"' {
					j += 2
					continue
				}
				j++
				break
			}
			j++
		}
		sc.i = min(j, len(s))
	case s[i] == '$':
		tag := dollarTag(s[i:])
		if tag == "" || (i > 0 && isWord(s[i-1])) {
			return false
		}
		end := strings.Index(s[i+len(tag):], tag)
		if end < 0 {
			sc.i = len(s)
		} else {
			sc.i = i + len(tag) + end + len(tag)
		}
	default:
		return false
	}
	return true
}

// dollarTag returns "$$" or "$name$" if s starts with one.
func dollarTag(s string) string {
	if len(s) < 2 || s[0] != '$' {
		return ""
	}
	for j := 1; j < len(s); j++ {
		c := s[j]
		if c == '$' {
			return s[:j+1]
		}
		if !(c == '_' || unicode.IsLetter(rune(c)) || (j > 1 && c >= '0' && c <= '9')) {
			return ""
		}
	}
	return ""
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// Split cuts a section into statements at semicolons that are not inside
// strings, quoted names, dollar-quoted bodies or comments. Empty
// statements are dropped.
func Split(sql string) []Statement {
	var out []Statement
	sc := &scanner{s: sql}
	start := 0
	emit := func(end int) {
		chunk := sql[start:end]
		st := Statement{}
		// Leading blank lines and comments belong to the statement as
		// notes, not as SQL.
		k := 0
		for k < len(chunk) {
			r, w := utf8.DecodeRuneInString(chunk[k:])
			if unicode.IsSpace(r) {
				k += w
				continue
			}
			if strings.HasPrefix(chunk[k:], "--") {
				e := strings.IndexByte(chunk[k:], '\n')
				if e < 0 {
					e = len(chunk) - k
				}
				st.Comments = append(st.Comments, strings.TrimSpace(chunk[k+2:k+e]))
				k += e
				continue
			}
			if strings.HasPrefix(chunk[k:], "/*") {
				inner := &scanner{s: chunk, i: k}
				inner.skip()
				k = inner.i
				continue
			}
			break
		}
		body := strings.TrimRightFunc(chunk[k:], unicode.IsSpace)
		if strings.TrimSpace(StripComments(body)) == "" {
			return
		}
		st.SQL = body
		st.Line = 1 + strings.Count(sql[:start+k], "\n")
		// Keep only the comments of the paragraph right above.
		if n := len(st.Comments); n > 0 && strings.Contains(chunk[:k], "\n\n") {
			last := strings.LastIndex(chunk[:k], "\n\n")
			st.Comments = nil
			for _, l := range strings.Split(chunk[last:k], "\n") {
				if c, ok := strings.CutPrefix(strings.TrimSpace(l), "--"); ok {
					st.Comments = append(st.Comments, strings.TrimSpace(c))
				}
			}
		}
		out = append(out, st)
	}
	for sc.i < len(sql) {
		if sc.skip() {
			continue
		}
		if sql[sc.i] == ';' {
			emit(sc.i)
			sc.i++
			start = sc.i
			continue
		}
		sc.i++
	}
	emit(len(sql))
	return out
}

// StripComments removes -- and /* */ comments, keeping strings intact.
func StripComments(sql string) string {
	var b strings.Builder
	sc := &scanner{s: sql}
	for sc.i < len(sql) {
		at := sc.i
		if strings.HasPrefix(sql[at:], "--") || strings.HasPrefix(sql[at:], "/*") {
			sc.skip()
			b.WriteByte(' ')
			continue
		}
		if sc.skip() {
			b.WriteString(sql[at:sc.i])
			continue
		}
		b.WriteByte(sql[at])
		sc.i++
	}
	return b.String()
}

// Words returns the statement's words, upper-cased, with strings, quoted
// names and dollar-quoted bodies each standing as one placeholder: "'",
// `"name"` (kept as written) and "$". Punctuation that matters to the
// lint rules comes through as its own word.
func Words(sql string) []string {
	var out []string
	sc := &scanner{s: sql}
	for sc.i < len(sql) {
		at := sc.i
		c := sql[at]
		if sc.skip() {
			switch {
			case c == '\'':
				out = append(out, "'")
			case c == '"':
				out = append(out, sql[at:sc.i])
			case c == '$':
				out = append(out, "$")
			}
			continue
		}
		if isWord(c) {
			j := at
			for j < len(sql) && (isWord(sql[j]) || sql[j] == '.') {
				j++
			}
			out = append(out, strings.ToUpper(sql[at:j]))
			sc.i = j
			continue
		}
		if strings.ContainsRune("(),;=", rune(c)) {
			out = append(out, string(c))
		}
		sc.i++
	}
	return out
}

// Locate turns a 1-based character position, as PostgreSQL reports it,
// into a 1-based line and column of text.
func Locate(text string, pos int) (line, col int) {
	line, col = 1, 1
	n := 1
	for _, r := range text {
		if n >= pos {
			return line, col
		}
		if r == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
		n++
	}
	return line, col
}
