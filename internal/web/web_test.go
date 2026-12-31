package web

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
)

func init() {
	hashCost = bcrypt.MinCost
	dummy, _ = bcrypt.GenerateFromPassword([]byte("no such user"), hashCost)
}

const pw = "correct horse battery"

var full = access.Perm{Create: true, Rename: true, Modify: true, Delete: true, Share: true, Download: true}

type site struct {
	t    *testing.T
	root string
	st   *store.Store
	srv  *Server
	http *httptest.Server
}

func newSite(t *testing.T, change func(*Config, *store.Settings)) *site {
	t.Helper()
	root := t.TempDir()
	for p, c := range map[string]string{"bob/a.txt": "alpha", "bob/dir/b.txt": "beta", "bob/secret/s.txt": "SECRET", "alice/hers.txt": "hers", "bob/page.html": "<script>alert(1)</script>", "bob/pic.svg": "<svg onload='alert(1)'/>", "bob/p.png": "png", "bob/d.pdf": "%PDF-1.4"} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(c), 0o644)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h, err := HashPassword(pw, 1)
	if err != nil {
		t.Fatal(err)
	}
	adm := full
	adm.Admin = true
	for _, u := range []store.User{{Name: "admin", Scope: "/", Perm: adm}, {Name: "bob", Scope: "/bob", Perm: full, Rules: []access.Rule{{Path: "/secret"}}}, {Name: "alice", Scope: "/alice", Perm: full}} {
		u.Hash = h
		if err := st.SaveUser(&u); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Store: st, Root: root}
	if change != nil {
		set, _ := st.Settings()
		change(&cfg, &set)
		st.SaveSettings(set)
	}
	s := &site{t: t, root: root, st: st}
	if s.srv, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	s.http = httptest.NewServer(s.srv.Handler())
	t.Cleanup(s.http.Close)
	return s
}

type browser struct {
	*site
	c *http.Client
}

func (s *site) visitor() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{s, &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (s *site) as(name string) *browser {
	s.t.Helper()
	b := s.visitor()
	if code, body, _ := b.do("POST", "/api/login", map[string]string{"username": name, "password": pw}); code != 200 {
		s.t.Fatalf("login as %s: %d %s", name, code, body)
	}
	return b
}

func (b *browser) do(method, p string, body any, h ...string) (int, string, http.Header) {
	b.t.Helper()
	var r io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(v)
	default:
		j, _ := json.Marshal(v)
		r = bytes.NewReader(j)
	}
	q, err := http.NewRequest(method, b.http.URL+p, r)
	if err != nil {
		b.t.Fatal(err)
	}
	for i := 0; i+1 < len(h); i += 2 {
		if h[i] == "Host" {
			q.Host = h[i+1]
		}
		q.Header.Set(h[i], h[i+1])
	}
	a, err := b.c.Do(q)
	if err != nil {
		b.t.Fatal(err)
	}
	defer a.Body.Close()
	out, _ := io.ReadAll(a.Body)
	return a.StatusCode, string(out), a.Header
}

func (b *browser) want(code int, method, p string, body any, h ...string) string {
	b.t.Helper()
	got, out, _ := b.do(method, p, body, h...)
	if got != code {
		b.t.Errorf("%s %s: %d, want %d: %.200s", method, p, got, code, out)
	}
	return out
}

func field(t *testing.T, body, name string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("%v in %q", err, body)
	}
	s, _ := m[name].(string)
	return s
}

func (s *site) userJSON(name string, change func(map[string]any)) (string, map[string]any) {
	u, err := s.st.UserByName(name)
	if err != nil {
		s.t.Fatal(err)
	}
	j, _ := json.Marshal(show(u))
	m := map[string]any{}
	json.Unmarshal(j, &m)
	delete(m, "id")
	delete(m, "note")
	m["currentPassword"] = pw
	change(m)
	return "/api/users/" + formatID(u.ID), m
}

