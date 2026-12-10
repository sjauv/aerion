package imap

import (
	"bufio"
	"encoding/base64"
	"net"
	"strings"
	"testing"
)

func TestParseThreadFetchLine(t *testing.T) {
	cases := []struct {
		line  string
		uid   uint32
		thrid uint64
		ok    bool
	}{
		{"* 12 FETCH (X-GM-THRID 1278455344230334865 UID 4)", 4, 1278455344230334865, true},
		{"* 12 FETCH (UID 4 X-GM-THRID 1278455344230334865)", 4, 1278455344230334865, true},
		{"* 3 fetch (uid 9 x-gm-thrid 42)", 9, 42, true},
		{`* 3 FETCH (FLAGS (\Seen $Label "x y") UID 9 X-GM-THRID 42)`, 9, 42, true},
		{"* 3 FETCH (X-GM-THRID 18446744073709551615 UID 1)", 1, 18446744073709551615, true},
		{"* 3 FETCH (FLAGS (\\Seen))", 0, 0, false},       // unsolicited flag update
		{"* 3 FETCH (UID 9)", 0, 0, false},                // no thread id
		{"* 3 FETCH (X-GM-THRID 42)", 0, 0, false},        // no UID
		{"* 3 FETCH (UID 0 X-GM-THRID 42)", 0, 0, false},  // invalid UID
		{"* 3 FETCH (UID 9 X-GM-THRID abc)", 0, 0, false}, // not a number
		{"* 3 FETCH (UID 9 X-GM-THRID 42", 0, 0, false},   // unterminated
		{"* 3 EXISTS", 0, 0, false},                       // other untagged
		{"* OK [UIDVALIDITY 1] UIDs valid", 0, 0, false},  // other untagged
		{"g1 OK Success", 0, 0, false},                    // tagged
		{`* 3 FETCH (UID 9 X-GM-THRID 42 BODY[HEADER] NIL)`, 9, 42, true},
	}
	for _, c := range cases {
		uid, thrid, ok := parseThreadFetchLine(c.line)
		if ok != c.ok || uid != c.uid || thrid != c.thrid {
			t.Errorf("parseThreadFetchLine(%q) = (%d, %d, %v), want (%d, %d, %v)",
				c.line, uid, thrid, ok, c.uid, c.thrid, c.ok)
		}
	}
}

