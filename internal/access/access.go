// Package access holds the one function that decides whether a user may do
// something to a path. It knows nothing about HTTP or about disks.
package access

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
)

// ErrDenied means the user may not do this. It deliberately carries no detail.
var ErrDenied = errors.New("not allowed")

// Op is something a user can do to a path.
type Op uint8

const (
	List Op = iota
	Read
	Create
	Modify
	Rename
	Delete
	Share
	Copy
)

var opNames = [...]string{"list", "read", "create", "modify", "rename", "delete", "share", "copy"}

func (o Op) String() string {
	if int(o) < len(opNames) {
		return opNames[o]
	}
	return "unknown"
}

// Reserved is the name prefix of Shelflatch's own temporary files. Nobody can
// name, see or open such a file through the server.
const Reserved = ".shelflatch-"

// Perm is what a user may do in general, before any rule is looked at.
type Perm struct {
	Admin    bool `json:"admin"`
	Create   bool `json:"create"`
	Rename   bool `json:"rename"`
	Modify   bool `json:"modify"`
	Delete   bool `json:"delete"`
	Share    bool `json:"share"`
	Download bool `json:"download"`
}

// Can reports whether the permission alone allows op. Listing needs none.
func (p Perm) Can(op Op) bool {
	switch op {
	case List:
		return true
	case Read:
		return p.Download
	case Create, Copy:
		return p.Create
	case Modify:
		return p.Modify
	case Rename:
		return p.Rename
	case Delete:
		return p.Delete
	case Share:
		// A share hands out the content, so it also needs download.
		return p.Share && p.Download
	}
	return false
}

// Rule allows or denies paths. A plain rule covers the named path and all that
// is below it. A regex rule covers every path the expression matches. Paths
// start with "/" and are relative to the user's own folder.
type Rule struct {
	Allow bool   `json:"allow"`
	Regex bool   `json:"regex"`
	Path  string `json:"path"`

	// alt is the same path as the disk spells it. Set only on file systems
	// that ignore case.
	alt string
}

// Validate reports whether the rule can be evaluated.
func (r Rule) Validate() error {
	if !r.Regex {
		return nil
	}
	_, err := compile(r.Path)
	return err
}

var regexCache sync.Map // string -> *regexp.Regexp

func compile(expr string) (*regexp.Regexp, error) {
	if re, ok := regexCache.Load(expr); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid regular expression: %w", err)
	}
	regexCache.Store(expr, re)
	return re, nil
}

// matchPlain follows File Browser: whole path parts, an empty rule covers
// everything, and a rule ending in "/" covers only what is inside.
func matchPlain(rule, p string, fold bool) bool {
	if fold {
		rule, p = strings.ToLower(rule), strings.ToLower(p)
	}
	if p == rule {
		return true
	}
	if !strings.HasSuffix(rule, "/") {
		rule += "/"
	}
	return strings.HasPrefix(p, rule)
}

func (r Rule) matches(p string, fold bool) bool {
	if r.Regex {
		re, err := compile(r.Path)
		if err != nil {
			// Subjects are checked in New. If one slips through, a broken deny
			// rule denies and a broken allow rule allows nothing.
			return !r.Allow
		}
		return re.MatchString(p)
	}
	return matchPlain(r.Path, p, fold) || (r.alt != "" && matchPlain(r.alt, p, fold))
}

// Subject is one user as the decision function sees them.
type Subject struct {
	Perm         Perm
	Rules        []Rule // in order; the last match wins; default is allow
	HideDotfiles bool
	Fold         bool // the user's folder ignores case in names
}

// New builds a Subject. Rule sets are applied in the order given, so global
// rules go first and the user's own rules after them.
func New(perm Perm, hideDotfiles bool, ruleSets ...[]Rule) (*Subject, error) {
	s := &Subject{Perm: perm, HideDotfiles: hideDotfiles}
	for _, set := range ruleSets {
		for _, r := range set {
			if err := r.Validate(); err != nil {
				return nil, err
			}
			s.Rules = append(s.Rules, r)
		}
	}
	return s, nil
}

// Respelled returns a copy for a file system that ignores case. spell gives
// the on-disk spelling of a rule's path.
func (s *Subject) Respelled(spell func(string) string) *Subject {
	c := *s
	c.Fold = true
	c.Rules = make([]Rule, len(s.Rules))
	for i, r := range s.Rules {
		if !r.Regex && strings.HasPrefix(r.Path, "/") {
			alt := spell(r.Path)
			if strings.HasSuffix(r.Path, "/") && !strings.HasSuffix(alt, "/") {
				alt += "/"
			}
			if alt != r.Path {
				r.alt = alt
			}
		}
		c.Rules[i] = r
	}
	return &c
}

func (s *Subject) rulesAllow(p string, fold bool) bool {
	allow := true
	for _, r := range s.Rules {
		if r.matches(p, fold) {
			allow = r.Allow
		}
	}
	return allow
}

// Target is a path in the two forms that matter: as it was asked for, and as
// it really is on disk with every symbolic link resolved. Both start with "/"
// and are relative to the user's own folder.
type Target struct {
	Requested string
	Canonical string
	// Fold is set when the place holding the file ignores case, even if the
	// user's folder as a whole does not.
	Fold bool
	// Inner marks an item found while walking a folder the user acted on.
	// Hiding dotfiles is a display choice, so it does not block those.
	Inner bool
}

func isReserved(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if len(part) >= len(Reserved) && strings.EqualFold(part[:len(Reserved)], Reserved) {
			return true
		}
	}
	return false
}

// Decide is the single gate. Every file operation goes through it, and it
// returns nil only if the permission and every form of the path allow it.
func (s *Subject) Decide(op Op, t Target) error {
	if s == nil || !s.Perm.Can(op) {
		return ErrDenied
	}
	for _, p := range [2]string{t.Requested, t.Canonical} {
		if !strings.HasPrefix(p, "/") || path.Clean(p) != p || isReserved(p) {
			return ErrDenied
		}
		if !s.rulesAllow(p, s.Fold) || (t.Fold && !s.rulesAllow(p, true)) {
			return ErrDenied
		}
		if s.HideDotfiles && !t.Inner && strings.HasPrefix(path.Base(p), ".") {
			return ErrDenied
		}
	}
	// The top folder itself cannot be removed, moved or replaced.
	if t.Canonical == "/" || t.Requested == "/" {
		switch op {
		case Delete, Rename, Create, Modify, Copy:
			return ErrDenied
		}
	}
	return nil
}
