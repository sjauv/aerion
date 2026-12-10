package imap

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/emersion/go-imap/v2"
)

// Gmail thread IDs (X-GM-THRID, part of Gmail's X-GM-EXT-1 IMAP extension).
//
// go-imap rejects non-standard FETCH items (and upstream has declined to add
// Gmail's extensions), so asking for X-GM-THRID on a pooled connection would
// tear that connection down. GmailThreadSession is a deliberately tiny,
// separate IMAP session that only ever does:
//
//	AUTHENTICATE (XOAUTH2 or PLAIN, SASL-IR) -> EXAMINE (read-only) ->
//	UID FETCH <set> (X-GM-THRID) -> LOGOUT
//
// It never selects read-write, never fetches bodies, and only parses the
// handful of response shapes those commands produce. Anything unexpected is
// an error; the caller falls back to header-based threading.

// CapGmailExt is the capability Gmail advertises for its IMAP extensions.
const CapGmailExt imap.Cap = "X-GM-EXT-1"

const (
	gmMaxLineBytes    = 1 << 20 // 1 MiB: bounds memory for a misbehaving server
	gmMaxLiteralBytes = 1 << 20
	gmDefaultTimeout  = 60 * time.Second
)

// GmailThreadSession is a short-lived, read-only IMAP session used to read
// X-GM-THRID values. It is not safe for concurrent use.
type GmailThreadSession struct {
	conn        net.Conn
	r           *bufio.Reader
	tag         int
	selected    string
	selectedUV  uint32
	cmdDeadline time.Duration
}