func TestFormatUIDSet(t *testing.T) {
	cases := []struct {
		in   []uint32
		want string
	}{
		{[]uint32{1}, "1"},
		{[]uint32{3, 1, 2}, "1:3"},
		{[]uint32{1, 2, 3, 7, 9, 10}, "1:3,7,9:10"},
		{[]uint32{5, 5, 6}, "5:6"},
		{[]uint32{10, 1}, "1,10"},
	}
	for _, c := range cases {
		if got := FormatUIDSet(c.in); got != c.want {
			t.Errorf("FormatUIDSet(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestQuoteMailbox(t *testing.T) {
	cases := map[string]string{
		"INBOX":            `"INBOX"`,
		"[Gmail]/All Mail": `"[Gmail]/All Mail"`,
		"Entwürfe":         `"Entw&APw-rfe"`,
		"R&D":              `"R&-D"`,
		"日本語":              `"&ZeVnLIqe-"`,
		`a"b\c`:            `"a\"b\\c"`,
	}
	for in, want := range cases {
		got, err := quoteMailbox(in)
		if err != nil || got != want {
			t.Errorf("quoteMailbox(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "a\r\nb", "a\x00"} {
		if _, err := quoteMailbox(bad); err == nil {
			t.Errorf("quoteMailbox(%q) should fail", bad)
		}
	}
}

func TestParseUIDValidity(t *testing.T) {
	if v, ok := parseUIDValidity("* OK [UIDVALIDITY 11] UIDs valid."); !ok || v != 11 {
		t.Fatalf("got %d, %v", v, ok)
	}
	if _, ok := parseUIDValidity("* OK [UIDNEXT 5] Predicted"); ok {
		t.Fatal("UIDNEXT must not parse as UIDVALIDITY")
	}
}

// fakeGmail runs a scripted IMAP server on one end of a net.Pipe. handler
// receives each client command line (tag included) and returns the response
// lines to send (without CRLF). It records every command received.
type fakeGmail struct {
	commands []string
}

func (f *fakeGmail) serve(t *testing.T, conn net.Conn, handler func(tag, cmd string) []string) {
	t.Helper()
	w := bufio.NewWriter(conn)
	r := bufio.NewReader(conn)
	send := func(lines ...string) {
		for _, l := range lines {
			_, _ = w.WriteString(l + "\r\n")
		}
		_ = w.Flush()
	}
	send("* OK Gimap ready for requests")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue // client's answer to a "+" challenge
		}
		f.commands = append(f.commands, line)
		tag, cmd, _ := strings.Cut(line, " ")
		send(handler(tag, cmd)...)
		if strings.HasPrefix(cmd, "LOGOUT") {
			_ = conn.Close()
			return
		}
	}
}

func gmailHandler(uidValidity string) func(tag, cmd string) []string {
	return func(tag, cmd string) []string {
		switch {
		case strings.HasPrefix(cmd, "AUTHENTICATE XOAUTH2 "):
			ir, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(cmd, "AUTHENTICATE XOAUTH2 "))
			if string(ir) != "user=me@example.com\x01auth=Bearer tok\x01\x01" {
				return []string{"+ eyJzdGF0dXMiOiI0MDAifQ==", tag + " NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)"}
			}
			return []string{"* CAPABILITY IMAP4rev1 X-GM-EXT-1", tag + " OK me@example.com authenticated (Success)"}
		case strings.HasPrefix(cmd, "EXAMINE "):
			return []string{
				`* FLAGS (\Answered \Flagged \Draft \Deleted \Seen $NotPhishing)`,
				"* OK [UIDVALIDITY " + uidValidity + "] UIDs valid.",
				"* 3 EXISTS",
				tag + " OK [READ-ONLY] [Gmail]/All Mail selected. (Success)",
			}
		case strings.HasPrefix(cmd, "UID FETCH "):
			return []string{
				"* 1 FETCH (X-GM-THRID 1001 UID 10)",
				"* 2 FETCH (UID 11 X-GM-THRID 1001)",
				`* 2 FETCH (FLAGS (\Seen))`,
				"* 3 FETCH (X-GM-THRID 2002 UID 15 MODSEQ (99))",
				tag + " OK Success",
			}
		case strings.HasPrefix(cmd, "LOGOUT"):
			return []string{"* BYE LOGOUT Requested", tag + " OK 73 good day (Success)"}
		}
		return []string{tag + " BAD unexpected"}
	}
}

func oauthCfg(token string) ClientConfig {
	return ClientConfig{Username: "me@example.com", AuthType: AuthTypeOAuth2, AccessToken: token}
}

func TestGmailThreadSession_FetchThreadIDs(t *testing.T) {
	client, server := net.Pipe()
	f := &fakeGmail{}
	go f.serve(t, server, gmailHandler("7"))

	s, err := newGmailThreadSession(client, oauthCfg("tok"))
	if err != nil {
		t.Fatalf("newGmailThreadSession: %v", err)
	}
	got, err := s.FetchThreadIDs("[Gmail]/All Mail", 7, []uint32{15, 10, 11, 12})
	if err != nil {
		t.Fatalf("FetchThreadIDs: %v", err)
	}
	want := map[uint32]uint64{10: 1001, 11: 1001, 15: 2002}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("uid %d: got %d, want %d", k, got[k], v)
		}
	}

	// Same mailbox again: no second EXAMINE.
	if _, err := s.FetchThreadIDs("[Gmail]/All Mail", 7, []uint32{10}); err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	_ = s.Close()

	var examines, fetches int
	for _, c := range f.commands {
		if strings.Contains(c, " EXAMINE ") {
			examines++
			if !strings.HasSuffix(c, `EXAMINE "[Gmail]/All Mail"`) {
				t.Errorf("unexpected EXAMINE: %q", c)
			}
		}
		if strings.Contains(c, " UID FETCH ") {
			fetches++
		}
		if strings.Contains(c, " SELECT ") || strings.Contains(c, " STORE ") || strings.Contains(c, "BODY") {
			t.Errorf("session must stay read-only and header-free, sent %q", c)
		}
	}
	if examines != 1 || fetches != 2 {
		t.Fatalf("examines=%d fetches=%d, want 1 and 2", examines, fetches)
	}
	if want := "g3 UID FETCH 10:12,15 (UID X-GM-THRID)"; f.commands[2] != want {
		t.Fatalf("fetch command = %q, want %q", f.commands[2], want)
	}
}

