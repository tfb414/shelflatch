package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.etcd.io/bbolt"
	"golang.org/x/crypto/bcrypt"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/store"
)

const hash = "$2a$10$O4mEMeOL/nit6zqe.WQXauLRbRlzb3IgLHsa26Pf0N/GiU9b.wK1m"

func raw(users, links []string, settings, server string) *Raw {
	r := &Raw{Settings: []byte(settings), Server: []byte(server), Ver: []byte("2"), Auth: []byte(`{"recaptcha":null}`)}
	for _, u := range users {
		r.Users = append(r.Users, []byte(u))
	}
	for _, l := range links {
		r.Links = append(r.Links, []byte(l))
	}
	return r
}

const (
	jsonAuth = `{"authMethod":"json"}`
	admin    = `{"id":1,"username":"admin","password":"` + hash + `","scope":"/","perm":{"admin":true,"download":true,"share":true}}`
)

func user(extra string) string {
	return `{"id":2,"username":"bob","password":"` + hash + `","perm":{"download":true}` + extra + `}`
}

func TestFailClosed(t *testing.T) {
	for name, extra := range map[string]string{
		"bad regex":           `,"scope":"/bob","rules":[{"regex":true,"regexp":{"raw":"("}}]`,
		"regex without value": `,"scope":"/bob","rules":[{"regex":true,"regexp":null}]`,
		"scope upwards":       `,"scope":"../bob"`,
		"scope hidden up":     `,"scope":"/a/../../b"`,
		"windows upwards":     `,"scope":"a\\..\\b"`,
		"control characters":  `,"scope":"/a\u0000b"`,
	} {
		p, err := Convert(raw([]string{admin, user(extra)}, nil, jsonAuth, `{}`), "", time.Now())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		u := p.Users[1]
		if !u.Disabled || len(p.Report.Decisions) != 1 || p.Report.Decisions[0].Flag != FlagLoss {
			t.Errorf("%s: not switched off: %+v", name, p.Report.Decisions)
		}
		// Even if someone switches the account on again, nothing opens.
		s, err := access.New(u.Perm, false, u.Rules)
		if err != nil {
			t.Fatal(err)
		}
		if s.Decide(access.List, access.Target{Requested: "/", Canonical: "/"}) == nil {
			t.Errorf("%s: the account opens the whole folder when switched on", name)
		}
	}
}

func TestRefusals(t *testing.T) {
	for name, r := range map[string]*Raw{
		"version":          {Ver: []byte("3"), Settings: []byte(jsonAuth), Users: [][]byte{[]byte(admin)}},
		"no version":       {Settings: []byte(jsonAuth), Users: [][]byte{[]byte(admin)}},
		"no settings":      {Ver: []byte("2"), Users: [][]byte{[]byte(admin)}},
		"no users":         raw(nil, nil, jsonAuth, `{}`),
		"global bad regex": raw([]string{admin}, nil, `{"authMethod":"json","rules":[{"regex":true,"regexp":{"raw":"["}}]}`, `{}`),
		"unknown login":    raw([]string{admin}, nil, `{"authMethod":"magic"}`, `{}`),
		"same name":        raw([]string{admin, strings.Replace(user(""), "bob", "admin", 1)}, nil, jsonAuth, `{}`),
		"same number":      raw([]string{admin, strings.Replace(user(""), `"id":2`, `"id":1`, 1)}, nil, jsonAuth, `{}`),
		"wrong type":       raw([]string{admin, `{"id":2,"username":"x","rules":"all"}`}, nil, jsonAuth, `{}`),
		"broken link":      raw([]string{admin}, []string{`{"hash":7}`}, jsonAuth, `{}`),
		"proxy no header":  raw([]string{admin}, nil, `{"authMethod":"proxy"}`, `{}`),
	} {
		if _, err := Convert(r, "", time.Now()); err == nil {
			t.Errorf("%s: imported", name)
		}
	}
}

func TestDecisions(t *testing.T) {
	for _, c := range []struct{ settings, server, flag string }{
		{jsonAuth, `{}`, ""},
		{`{"authMethod":"noauth"}`, `{}`, FlagNoAuth},
		{`{"authMethod":"hook"}`, `{}`, FlagLoss},
		{jsonAuth, `{"followExternalSymlinks":true}`, FlagLoss},
	} {
		p, err := Convert(raw([]string{admin}, nil, c.settings, c.server), "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if c.flag == "" {
			if len(p.Report.Decisions) != 0 {
				t.Errorf("needless question: %+v", p.Report.Decisions)
			}
			continue
		}
		if len(p.Report.Settled()) != 1 || len(p.Report.Settled(c.flag)) != 0 {
			t.Errorf("%s %s: %+v", c.settings, c.server, p.Report.Decisions)
		}
	}
}