// DialGmailThreadSession opens an implicit-TLS connection using the same
// host, TLS (certificate trust) and credential settings as the pooled client,
// then authenticates. Only implicit TLS is supported: it is what Gmail uses.
func DialGmailThreadSession(cfg ClientConfig) (*GmailThreadSession, error) {
	if cfg.Security != SecurityTLS {
		return nil, fmt.Errorf("gmail thread session requires implicit TLS (got %q)", cfg.Security)
	}
	tlsConfig := cfg.TLSConfig
	if tlsConfig == nil {
		tlsConfig = &tls.Config{ServerName: cfg.Host}
	}
	connectTimeout := cfg.ConnectTimeout
	if connectTimeout <= 0 {
		connectTimeout = 30 * time.Second
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	raw, err := tls.DialWithDialer(&net.Dialer{Timeout: connectTimeout}, "tcp", addr, tlsConfig)
	if err != nil {
		return nil, fmt.Errorf("gmail thread session: connect: %w", err)
	}
	s, err := newGmailThreadSession(raw, cfg)
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	return s, nil
}

// newGmailThreadSession reads the greeting and authenticates over an already
// established (TLS) connection. Split out so tests can drive it over net.Pipe.
func newGmailThreadSession(conn net.Conn, cfg ClientConfig) (*GmailThreadSession, error) {
	timeout := cfg.ReadTimeout
	if timeout <= 0 || timeout > gmDefaultTimeout {
		timeout = gmDefaultTimeout
	}
	s := &GmailThreadSession{
		conn:        conn,
		r:           bufio.NewReaderSize(conn, 16*1024),
		cmdDeadline: timeout,
	}

	_ = s.conn.SetDeadline(time.Now().Add(timeout))
	greeting, err := s.readLine()
	if err != nil {
		return nil, fmt.Errorf("gmail thread session: greeting: %w", err)
	}
	if !strings.HasPrefix(greeting, "* OK") {
		return nil, fmt.Errorf("gmail thread session: unexpected greeting")
	}

	if err := s.authenticate(cfg); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *GmailThreadSession) authenticate(cfg ClientConfig) error {
	var mech string
	var ir []byte
	switch cfg.AuthType {
	case AuthTypeOAuth2:
		if cfg.AccessToken == "" {
			return fmt.Errorf("gmail thread session: OAuth2 requires an access token")
		}
		mech, ir, _ = NewXOAuth2Client(cfg.Username, cfg.AccessToken).Start()
	default:
		mech = "PLAIN"
		ir = []byte("\x00" + cfg.Username + "\x00" + cfg.Password)
	}
	line := mech + " " + base64.StdEncoding.EncodeToString(ir)
	if _, err := s.command("AUTHENTICATE "+line, nil); err != nil {
		// Never include the command (it carries the credential) in the error.
		return fmt.Errorf("gmail thread session: authentication failed: %w", err)
	}
	return nil
}

// FetchThreadIDs returns X-GM-THRID for the given UIDs of mailbox. UIDs the
// server does not report (expunged meanwhile) are absent from the result.
// expectedUIDValidity guards against mapping thread IDs onto a recreated
// mailbox; pass 0 to skip the check.
func (s *GmailThreadSession) FetchThreadIDs(mailbox string, expectedUIDValidity uint32, uids []uint32) (map[uint32]uint64, error) {
	if len(uids) == 0 {
		return map[uint32]uint64{}, nil
	}
	if err := s.examine(mailbox); err != nil {
		return nil, err
	}
	if expectedUIDValidity != 0 && s.selectedUV != 0 && s.selectedUV != expectedUIDValidity {
		return nil, fmt.Errorf("gmail thread session: UIDVALIDITY changed for %q", mailbox)
	}

	out := make(map[uint32]uint64, len(uids))
	_, err := s.command("UID FETCH "+FormatUIDSet(uids)+" (UID X-GM-THRID)", func(line string) {
		uid, thrid, ok := parseThreadFetchLine(line)
		if ok {
			out[uid] = thrid
		}
	})
	if err != nil {
		return nil, fmt.Errorf("gmail thread session: fetch: %w", err)
	}
	return out, nil
}

func (s *GmailThreadSession) examine(mailbox string) error {
	if s.selected == mailbox {
		return nil
	}
	name, err := quoteMailbox(mailbox)
	if err != nil {
		return err
	}
	var uv uint32
	_, err = s.command("EXAMINE "+name, func(line string) {
		if v, ok := parseUIDValidity(line); ok {
			uv = v
		}
	})
	if err != nil {
		s.selected = ""
		return fmt.Errorf("gmail thread session: examine %q: %w", mailbox, err)
	}
	s.selected = mailbox
	s.selectedUV = uv
	return nil
}

// Close logs out (best effort) and closes the connection.
func (s *GmailThreadSession) Close() error {
	if s.conn == nil {
		return nil
	}
	_ = s.conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = s.command("LOGOUT", nil)
	err := s.conn.Close()
	s.conn = nil
	return err
}

// command sends one tagged command and reads until its tagged completion.
// Untagged lines are passed to onUntagged. A "+" continuation request (only
// expected when AUTHENTICATE fails and the server sends an error challenge)
// is answered with an empty line, which aborts the exchange.
func (s *GmailThreadSession) command(cmd string, onUntagged func(string)) (string, error) {
	if s.conn == nil {
		return "", errors.New("session closed")
	}
	s.tag++
	tag := "g" + strconv.Itoa(s.tag)
	_ = s.conn.SetDeadline(time.Now().Add(s.cmdDeadline))
	if _, err := s.conn.Write([]byte(tag + " " + cmd + "\r\n")); err != nil {
		return "", err
	}
	for {
		line, err := s.readLine()
		if err != nil {
			return "", err
		}
		switch {
		case strings.HasPrefix(line, tag+" "):
			status := strings.TrimPrefix(line, tag+" ")
			if strings.HasPrefix(strings.ToUpper(status), "OK") {
				return status, nil
			}
			return "", fmt.Errorf("server replied: %s", truncate(status, 200))
		case strings.HasPrefix(line, "+"):
			if _, err := s.conn.Write([]byte("\r\n")); err != nil {
				return "", err
			}
		case strings.HasPrefix(line, "* "):
			if onUntagged != nil {
				onUntagged(line)
			}
		default:
			// Unknown line shape: ignore rather than guess.
		}
	}
}

// readLine reads one response line without its CRLF. Literals ({n}) are
// consumed and replaced by a placeholder: none of the items this session
// parses are ever sent as literals, so their content is irrelevant.
func (s *GmailThreadSession) readLine() (string, error) {
	var b strings.Builder
	for {
		part, err := s.readRawLine(gmMaxLineBytes - b.Len())
		if err != nil {
			return "", err
		}
		n, isLiteral := literalSize(part)
		if !isLiteral {
			b.WriteString(part)
			return b.String(), nil
		}
		if n > gmMaxLiteralBytes {
			return "", fmt.Errorf("literal too large (%d bytes)", n)
		}
		b.WriteString(part[:strings.LastIndexByte(part, '{')])
		b.WriteString("NIL")
		if _, err := s.r.Discard(n); err != nil {
			return "", err
		}
	}
}

func (s *GmailThreadSession) readRawLine(limit int) (string, error) {
	var b []byte
	for {
		chunk, isPrefix, err := s.r.ReadLine()
		if err != nil {
			return "", err
		}
		b = append(b, chunk...)
		if len(b) > limit {
			return "", errors.New("response line too long")
		}
		if !isPrefix {
			return string(b), nil
		}
	}
}

// literalSize reports whether line ends in a literal marker "{n}" or "{n+}".
func literalSize(line string) (int, bool) {
	if !strings.HasSuffix(line, "}") {
		return 0, false
	}
	open := strings.LastIndexByte(line, '{')
	if open < 0 {
		return 0, false
	}
	num := strings.TrimSuffix(line[open+1:len(line)-1], "+")
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// parseThreadFetchLine extracts UID and X-GM-THRID from an untagged FETCH
// response such as:
//
//   - 12 FETCH (X-GM-THRID 1278455344230334865 UID 4)
//
// Item order is not significant and other items (e.g. unsolicited FLAGS)
// are skipped.
func parseThreadFetchLine(line string) (uid uint32, thrid uint64, ok bool) {
	rest, found := strings.CutPrefix(line, "* ")
	if !found {
		return 0, 0, false
	}
	sp := strings.IndexByte(rest, ' ')
	if sp < 0 {
		return 0, 0, false
	}
	if _, err := strconv.ParseUint(rest[:sp], 10, 32); err != nil {
		return 0, 0, false
	}
	rest = rest[sp+1:]
	if len(rest) < 6 || !strings.EqualFold(rest[:6], "FETCH ") {
		return 0, 0, false
	}
	items, err := topLevelItems(strings.TrimSpace(rest[6:]))
	if err != nil {
		return 0, 0, false
	}

	var haveUID, haveThr bool
	for i := 0; i+1 < len(items); i += 2 {
		switch strings.ToUpper(items[i]) {
		case "UID":
			v, err := strconv.ParseUint(items[i+1], 10, 32)
			if err == nil && v > 0 {
				uid, haveUID = uint32(v), true
			}
		case "X-GM-THRID":
			v, err := strconv.ParseUint(items[i+1], 10, 64)
			if err == nil && v > 0 {
				thrid, haveThr = v, true
			}
		}
	}
	if !haveUID || !haveThr {
		return 0, 0, false
	}
	return uid, thrid, true
}

// topLevelItems splits "(A 1 B (x y) C "q")" into [A 1 B (x y) C "q"]:
// the space-separated tokens directly inside the outer parentheses, keeping
// nested lists and quoted strings intact as single tokens.
func topLevelItems(s string) ([]string, error) {
	if len(s) < 2 || s[0] != '(' || s[len(s)-1] != ')' {
		return nil, errors.New("not a parenthesized list")
	}
	s = s[1 : len(s)-1]
	var items []string
	depth, start := 0, -1
	inQuote, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inQuote = false
			}
			continue
		}
		switch c {
		case '"':
			inQuote = true
			if start < 0 {
				start = i
			}
		case '(', '[':
			if start < 0 {
				start = i
			}
			depth++
		case ')', ']':
			depth--
			if depth < 0 {
				return nil, errors.New("unbalanced list")
			}
		case ' ':
			if depth == 0 && start >= 0 {
				items = append(items, s[start:i])
				start = -1
			}
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if depth != 0 || inQuote {
		return nil, errors.New("unterminated list or string")
	}
	if start >= 0 {
		items = append(items, s[start:])
	}
	return items, nil
}

// parseUIDValidity reads "* OK [UIDVALIDITY n] ..." from an EXAMINE response.
func parseUIDValidity(line string) (uint32, bool) {
	upper := strings.ToUpper(line)
	i := strings.Index(upper, "[UIDVALIDITY ")
	if i < 0 {
		return 0, false
	}
	rest := line[i+len("[UIDVALIDITY "):]
	end := strings.IndexByte(rest, ']')
	if end < 0 {
		return 0, false
	}
	v, err := strconv.ParseUint(strings.TrimSpace(rest[:end]), 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}

// FormatUIDSet renders UIDs as a compact IMAP sequence set ("1:3,7,9:10").
func FormatUIDSet(uids []uint32) string {
	sorted := append([]uint32(nil), uids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var b strings.Builder
	for i := 0; i < len(sorted); {
		start := sorted[i]
		end := start
		j := i + 1
		for j < len(sorted) && (sorted[j] == end || sorted[j] == end+1) {
			end = sorted[j]
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatUint(uint64(start), 10))
		if end != start {
			b.WriteByte(':')
			b.WriteString(strconv.FormatUint(uint64(end), 10))
		}
		i = j
	}
	return b.String()
}

// quoteMailbox encodes a UTF-8 mailbox name as modified UTF-7 (RFC 3501
// §5.1.3, what go-imap sends for SELECT) and wraps it as a quoted string.
func quoteMailbox(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\r\n\x00") {
		return "", fmt.Errorf("invalid mailbox name")
	}
	enc := encodeModifiedUTF7(name)
	enc = strings.ReplaceAll(enc, `\`, `\\`)
	enc = strings.ReplaceAll(enc, `"`, `\"`)
	return `"` + enc + `"`, nil
}

var modifiedBase64 = base64.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,").WithPadding(base64.NoPadding)

func encodeModifiedUTF7(s string) string {
	var b strings.Builder
	var run []rune
	flush := func() {
		if len(run) == 0 {
			return
		}
		u := utf16.Encode(run)
		buf := make([]byte, 0, len(u)*2)
		for _, c := range u {
			buf = append(buf, byte(c>>8), byte(c))
		}
		b.WriteByte('&')
		b.WriteString(modifiedBase64.EncodeToString(buf))
		b.WriteByte('-')
		run = run[:0]
	}
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e {
			flush()
			if r == '&' {
				b.WriteString("&-")
			} else {
				b.WriteRune(r)
			}
			continue
		}
		run = append(run, r)
	}
	flush()
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