func TestSessionEnds(t *testing.T) {
	s := newSite(t, nil)
	adm := s.as("admin")
	b := s.as("bob")
	b.want(200, "GET", "/api/me", nil)

	// A copied cookie is worthless after logging out.
	u, _ := url.Parse(s.http.URL)
	stolen := b.c.Jar.Cookies(u)
	b.want(204, "POST", "/api/logout", nil)
	thief := s.visitor()
	thief.c.Jar.SetCookies(u, stolen)
	thief.want(401, "GET", "/api/me", nil)

	// Password change: every other browser is out, the current one stays.
	b, other := s.as("bob"), s.as("bob")
	old := b.c.Jar.Cookies(u)
	b.want(403, "POST", "/api/password", map[string]string{"current": "wrong", "new": "another good password"})
	b.want(400, "POST", "/api/password", map[string]string{"current": pw, "new": "short"})
	other.want(200, "GET", "/api/me", nil)
	b.want(204, "POST", "/api/password", map[string]string{"current": pw, "new": pw})
	other.want(401, "GET", "/api/me", nil)
	b.want(200, "GET", "/api/me", nil)
	thief.c.Jar.SetCookies(u, old)
	thief.want(401, "GET", "/api/me", nil)

	// Changes by an admin.
	for name, change := range map[string]func(map[string]any){
		"scope":    func(m map[string]any) { m["scope"] = "/alice" },
		"perm":     func(m map[string]any) { m["perm"] = access.Perm{Download: true} },
		"disabled": func(m map[string]any) { m["disabled"] = true },
	} {
		b := s.as("bob")
		p, m := s.userJSON("bob", change)
		adm.want(200, "PUT", p, m)
		b.want(401, "GET", "/api/me", nil)
		p, m = s.userJSON("bob", func(m map[string]any) { m["scope"], m["perm"], m["disabled"] = "/bob", full, false })
		adm.want(200, "PUT", p, m)
		if name == "" {
			t.Fatal()
		}
	}
	b = s.as("bob")
	p, _ := s.userJSON("bob", func(map[string]any) {})
	adm.want(403, "DELETE", p, map[string]string{"currentPassword": "wrong"})
	adm.want(204, "DELETE", p, map[string]string{"currentPassword": pw})
	b.want(401, "GET", "/api/me", nil)
	b.want(401, "GET", "/api/raw?path=/a.txt", nil)
}

func TestSessionListAndRevoke(t *testing.T) {
	s := newSite(t, nil)
	a, b, al := s.as("bob"), s.as("bob"), s.as("alice")
	list := func(b *browser, q string) (ids []string, cur string) {
		var v []struct {
			ID      string
			Current bool
		}
		json.Unmarshal([]byte(b.want(200, "GET", "/api/sessions"+q, nil)), &v)
		for _, x := range v {
			ids = append(ids, x.ID)
			if x.Current {
				cur = x.ID
			}
		}
		return
	}
	ids, mine := list(a, "")
	if len(ids) != 2 {
		t.Fatalf("bob sees %d sessions", len(ids))
	}
	_, his := list(b, "")
	al.want(404, "DELETE", "/api/sessions/"+his, nil)
	al.want(403, "GET", "/api/sessions?all=1", nil)
	a.want(204, "DELETE", "/api/sessions/"+his, nil)
	b.want(401, "GET", "/api/me", nil)
	a.want(200, "GET", "/api/me", nil)
	adm := s.as("admin")
	adm.want(204, "DELETE", "/api/sessions/"+mine, nil)
	a.want(401, "GET", "/api/me", nil)
	// The identifier shown in the list does not work as a cookie.
	if len(mine) == 43 {
		t.Error("the list shows the session ID itself")
	}
}

func TestSessionExpiry(t *testing.T) {
	s := newSite(t, func(_ *Config, set *store.Settings) {
		set.SessionIdle, set.SessionMax = 300*time.Millisecond, time.Second
	})
	b := s.as("bob")
	for range 4 {
		time.Sleep(120 * time.Millisecond)
		b.want(200, "GET", "/api/me", nil) // use keeps it alive
	}
	time.Sleep(400 * time.Millisecond)
	b.want(401, "GET", "/api/me", nil)
	b = s.as("bob")
	end := time.Now().Add(1100 * time.Millisecond)
	for time.Now().Before(end) {
		time.Sleep(100 * time.Millisecond)
		b.do("GET", "/api/me", nil)
	}
	b.want(401, "GET", "/api/me", nil) // but not for ever
}

