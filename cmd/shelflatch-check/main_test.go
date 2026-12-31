package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.etcd.io/bbolt"

	"github.com/tfb414/shelflatch/internal/importer"
)

func check(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	return run(args, &out, &errOut), out.String(), errOut.String()
}

// copyDB puts a copy in a folder of its own, read-only where that works.
func copyDB(t *testing.T, from string) string {
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "filebrowser.db")
	if err := os.WriteFile(p, b, 0o400); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestShowsLimits(t *testing.T) {
	db := copyDB(t, "../../testdata/old.db")
	before, _ := os.ReadFile(db)
	code, out, errOut := check(db)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"11 users", "  reader\n    folder  /team\n", "deny /private", "Rule for everyone: deny /global-secret", "10 work (2 with a password), 1 expired, 1 blocked"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	after, _ := os.ReadFile(db)
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Error("the database was changed")
	}
	if l, _ := os.ReadDir(filepath.Dir(db)); len(l) != 1 {
		t.Errorf("left files behind: %v", l)
	}
}

// Every text in the report is replaced by a marker. None may get through.
func TestHideNamesHoldsNoText(t *testing.T) {
	const mark = "ZQX"
	r := importer.Report{Login: mark, GlobalRules: []string{mark, "deny regex " + mark}}
	for _, off := range []bool{false, true} {
		r.Users = append(r.Users, importer.UserReport{Name: mark, Scope: "/" + mark, Permissions: []string{"admin", mark}, Rules: []string{"allow " + mark}, Notes: []string{mark}, Disabled: off})
	}
	items := []importer.Item{{What: mark, Detail: mark, Flag: mark}, {What: "User " + mark, Detail: mark}, {What: "No admin", Detail: mark}}
	r.Decisions, r.NotCarried = items, items
	s := summarize(&r)
	var text bytes.Buffer
	printSummary(&text, s)
	j, _ := json.Marshal(s)
	if all := text.String() + string(j); strings.Contains(all, mark) {
		t.Errorf("text got through:\n%s", all)
	}
	if s.Users != 2 || s.Admins != 1 || s.Limited != 1 || s.SwitchedOff != 1 || s.RegexRules != 1 {
		t.Errorf("wrong counts: %+v", s)
	}
}

func TestHideNamesOnRealDatabase(t *testing.T) {
	for _, file := range []string{"old.db", "old-v2.12.db"} {
		db := copyDB(t, "../../testdata/"+file)
		raw, err := importer.Read(db)
		if err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"--hide-names", db}, {db, "--hide-names", "--json"}} {
			code, out, errOut := check(args...)
			if code != 0 || out == "" {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			for _, u := range raw.Users {
				var o struct{ Username, Scope string }
				json.Unmarshal(u, &o)
				// "admin" and "regex" are also words of the summary itself.
				if o.Username != "admin" && o.Username != "regex" && strings.Contains(out, o.Username) {
					t.Errorf("%s: holds the user name %q", file, o.Username)
				}
				if s := strings.Trim(o.Scope, "./"); s != "" && strings.Contains(out, s) {
					t.Errorf("%s: holds the folder %q", file, o.Scope)
				}
			}
			if strings.Contains(out, "/") || strings.Contains(out, "secret") {
				t.Errorf("%s: holds a path:\n%s", file, out)
			}
		}
	}
}

func TestHideNamesInErrors(t *testing.T) {
	// Two users with one name: the message quotes the name.
	db := filepath.Join(t.TempDir(), "zqx-dir.db")
	b, err := bbolt.Open(db, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.Update(func(tx *bbolt.Tx) error {
		c, _ := tx.CreateBucket([]byte("config"))
		c.Put([]byte("version"), []byte("2"))
		c.Put([]byte("settings"), []byte(`{"authMethod":"json"}`))
		u, _ := tx.CreateBucket([]byte("User"))
		u.Put([]byte("1"), []byte(`{"id":1,"username":"zqx \"twin\""}`))
		return u.Put([]byte("2"), []byte(`{"id":2,"username":"zqx \"twin\""}`))
	})
	b.Close()
	if code, _, e := check(db); code != 1 || !strings.Contains(e, "zqx") {
		t.Fatalf("the test is wrong: exit %d, %s", code, e)
	}
	for _, args := range [][]string{{"--hide-names", db}, {"--hide-names", db + ".missing"}, {"--hide-names", "--files", db, db}} {
		if code, out, e := check(args...); code != 1 || out != "" || strings.Contains(e, "zqx") || strings.Contains(e, "twin") {
			t.Errorf("%v: exit %d, %s%s", args[1:], code, out, e)
		}
	}
}

func TestBadInput(t *testing.T) {
	dir := t.TempDir()
	empty, text := filepath.Join(dir, "empty"), filepath.Join(dir, "text")
	os.WriteFile(empty, nil, 0o600)
	os.WriteFile(text, []byte(strings.Repeat("not a database ", 9000)), 0o600)
	for _, p := range []string{empty, text, dir, filepath.Join(dir, "none")} {
		if code, out, e := check(p); code != 1 || out != "" || !strings.HasPrefix(e, "Cannot check this file: ") {
			t.Errorf("%s: exit %d, %s%s", p, code, out, e)
		}
	}
	for _, args := range [][]string{{}, {"a", "b"}, {"--nope", "a"}} {
		if code, _, e := check(args...); code != 1 || !strings.Contains(e, "shelflatch-check [options]") {
			t.Errorf("%v: exit %d, %s", args, code, e)
		}
	}
	if code, out, _ := check("--help"); code != 0 || !strings.Contains(out, "--hide-names") {
		t.Error("no help")
	}
}

func TestControlCharacters(t *testing.T) {
	if got := clean("a\x1b[2Jb\u202ec\u009bd é"); got != "a?[2Jb?c?d é" {
		t.Errorf("%q", got)
	}
}