func TestLinks(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	links := []string{
		`{"hash":"ok","path":"/a/","userID":1,"expire":0}`,
		`{"hash":"later","path":"b","userID":1,"expire":1800000001}`,
		`{"hash":"pw","path":"/a","userID":1,"expire":0,"password_hash":"` + hash + `","token":"tok"}`,
		`{"hash":"old","path":"/a","userID":1,"expire":1800000000}`,
		`{"hash":"orphan","path":"/a","userID":9,"expire":0}`,
		`{"hash":"up","path":"/../a","userID":1,"expire":0}`,
		`{"hash":"lostpw","path":"/a","userID":1,"expire":0,"token":"tok"}`,
		`{"hash":"badpw","path":"/a","userID":1,"expire":0,"password_hash":"plain"}`,
	}
	p, err := Convert(raw([]string{admin}, links, jsonAuth, `{}`), "", now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range p.Shares {
		ids = append(ids, s.ID+" "+s.Path)
	}
	if !slices.Equal(ids, []string{"ok /a", "later /b", "pw /a"}) {
		t.Errorf("kept %v", ids)
	}
	l := p.Report.Links
	if l.Working != 3 || l.WithPassword != 1 || l.Expired != 1 || l.Dead != 4 {
		t.Errorf("counts %+v", l)
	}
	j, _ := json.Marshal(p.Report)
	for _, secret := range []string{hash, "tok\"", "later", "orphan"} {
		if strings.Contains(string(j), secret) {
			t.Errorf("the report shows %q", secret)
		}
	}
}

func TestReadAndWrite(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.db")
	db, err := bbolt.Open(old, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	db.Update(func(tx *bbolt.Tx) error {
		c, _ := tx.CreateBucket([]byte("config"))
		c.Put([]byte("version"), []byte("2"))
		c.Put([]byte("settings"), []byte(jsonAuth))
		c.Put([]byte("server"), []byte(`{"tokenExpirationTime":"30m"}`))
		u, _ := tx.CreateBucket([]byte("User"))
		u.Put([]byte{7}, []byte(strings.Replace(admin, `"id":1`, `"id":7`, 1)))
		u.CreateBucket([]byte("__storm_index_Username"))
		return u.Put([]byte("__storm_x"), []byte("noise"))
	})
	if _, err := Read(old); !errors.Is(err, ErrLocked) {
		t.Errorf("open database: %v", err)
	}
	db.Close()
	before, _ := os.ReadFile(old)
	r, err := Read(old)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Convert(r, dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "new.db")
	if err := p.Write(file); err != nil {
		t.Fatal(err)
	}
	if p.Write(file) == nil {
		t.Error("overwrote an existing database")
	}
	after, _ := os.ReadFile(old)
	if string(before) != string(after) {
		t.Error("the old database changed")
	}
	s, err := store.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.UserByName("admin")
	if err != nil || u.ID != 7 || u.Hash != hash {
		t.Errorf("%+v %v", u, err)
	}
	set, _ := s.Settings()
	if set.SessionIdle != 30*time.Minute {
		t.Errorf("session length %v", set.SessionIdle)
	}
	n := store.User{Name: "new", Scope: "/"}
	if err := s.SaveUser(&n); err != nil || n.ID != 8 {
		t.Errorf("new user got number %d, %v", n.ID, err)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("state is readable by others: %v", fi.Mode())
	}
	s.Close()
	if _, err := Read(file); !errors.Is(err, ErrNotOld) {
		t.Errorf("our own database read as old: %v", err)
	}
	for name, content := range map[string]string{"empty": "", "text": strings.Repeat("hello ", 5000)} {
		f := filepath.Join(dir, name)
		os.WriteFile(f, []byte(content), 0o600)
		if _, err := Read(f); err == nil {
			t.Errorf("%s: read as a database", name)
		}
	}
	// Damaged files give an error or a partial result, never a crash.
	for i := 0; i < len(before); i += 97 {
		b := slices.Clone(before)
		for k := i; k < min(i+16, len(b)); k++ {
			b[k] ^= 0xff
		}
		f := filepath.Join(dir, "damaged")
		os.WriteFile(f, b, 0o600)
		if r, err := Read(f); err == nil {
			Convert(r, "", time.Now())
		}
	}
}

// reference is a second, separate reading of the original's rules, written
// from its behaviour. It is used to check that nobody gains access.
func reference(j []byte, global []byte, p string) (allowed bool, perm map[string]bool) {
	var u struct {
		Rules []map[string]any
		Perm  map[string]bool
	}
	var g struct{ Rules []map[string]any }
	json.Unmarshal(j, &u)
	json.Unmarshal(global, &g)
	allowed = true
	for _, r := range append(g.Rules, u.Rules...) {
		get := func(m map[string]any, k string) any {
			for n, v := range m {
				if strings.EqualFold(n, k) {
					return v
				}
			}
			return nil
		}
		hit := false
		if b, _ := get(r, "regex").(bool); b {
			m, _ := get(r, "regexp").(map[string]any)
			raw, _ := get(m, "raw").(string)
			hit = regexp.MustCompile(raw).MatchString(p)
		} else {
			rp, _ := get(r, "path").(string)
			hit = p == rp || strings.HasPrefix(p, strings.TrimSuffix(rp, "/")+"/")
		}
		if hit {
			allowed, _ = get(r, "allow").(bool)
		}
	}
	return allowed, u.Perm
}

func FuzzImport(f *testing.F) {
	f.Add([]byte(user(`,"scope":"/bob","rules":[{"path":"/x"},{"regex":true,"allow":true,"regexp":{"raw":"^/x/y"}}]`)), []byte(jsonAuth), []byte(`{"hash":"h","path":"/a","userID":2}`), "/x/y")
	f.Add([]byte(user(`,"scope":"../x"`)), []byte(`{"authMethod":"json","rules":[{"path":""},{"allow":true,"path":"/pub/"}]}`), []byte(`{"hash":"h","userID":2,"token":"t"}`), "/pub/a")
	f.Add([]byte(user(`,"scope":".","rules":[{"path":"x"},{"path":"/","allow":false}]`)), []byte(jsonAuth), []byte(`{}`), "/")
	f.Fuzz(func(t *testing.T, u, settings, link []byte, p string) {
		plan, err := Convert(raw([]string{admin, string(u)}, []string{string(link)}, string(settings), `{}`), "", time.Now())
		if err != nil {
			return
		}
		got := plan.Users[1]
		for _, s := range plan.Shares {
			var l struct{ Token, Password_hash string }
			json.Unmarshal(link, &l)
			if s.Hash == "" && (l.Token != "" || l.Password_hash != "") {
				t.Fatalf("link lost its password: %s", link)
			}
		}
		sub, err := access.New(got.Perm, got.HideDotfiles, plan.Settings.Rules, got.Rules)
		if err != nil {
			t.Fatalf("imported rules cannot be evaluated: %v", err)
		}
		p = path.Clean("/" + p)
		if got.Disabled {
			if len(got.Rules) == 1 && got.Rules[0] == shut[0] && sub.Decide(access.List, access.Target{Requested: p, Canonical: p}) == nil {
				t.Fatalf("%q opens for a switched-off user", p)
			}
			return
		}
		if n := strings.Count(string(u), "\"rules\""); n > 1 || strings.Count(strings.ToLower(string(u)), "\"perm\"") > 1 || strings.Count(strings.ToLower(string(settings)), "rules") > 1 || strings.Count(strings.ToLower(string(u)), "rules") > 1 {
			return // repeated keys: the two readings are not comparable
		}
		var o struct{ Scope string }
		json.Unmarshal(u, &o)
		if want := path.Join("/", o.Scope); got.Scope != want {
			t.Fatalf("scope %q became %q", o.Scope, got.Scope)
		}
		allowed, perm := reference(u, settings, p)
		for op, name := range map[access.Op]string{access.List: "", access.Read: "download", access.Create: "create", access.Modify: "modify", access.Rename: "rename", access.Delete: "delete", access.Share: "share"} {
			ok := allowed
			if name != "" {
				has := false
				for k, v := range perm {
					has = has || (strings.EqualFold(k, name) && v)
				}
				ok = ok && has
			}
			if sub.Decide(op, access.Target{Requested: p, Canonical: p}) == nil && !ok {
				t.Fatalf("%v on %q allowed, the original denies it\nuser %s\nsettings %s", op, p, u, settings)
			}
		}
	})
}

func ExampleReport_Settled() {
	r := Report{Decisions: []Item{{What: "No login", Flag: FlagNoAuth}}}
	fmt.Println(len(r.Settled()), len(r.Settled(FlagNoAuth)))
	// Output: 1 0
}

// A database made by File Browser v2.12.0, from March 2021.
func TestDatabaseFromYearsAgo(t *testing.T) {
	raw, err := Read("../../testdata/old-v2.12.db")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Convert(raw, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Report.Settled()) != 0 {
		t.Errorf("needs decisions: %v", p.Report.Decisions)
	}
	if l := p.Report.Links; l.Working != 2 || l.WithPassword != 1 || l.Dead != 0 {
		t.Errorf("links: %+v", l)
	}
	for _, u := range p.Users {
		if bcrypt.CompareHashAndPassword([]byte(u.Hash), []byte("fixture-"+u.Name+"-pw")) != nil {
			t.Errorf("the password of %s does not work", u.Name)
		}
		if u.Name == "bob" && (u.Scope != "/team" || u.Perm.Delete || u.Perm.Admin || len(u.Rules) != 1 || u.Rules[0].Allow || u.Rules[0].Path != "/private") {
			t.Errorf("bob became %+v", u)
		}
	}
	if len(p.Users) != 2 {
		t.Errorf("%d users", len(p.Users))
	}
}
