package sync

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"github.com/hkdb/aerion/internal/database"
	imapPkg "github.com/hkdb/aerion/internal/imap"
	"github.com/hkdb/aerion/internal/message"
	"github.com/rs/zerolog"
)

// fakeGmailTLS is a minimal TLS IMAP server answering the side session's
// commands. threads maps UID -> X-GM-THRID; authOK toggles login success.
type fakeGmailTLS struct {
	ln      net.Listener
	threads map[uint32]uint64
	authOK  bool

	mu     gosync.Mutex
	logins int
	cmds   []string
}

func newFakeGmailTLS(t *testing.T, threads map[uint32]uint64) (*fakeGmailTLS, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	roots := x509.NewCertPool()
	roots.AddCert(cert)
	f := &fakeGmailTLS{ln: ln, threads: threads, authOK: true}
	go f.acceptLoop()
	return f, &tls.Config{RootCAs: roots, ServerName: "localhost"}
}

func (f *fakeGmailTLS) acceptLoop() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *fakeGmailTLS) handle(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	send := func(lines ...string) {
		for _, l := range lines {
			_, _ = c.Write([]byte(l + "\r\n"))
		}
	}
	send("* OK Gimap ready")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			continue
		}
		tag, cmd, _ := strings.Cut(line, " ")
		f.mu.Lock()
		f.cmds = append(f.cmds, cmd)
		authOK := f.authOK
		f.mu.Unlock()
		switch {
		case strings.HasPrefix(cmd, "AUTHENTICATE"):
			f.mu.Lock()
			f.logins++
			f.mu.Unlock()
			if !authOK {
				send(tag + " NO [AUTHENTICATIONFAILED] Invalid credentials")
				continue
			}
			send(tag + " OK authenticated")
		case strings.HasPrefix(cmd, "EXAMINE"):
			send("* OK [UIDVALIDITY 5] UIDs valid", tag+" OK [READ-ONLY] selected")
		case strings.HasPrefix(cmd, "UID FETCH "):
			set := strings.Fields(strings.TrimPrefix(cmd, "UID FETCH "))[0]
			seq := 1
			for _, part := range strings.Split(set, ",") {
				lo, hi, isRange := strings.Cut(part, ":")
				a, _ := strconv.Atoi(lo)
				b := a
				if isRange {
					b, _ = strconv.Atoi(hi)
				}
				for u := a; u <= b; u++ {
					if thr, ok := f.threads[uint32(u)]; ok {
						send("* " + strconv.Itoa(seq) + " FETCH (X-GM-THRID " +
							strconv.FormatUint(thr, 10) + " UID " + strconv.Itoa(u) + ")")
						seq++
					}
				}
			}
			send(tag + " OK Success")
		case strings.HasPrefix(cmd, "LOGOUT"):
			send("* BYE", tag+" OK bye")
			return
		default:
			send(tag + " BAD unexpected")
		}
	}
}

func newGmThreadTestEngine(t *testing.T, f *fakeGmailTLS, tlsCfg *tls.Config) (*Engine, *message.Store, string, string) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	const accountID, folderID = "acct-1", "folder-1"
	if _, err := db.Exec(`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username)
		VALUES (?, 'T', 'me@example.com', 'localhost', 'localhost', 'me@example.com')`, accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO folders (id, account_id, name, path, folder_type)
		VALUES (?, ?, 'INBOX', 'INBOX', 'inbox')`, folderID, accountID); err != nil {
		t.Fatal(err)
	}
	store := message.NewStore(db)

	port := f.ln.Addr().(*net.TCPAddr).Port
	pool := imapPkg.NewPool(imapPkg.DefaultPoolConfig(), func(string) (*imapPkg.ClientConfig, error) {
		return &imapPkg.ClientConfig{
			Host: "localhost", Port: port, Security: imapPkg.SecurityTLS,
			Username: "me@example.com", AuthType: imapPkg.AuthTypeOAuth2, AccessToken: "tok",
			TLSConfig: tlsCfg, ConnectTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second,
		}, nil
	})
	e := &Engine{pool: pool, messageStore: store, log: zerolog.Nop()}
	return e, store, accountID, folderID
}

func seedMsg(t *testing.T, s *message.Store, accountID, folderID, id string, uid uint32, msgID, inReplyTo string) {
	t.Helper()
	m := &message.Message{ID: id, AccountID: accountID, FolderID: folderID, UID: uid,
		MessageID: msgID, InReplyTo: inReplyTo, ThreadID: msgID, Date: time.Now()}
	if err := s.Create(m); err != nil {
		t.Fatal(err)
	}
}

func convThreads(t *testing.T, s *message.Store, folderID string) map[string]int {
	t.Helper()
	got := map[string]int{}
	for uid := uint32(1); uid <= 4; uid++ {
		m, err := s.GetByUID(folderID, uid)
		if err != nil || m == nil {
			t.Fatalf("GetByUID(%d): %v", uid, err)
		}
		got[m.ThreadID]++
	}
	return got
}

func TestAssignGmailThreadIDs_BackfillsAndGroupsLikeGmail(t *testing.T) {
	// UIDs 1 and 2 share a subject but no headers (Gmail groups them);
	// 3 replies to 1 by header but Gmail split it off (subject changed);
	// 4 is unrelated.
	f, tlsCfg := newFakeGmailTLS(t, map[uint32]uint64{1: 900, 2: 900, 3: 901, 4: 902})
	e, store, acct, folder := newGmThreadTestEngine(t, f, tlsCfg)
	seedMsg(t, store, acct, folder, "m1", 1, "<1@x>", "")
	seedMsg(t, store, acct, folder, "m2", 2, "<2@x>", "")
	seedMsg(t, store, acct, folder, "m3", 3, "<3@x>", "<1@x>")
	seedMsg(t, store, acct, folder, "m4", 4, "<4@x>", "")

	e.assignGmailThreadIDs(context.Background(), acct, folder, "INBOX", 5)

	got := convThreads(t, store, folder)
	want := map[string]int{"gmthr:900": 2, "gmthr:901": 1, "gmthr:902": 1}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("threads = %v, want %v", got, want)
		}
	}

	// Nothing left to resolve: a second pass sends no FETCH.
	f.mu.Lock()
	before := len(f.cmds)
	f.mu.Unlock()
	e.assignGmailThreadIDs(context.Background(), acct, folder, "INBOX", 5)
	f.mu.Lock()
	after := len(f.cmds)
	f.mu.Unlock()
	if after != before {
		t.Fatalf("second pass sent %d commands, want 0", after-before)
	}
}

func TestAssignGmailThreadIDs_AuthFailureBacksOff(t *testing.T) {
	f, tlsCfg := newFakeGmailTLS(t, map[uint32]uint64{1: 900})
	f.authOK = false
	e, store, acct, folder := newGmThreadTestEngine(t, f, tlsCfg)
	seedMsg(t, store, acct, folder, "m1", 1, "<1@x>", "")

	e.assignGmailThreadIDs(context.Background(), acct, folder, "INBOX", 5)
	e.assignGmailThreadIDs(context.Background(), acct, folder, "INBOX", 5)

	f.mu.Lock()
	logins := f.logins
	f.mu.Unlock()
	if logins != 1 {
		t.Fatalf("logins = %d, want 1 (second pass must back off)", logins)
	}
	m, _ := store.GetByUID(folder, 1)
	if m.ThreadID != "<1@x>" {
		t.Fatalf("header thread must be kept on failure, got %q", m.ThreadID)
	}
}