func TestLoginLimits(t *testing.T) {
	s := newSite(t, nil)
	v := s.visitor()
	bad := func(user string) string {
		_, out, _ := v.do("POST", "/api/login", map[string]string{"username": user, "password": "nope"})
		return out
	}
	if a, b := bad("bob"), bad("nobody"); a != b {
		t.Errorf("the answers give away which names exist: %s / %s", a, b)
	}
	for range accountLimit {
		bad("bob")
	}
	v.want(429, "POST", "/api/login", map[string]string{"username": "bob", "password": pw})
	s.as("alice") // others are not affected
	for i := range addressLimit {
		bad("user" + strconv.Itoa(i))
	}
	s.visitor().want(429, "POST", "/api/login", map[string]string{"username": "admin", "password": pw})
}

func TestLoginLimitKeepsKnownUserIn(t *testing.T) {
	s := newSite(t, func(c *Config, _ *store.Settings) { c.Proxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")} })
	home := s.visitor()
	good := map[string]string{"username": "bob", "password": pw}
	home.want(200, "POST", "/api/login", good, "X-Forwarded-For", "10.0.0.1")
	for range accountLimit + 2 {
		s.visitor().do("POST", "/api/login", map[string]string{"username": "bob", "password": "x"}, "X-Forwarded-For", "10.6.6.6")
	}
	s.visitor().want(429, "POST", "/api/login", good, "X-Forwarded-For", "10.7.7.7")
	home.want(200, "POST", "/api/login", good, "X-Forwarded-For", "10.0.0.1")
}

func TestForwardedHeaderNeedsProxy(t *testing.T) {
	s := newSite(t, nil)
	v := s.visitor()
	for i := range addressLimit {
		v.do("POST", "/api/login", map[string]string{"username": "u" + strconv.Itoa(i), "password": "x"}, "X-Forwarded-For", "10.0.0."+strconv.Itoa(i))
	}
	v.want(429, "POST", "/api/login", map[string]string{"username": "alice", "password": pw}, "X-Forwarded-For", "10.9.9.9")
}

func TestProxyLogin(t *testing.T) {
	hdr := func(c *Config, set *store.Settings) { set.AuthHeader = "X-Remote-User" }
	s := newSite(t, hdr) // no trusted proxy: the header means nothing
	s.visitor().want(401, "GET", "/api/me", nil, "X-Remote-User", "admin")
	s = newSite(t, func(c *Config, set *store.Settings) {
		hdr(c, set)
		c.Proxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	v := s.visitor()
	v.want(200, "GET", "/api/me", nil, "X-Remote-User", "bob")
	v.want(401, "GET", "/api/me", nil, "X-Remote-User", "nobody")
	v.want(401, "GET", "/api/me", nil)
	v.want(403, "POST", "/api/login", map[string]string{"username": "bob", "password": pw})
}

func TestScopeAndRules(t *testing.T) {
	s := newSite(t, nil)
	b := s.as("bob")
	if out := b.want(200, "GET", "/api/raw?path=/a.txt", nil); out != "alpha" {
		t.Errorf("content %q", out)
	}
	for _, p := range []string{"/secret/s.txt", "/secret", "/dir/../secret/s.txt", "/../alice/hers.txt", "../alice/hers.txt", "/%2e%2e/alice/hers.txt", "/secret/../secret/s.txt", "secret/s.txt", "//secret//s.txt"} {
		for _, e := range []string{"/api/raw?path=", "/api/files?path=", "/api/text?path=", "/api/zip?path="} {
			if code, out, _ := b.do("GET", e+p, nil); code == 200 || strings.Contains(out, "SECRET") || strings.Contains(out, "hers") {
				t.Errorf("%s%s: %d %s", e, p, code, out)
			}
		}
	}
	// "/../alice" is refused, never tidied into bob's folder or alice's.
	b.want(400, "GET", "/api/raw?path=/../alice/hers.txt", nil)
	if out := b.want(200, "GET", "/api/files?path=/", nil); strings.Contains(out, "secret") {
		t.Error("the list shows a denied folder")
	}
	b.want(403, "GET", "/api/users", nil)
	b.want(403, "GET", "/api/settings", nil)
	b.want(403, "POST", "/api/users", map[string]string{})
	b.want(403, "PUT", "/api/settings", map[string]any{"rules": []any{}})
	s.visitor().want(401, "GET", "/api/files?path=/", nil)
}

func TestAdminKeepsAnAdmin(t *testing.T) {
	s := newSite(t, nil)
	adm := s.as("admin")
	p, m := s.userJSON("admin", func(m map[string]any) { m["disabled"] = true })
	adm.want(409, "PUT", p, m)
	adm.want(409, "DELETE", p, map[string]string{"currentPassword": pw})
	p, m = s.userJSON("bob", func(m map[string]any) { m["currentPassword"] = "wrong" })
	adm.want(403, "PUT", p, m)
	for name, change := range map[string]func(map[string]any){
		"bad regex":    func(m map[string]any) { m["rules"] = []access.Rule{{Regex: true, Path: "("}} },
		"missing dir":  func(m map[string]any) { m["scope"] = "/nowhere" },
		"up":           func(m map[string]any) { m["scope"] = "/bob/.." },
		"empty scope":  func(m map[string]any) { m["scope"] = "" },
		"share only":   func(m map[string]any) { m["perm"] = access.Perm{Share: true} },
		"no name":      func(m map[string]any) { m["name"] = " " },
		"short pw":     func(m map[string]any) { m["password"] = "short" },
		"extra fields": func(m map[string]any) { m["hash"] = "x" },
	} {
		p, m := s.userJSON("bob", change)
		if code, out, _ := adm.do("PUT", p, m); code != 400 {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	p, m = s.userJSON("bob", func(m map[string]any) { m["name"] = "alice" })
	adm.want(409, "PUT", p, m)
	if out := adm.want(200, "GET", "/api/users", nil); strings.Contains(out, "$2a$") {
		t.Error("the user list shows password hashes")
	}
}

func TestShareFollowsOwner(t *testing.T) {
	s := newSite(t, nil)
	adm, b, v := s.as("admin"), s.as("bob"), s.visitor()
	mk := func(m map[string]any) string { return field(t, b.want(201, "POST", "/api/shares", m), "id") }
	dir := mk(map[string]any{"path": "/dir"})
	top := mk(map[string]any{"path": "/"})
	file := mk(map[string]any{"path": "/a.txt"})
	if len(dir) < 22 {
		t.Errorf("link address %q is too short", dir)
	}
	if out := v.want(200, "GET", "/api/public/dl/"+file, nil); out != "alpha" {
		t.Error(out)
	}
	v.want(200, "GET", "/api/public/dl/"+file+"/any-name.txt", nil)
	v.want(200, "GET", "/api/public/dl/"+dir+"/b.txt", nil)
	v.want(200, "GET", "/api/public/share/"+dir, nil)
	v.want(403, "GET", "/api/public/dl/"+top+"/secret/s.txt", nil)
	if _, out, _ := v.do("GET", "/api/public/dl/"+top, nil); strings.Contains(out, "SECRET") {
		t.Error("the archive holds a denied file")
	}
	for _, p := range []string{"/%2e%2e/a.txt", "/..%2fa.txt", "/x%2f..%2f..%2fa.txt"} {
		if code, out, _ := v.do("GET", "/api/public/dl/"+dir+p, nil); code == 200 || strings.Contains(out, "alpha") {
			t.Errorf("%s left the shared folder: %d", p, code)
		}
	}
	v.want(404, "GET", "/api/public/dl/nope", nil)
	b.want(403, "POST", "/api/shares", map[string]any{"path": "/secret"})
	b.want(404, "POST", "/api/shares", map[string]any{"path": "/later.txt"})
	b.want(400, "POST", "/api/shares", map[string]any{"path": "/a.txt", "expires": time.Now().Add(-time.Hour)})

	// Rules and rights count from the moment they change.
	p, m := s.userJSON("bob", func(m map[string]any) { m["rules"] = []access.Rule{{Path: "/secret"}, {Path: "/dir"}} })
	adm.want(200, "PUT", p, m)
	v.want(404, "GET", "/api/public/dl/"+dir+"/b.txt", nil)
	p, m = s.userJSON("bob", func(m map[string]any) {
		m["rules"] = []access.Rule{}
		m["perm"] = access.Perm{Download: true}
	})
	adm.want(200, "PUT", p, m)
	v.want(404, "GET", "/api/public/dl/"+file, nil)
	p, m = s.userJSON("bob", func(m map[string]any) { m["perm"] = full })
	adm.want(200, "PUT", p, m)
	v.want(200, "GET", "/api/public/dl/"+file, nil)
	p, m = s.userJSON("bob", func(m map[string]any) { m["disabled"] = true })
	adm.want(200, "PUT", p, m)
	v.want(404, "GET", "/api/public/dl/"+file, nil)
	p, m = s.userJSON("bob", func(m map[string]any) { m["disabled"] = false })
	adm.want(200, "PUT", p, m)

	// A link does not come back to life with a new file of the same name,
	// whoever removed the old one.
	adm.want(204, "DELETE", "/api/files?path=/bob/a.txt", nil)
	os.WriteFile(filepath.Join(s.root, "bob/a.txt"), []byte("something else"), 0o644)
	v.want(404, "GET", "/api/public/dl/"+file, nil)
	b = s.as("bob")
	b.want(204, "POST", "/api/move", map[string]any{"from": "/dir", "to": "/dir2"})
	os.MkdirAll(filepath.Join(s.root, "bob/dir"), 0o755)
	v.want(404, "GET", "/api/public/share/"+dir, nil)

	al := s.as("alice")
	al.want(404, "DELETE", "/api/shares/"+top, nil)
	b.want(204, "DELETE", "/api/shares/"+top, nil)
	v.want(404, "GET", "/api/public/share/"+top, nil)
}

func TestSharePassword(t *testing.T) {
	s := newSite(t, nil)
	b, v := s.as("bob"), s.visitor()
	id := field(t, b.want(201, "POST", "/api/shares", map[string]any{"path": "/dir", "password": "open sesame"}), "id")
	id2 := field(t, b.want(201, "POST", "/api/shares", map[string]any{"path": "/a.txt", "password": "other"}), "id")
	if out := v.want(401, "GET", "/api/public/share/"+id, nil); strings.Contains(out, "b.txt") {
		t.Error("names shown without the password")
	}
	v.want(401, "GET", "/api/public/dl/"+id+"/b.txt", nil)
	v.want(401, "GET", "/api/public/dl/"+id+"/b.txt?token=", nil)
	v.want(200, "GET", "/api/public/dl/"+id+"/b.txt", nil, "X-Share-Password", "open%20sesame") // as the original's scripts do
	v.want(401, "POST", "/api/public/unlock/"+id, map[string]string{"password": "wrong"})
	v.want(204, "POST", "/api/public/unlock/"+id, map[string]string{"password": "open sesame"})
	v.want(200, "GET", "/api/public/dl/"+id+"/b.txt", nil)
	v.want(401, "GET", "/api/public/dl/"+id2, nil)
	w := s.visitor()
	for range accountLimit {
		w.do("POST", "/api/public/unlock/"+id2, map[string]string{"password": "guess"})
	}
	w.want(429, "POST", "/api/public/unlock/"+id2, map[string]string{"password": "other"})
	if out := b.want(200, "GET", "/api/shares", nil); strings.Contains(out, "$2a$") {
		t.Error("the list shows the password hash")
	}
}

func TestShareExpiry(t *testing.T) {
	s := newSite(t, nil)
	b, v := s.as("bob"), s.visitor()
	id := field(t, b.want(201, "POST", "/api/shares", map[string]any{"path": "/a.txt", "expires": time.Now().Add(400 * time.Millisecond)}), "id")
	v.want(200, "GET", "/api/public/dl/"+id, nil)
	time.Sleep(500 * time.Millisecond)
	v.want(404, "GET", "/api/public/dl/"+id, nil)
}

func TestUpload(t *testing.T) {
	s := newSite(t, nil)
	b := s.as("bob")
	start := func(m map[string]any) string { return field(t, b.want(201, "POST", "/api/uploads", m), "id") }
	b.want(409, "POST", "/api/uploads", map[string]any{"path": "/a.txt", "size": 3})
	b.want(403, "POST", "/api/uploads", map[string]any{"path": "/secret/x", "size": 3})
	b.want(400, "POST", "/api/uploads", map[string]any{"path": "/../alice/x", "size": 3})
	b.want(400, "POST", "/api/uploads", map[string]any{"path": "/n", "size": -1})
	id := start(map[string]any{"path": "/new/deep/f.bin", "size": 6})
	up := "/api/uploads/" + id
	b.want(400, "PATCH", up, "abc")
	b.want(409, "PATCH", up, "abc", "Upload-Offset", "3")
	b.want(413, "PATCH", up, "abcdefg", "Upload-Offset", "0")
	b.want(200, "PATCH", up, "abc", "Upload-Offset", "0")
	s.as("alice").want(404, "PATCH", up, "def", "Upload-Offset", "3")
	s.as("admin").want(404, "GET", up, nil)
	if out := b.want(200, "GET", up, nil); !strings.Contains(out, `"offset":3`) {
		t.Error(out)
	}
	if out := b.want(200, "GET", "/api/files?path=/new/deep", nil); !strings.Contains(out, `"items":[]`) {
		t.Errorf("unfinished upload is visible: %s", out)
	}
	if out := b.want(200, "PATCH", up, "def", "Upload-Offset", "3"); !strings.Contains(out, `"done":true`) {
		t.Error(out)
	}
	if out := b.want(200, "GET", "/api/raw?path=/new/deep/f.bin", nil); out != "abcdef" {
		t.Error(out)
	}
	b.want(404, "PATCH", up, "x", "Upload-Offset", "6")
	b.want(201, "POST", "/api/uploads", map[string]any{"path": "/empty", "size": 0})
	b.want(200, "GET", "/api/raw?path=/empty", nil)

	// Cancelled and abandoned uploads leave nothing behind.
	id = start(map[string]any{"path": "/c", "size": 6})
	b.want(204, "DELETE", "/api/uploads/"+id, nil)
	start(map[string]any{"path": "/d", "size": 6})
	time.Sleep(5 * time.Millisecond)
	s.srv.sweepOnce(time.Millisecond)
	ents, _ := os.ReadDir(filepath.Join(s.root, "bob"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), access.Reserved) || e.Name() == "c" || e.Name() == "d" {
			t.Errorf("left behind: %s", e.Name())
		}
	}

	// Without the right to change files, nothing is replaced.
	p, m := s.userJSON("bob", func(m map[string]any) { m["perm"] = access.Perm{Create: true, Download: true} })
	s.as("admin").want(200, "PUT", p, m)
	b = s.as("bob")
	b.want(403, "POST", "/api/uploads", map[string]any{"path": "/a.txt", "size": 3, "overwrite": true})
	b.want(403, "PUT", "/api/text", map[string]any{"path": "/a.txt", "text": "x"})
}

func TestHeadersKeepUploadsHarmless(t *testing.T) {
	s := newSite(t, nil)
	b := s.as("bob")
	id := field(t, b.want(201, "POST", "/api/shares", map[string]any{"path": "/"}), "id")
	for _, name := range []string{"page.html", "pic.svg", "p.png", "d.pdf", "a.txt"} {
		for _, p := range []string{"/api/raw?inline=1&path=/" + name, "/api/public/dl/" + id + "/" + name + "?inline=1"} {
			code, _, h := b.do("GET", p, nil)
			ct, csp := h.Get("Content-Type"), h.Get("Content-Security-Policy")
			if code != 200 || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script-src") {
				t.Errorf("%s: %d %q %q", p, code, ct, csp)
			}
			active := strings.HasSuffix(name, "html") || strings.HasSuffix(name, "svg")
			if active && (ct != "application/octet-stream" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment")) {
				t.Errorf("%s would be shown as a page: %s", p, ct)
			}
			if !strings.Contains(csp, "sandbox") && ct != "application/pdf" {
				t.Errorf("%s has no sandbox", p)
			}
		}
	}
	_, page, h := b.do("GET", "/files/page.html", nil)
	if !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") || strings.Contains(h.Get("Content-Security-Policy"), "unsafe") || !strings.Contains(page, "app.js") {
		t.Error("the interface is not served with its policy")
	}
	_, _, h = s.visitor().do("POST", "/api/login", map[string]string{"username": "bob", "password": pw})
	if c := h.Get("Set-Cookie"); !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "SameSite=Lax") {
		t.Error("cookie", c)
	}
}

func TestOriginOfRequests(t *testing.T) {
	s := newSite(t, nil)
	b := s.as("bob")
	for _, h := range [][]string{{"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}, {"Origin", "https://evil.example"}} {
		b.want(403, "DELETE", "/api/files?path=/a.txt", nil, h...)
		b.want(403, "POST", "/api/mkdir", map[string]string{"path": "/x"}, h...)
	}
	b.want(201, "POST", "/api/mkdir", map[string]string{"path": "/x"}, "Sec-Fetch-Site", "same-origin")
	_, _, h := b.do("GET", "/api/files?path=/", nil, "Origin", "https://evil.example")
	for k := range h {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Errorf("sent %s", k)
		}
	}
}

func TestText(t *testing.T) {
	s := newSite(t, nil)
	b := s.as("bob")
	tag := field(t, b.want(200, "GET", "/api/text?path=/a.txt", nil), "tag")
	b.want(200, "PUT", "/api/text", map[string]string{"path": "/a.txt", "text": "newer", "tag": tag})
	b.want(409, "PUT", "/api/text", map[string]string{"path": "/a.txt", "text": "stale", "tag": tag})
	b.want(404, "PUT", "/api/text", map[string]string{"path": "/none.txt", "text": "x"})
	if out := b.want(200, "GET", "/api/raw?path=/a.txt", nil); out != "newer" {
		t.Error(out)
	}
}

func TestBaseURL(t *testing.T) {
	s := newSite(t, func(c *Config, _ *store.Settings) { c.BaseURL = "/files/" })
	v := s.visitor()
	v.want(302, "GET", "/files", nil)
	v.want(302, "GET", "/", nil)
	v.want(200, "GET", "/health", nil)
	if out := v.want(200, "GET", "/files/files/x", nil); !strings.Contains(out, `src="/files/assets/`) {
		t.Error(out)
	}
	_, _, h := v.do("POST", "/files/api/login", map[string]string{"username": "bob", "password": pw})
	if !strings.Contains(h.Get("Set-Cookie"), "Path=/files;") {
		t.Error(h.Get("Set-Cookie"))
	}
	v.want(200, "GET", "/files/api/me", nil)
	v.want(404, "GET", "/api/me", nil)
}

func TestNoAuth(t *testing.T) {
	s := newSite(t, func(c *Config, _ *store.Settings) { c.NoAuth = true })
	if out := s.visitor().want(200, "GET", "/api/me", nil); !strings.Contains(out, `"name":"admin"`) {
		t.Error(out)
	}
}

// Only these packages may touch the disk.
func TestOnlyVFSOpensFiles(t *testing.T) {
	allowed := map[string]bool{"vfs": true, "store": true, "importer": true}
	files, _ := filepath.Glob("../*/*.go")
	if len(files) < 8 {
		t.Fatalf("found only %d files", len(files))
	}
	for _, f := range files {
		pkg := filepath.Base(filepath.Dir(f))
		if allowed[pkg] || strings.HasSuffix(f, "_test.go") {
			continue
		}
		a, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range a.Imports {
			switch p := strings.Trim(i.Path.Value, `"`); p {
			case "os", "io/ioutil", "os/exec", "path/filepath":
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

// When data stops arriving the server must say so. An empty "200 OK" would
// look like success.
func TestStalledUpload(t *testing.T) {
	defer func(d time.Duration) { uploadIdle = d }(uploadIdle)
	uploadIdle = 100 * time.Millisecond
	s := newSite(t, nil)
	b := s.as("bob")
	id := field(t, b.want(201, "POST", "/api/uploads", map[string]any{"path": "/slow", "size": 10}), "id")
	u, _ := url.Parse(s.http.URL)
	c, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "PATCH /api/uploads/%s HTTP/1.1\r\nHost: x\r\nCookie: %s\r\nUpload-Offset: 0\r\nContent-Length: 10\r\n\r\nabcd", id, b.c.Jar.Cookies(u)[0])
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 408 {
		t.Errorf("a stalled upload got %d", r.StatusCode)
	}
	if out := b.want(200, "GET", "/api/uploads/"+id, nil); !strings.Contains(out, `"offset":4`) {
		t.Errorf("what arrived was not kept: %s", out)
	}
	b.want(200, "PATCH", "/api/uploads/"+id, "efghij", "Upload-Offset", "4")
}

func TestSecureCookieBehindProxy(t *testing.T) {
	s := newSite(t, nil)
	for proto, want := range map[string]bool{"https": true, "http": false, "": false} {
		_, _, h := s.visitor().do("POST", "/api/login", map[string]string{"username": "bob", "password": pw}, "X-Forwarded-Proto", proto)
		if got := strings.Contains(h.Get("Set-Cookie"), "; Secure"); got != want {
			t.Errorf("%q: Secure is %v", proto, got)
		}
	}
}