func TestGmailThreadSession_AuthFailure(t *testing.T) {
	client, server := net.Pipe()
	f := &fakeGmail{}
	go f.serve(t, server, gmailHandler("7"))

	_, err := newGmailThreadSession(client, oauthCfg("wrong"))
	if err == nil {
		t.Fatal("expected authentication failure")
	}
	if strings.Contains(err.Error(), "wrong") || strings.Contains(err.Error(), "Bearer") {
		t.Fatalf("error leaks the credential: %v", err)
	}
	_ = client.Close()
}

func TestGmailThreadSession_UIDValidityMismatch(t *testing.T) {
	client, server := net.Pipe()
	f := &fakeGmail{}
	go f.serve(t, server, gmailHandler("8"))

	s, err := newGmailThreadSession(client, oauthCfg("tok"))
	if err != nil {
		t.Fatalf("newGmailThreadSession: %v", err)
	}
	defer s.Close()
	if _, err := s.FetchThreadIDs("INBOX", 7, []uint32{1}); err == nil {
		t.Fatal("expected UIDVALIDITY mismatch error")
	}
}

func TestGmailThreadSession_PlainAuth(t *testing.T) {
	client, server := net.Pipe()
	f := &fakeGmail{}
	go f.serve(t, server, func(tag, cmd string) []string {
		if strings.HasPrefix(cmd, "AUTHENTICATE PLAIN ") {
			ir, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(cmd, "AUTHENTICATE PLAIN "))
			if string(ir) == "\x00me@example.com\x00app pass" {
				return []string{tag + " OK authenticated"}
			}
			return []string{tag + " NO bad"}
		}
		return gmailHandler("1")(tag, cmd)
	})
	s, err := newGmailThreadSession(client, ClientConfig{Username: "me@example.com", Password: "app pass"})
	if err != nil {
		t.Fatalf("plain auth: %v", err)
	}
	_ = s.Close()
}

func TestGmailThreadSession_LiteralIsSkipped(t *testing.T) {
	client, server := net.Pipe()
	go func() {
		w := bufio.NewWriter(server)
		r := bufio.NewReader(server)
		_, _ = w.WriteString("* OK ready\r\n")
		_ = w.Flush()
		_, _ = r.ReadString('\n') // AUTHENTICATE
		_, _ = w.WriteString("g1 OK done\r\n")
		_ = w.Flush()
		_, _ = r.ReadString('\n') // EXAMINE
		_, _ = w.WriteString("* OK [UIDVALIDITY 1] ok\r\ng2 OK selected\r\n")
		_ = w.Flush()
		_, _ = r.ReadString('\n') // UID FETCH
		// 7-byte literal "ab)\r\ncd" that looks like list syntax and a line end.
		_, _ = w.WriteString("* 1 FETCH (X-GM-LABELS {7}\r\nab)\r\ncd UID 5 X-GM-THRID 77)\r\ng3 OK done\r\n")
		_ = w.Flush()
	}()
	s, err := newGmailThreadSession(client, oauthCfg("tok"))
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	got, err := s.FetchThreadIDs("INBOX", 1, []uint32{5})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if got[5] != 77 {
		t.Fatalf("literal content must not confuse parsing, got %v", got)
	}
	_ = client.Close()
}
