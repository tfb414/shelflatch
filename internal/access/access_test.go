package access

import "testing"

func all() Perm { return Perm{true, true, true, true, true, true, true} }

func at(p string) Target { return Target{Requested: p, Canonical: p} }

func TestRules(t *testing.T) {
	deny := func(p string) Rule { return Rule{Path: p} }
	allow := func(p string) Rule { return Rule{Path: p, Allow: true} }
	re := func(p string) Rule { return Rule{Path: p, Regex: true} }
	for _, c := range []struct {
		name  string
		rules []Rule
		path  string
		want  bool
	}{
		{"default allow", nil, "/a", true},
		{"exact", []Rule{deny("/a")}, "/a", false},
		{"below", []Rule{deny("/a")}, "/a/b/c", false},
		{"whole parts only", []Rule{deny("/a")}, "/ab", true},
		{"trailing slash covers inside", []Rule{deny("/a/")}, "/a/b", false},
		{"trailing slash leaves folder", []Rule{deny("/a/")}, "/a", true},
		{"empty rule covers all", []Rule{deny("")}, "/a", false},
		{"rule without slash never matches", []Rule{deny("a")}, "/a", true},
		{"last match wins allow", []Rule{deny("/"), allow("/pub")}, "/pub/x", true},
		{"last match wins deny", []Rule{allow("/pub"), deny("/")}, "/pub/x", false},
		{"deny all hides the rest", []Rule{deny("/"), allow("/pub")}, "/x", false},
		{"regex", []Rule{re(`\.key$`)}, "/a/b.key", false},
		{"regex miss", []Rule{re(`\.key$`)}, "/a/b.keys", true},
		{"case matters by default", []Rule{deny("/a")}, "/A", true},
	} {
		s, err := New(all(), false, c.rules)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Decide(Read, at(c.path)) == nil; got != c.want {
			t.Errorf("%s: %s allowed=%v, want %v", c.name, c.path, got, c.want)
		}
	}
}

func TestDecideChecksBothPaths(t *testing.T) {
	s, _ := New(all(), false, []Rule{{Path: "/secret"}})
	for _, tg := range []Target{
		{Requested: "/ok", Canonical: "/secret/x"},
		{Requested: "/secret/x", Canonical: "/ok"},
		{Requested: "ok", Canonical: "/ok"},
		{Requested: "/ok/../secret", Canonical: "/ok"},
		{Requested: "/" + Reserved + "x", Canonical: "/ok"},
		{Requested: "/SECRET/x", Canonical: "/ok", Fold: true},
		{},
	} {
		if s.Decide(List, tg) == nil {
			t.Errorf("%+v was allowed", tg)
		}
	}
}

func TestPermissions(t *testing.T) {
	need := map[Op]Perm{
		Read: {Download: true}, Create: {Create: true}, Copy: {Create: true}, Modify: {Modify: true},
		Rename: {Rename: true}, Delete: {Delete: true}, Share: {Share: true, Download: true},
	}
	for op, p := range need {
		s, _ := New(p, false)
		if s.Decide(op, at("/x")) != nil {
			t.Errorf("%v refused with its permission", op)
		}
		s, _ = New(Perm{Admin: true}, false)
		if s.Decide(op, at("/x")) == nil {
			t.Errorf("%v allowed for an admin without the permission", op)
		}
	}
	s, _ := New(Perm{Share: true}, false)
	if s.Decide(Share, at("/x")) == nil {
		t.Error("share allowed without download")
	}
	if (*Subject)(nil).Decide(List, at("/x")) == nil {
		t.Error("nil subject allowed")
	}
	s, _ = New(all(), false)
	if s.Decide(Delete, at("/")) == nil || s.Decide(Op(99), at("/x")) == nil {
		t.Error("deleting the top folder or an unknown operation was allowed")
	}
}

func TestBadRegexRejected(t *testing.T) {
	if _, err := New(all(), false, []Rule{{Regex: true, Path: "("}}); err == nil {
		t.Fatal("bad expression accepted")
	}
	s := &Subject{Perm: all(), Rules: []Rule{{Regex: true, Path: "("}}}
	if s.Decide(Read, at("/x")) == nil {
		t.Fatal("a broken deny rule must deny")
	}
}

func TestDotfiles(t *testing.T) {
	s, _ := New(all(), true)
	if s.Decide(List, at("/.git")) == nil {
		t.Error("dotfile listed")
	}
	if s.Decide(Delete, Target{Requested: "/a/.git", Canonical: "/a/.git", Inner: true}) != nil {
		t.Error("hidden inner item blocked a folder operation")
	}
	if s.Decide(List, at("/")) != nil {
		t.Error("top folder blocked")
	}
}
