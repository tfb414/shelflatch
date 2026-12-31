// Command shelflatch-check shows what is in the database of an original File
// Browser: who may see which folder, the rules and the share links. It opens
// the file read-only, writes nothing and never uses the network.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/tfb414/shelflatch/internal/importer"
)

var version = "dev"

const usage = `Shows what a File Browser database holds, without changing it.

  shelflatch-check [options] filebrowser.db

  --hide-names   leave out names, folders and rules, to share the result
  --files DIR    also check that the folder of each user exists below DIR
  --json         the same as JSON
  --version      show the version

Stop File Browser first, or check a copy of the file.
Exit code: 0 everything can move, 3 some points need a decision, 1 failed.
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errOut io.Writer) int {
	f := flag.NewFlagSet("shelflatch-check", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	hide := f.Bool("hide-names", false, "")
	files := f.String("files", "", "")
	asJSON := f.Bool("json", false, "")
	showVersion := f.Bool("version", false, "")
	// Options may also follow the file name.
	var names []string
	for rest := args; ; {
		if err := f.Parse(rest); errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(out, usage)
			return 0
		} else if err != nil {
			fmt.Fprintf(errOut, "%v\n\n%s", err, usage)
			return 1
		}
		if f.NArg() == 0 {
			break
		}
		names, rest = append(names, f.Arg(0)), f.Args()[1:]
	}
	if *showVersion {
		fmt.Fprintln(out, version)
		return 0
	}
	if len(names) != 1 {
		fmt.Fprint(errOut, usage)
		return 1
	}
	fail := func(err error) int {
		msg := err.Error()
		if *hide {
			msg = strings.ReplaceAll(quoted.ReplaceAllString(msg, "(hidden)"), names[0], "(hidden)")
		}
		fmt.Fprintf(errOut, "Cannot check this file: %s\n", msg)
		return 1
	}
	if *files != "" {
		if fi, err := os.Stat(*files); err != nil {
			return fail(err)
		} else if !fi.IsDir() {
			return fail(errors.New("--files is not a folder"))
		}
	}
	raw, err := importer.Read(names[0])
	if err != nil && !errors.Is(err, importer.ErrLocked) && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		err = fmt.Errorf("%w (%w)", importer.ErrNotOld, err)
	}
	if err != nil {
		return fail(err)
	}
	plan, err := importer.Convert(raw, *files, time.Now())
	if err != nil {
		return fail(err)
	}
	r := &plan.Report
	switch {
	case *asJSON:
		var v any = r
		if *hide {
			v = summarize(r)
		}
		e := json.NewEncoder(out)
		e.SetIndent("", "  ")
		e.SetEscapeHTML(false)
		if err := e.Encode(v); err != nil {
			return fail(err)
		}
	case *hide:
		printSummary(out, summarize(r))
	default:
		printReport(out, r)
	}
	if len(r.Decisions) > 0 {
		return 3
	}
	return 0
}

var quoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

func printReport(w io.Writer, r *importer.Report) {
	fmt.Fprintf(w, "%s in this File Browser database\n", count(len(r.Users), "user"))
	for _, u := range r.Users {
		folder, may := u.Scope, strings.Join(u.Permissions, ", ")
		if folder == "/" {
			folder = "/ (everything)"
		}
		if may == "" {
			may = "look only"
		}
		fmt.Fprintf(w, "\n  %s\n    folder  %s\n    may     %s\n", clean(u.Name), clean(folder), may)
		for _, x := range u.Rules {
			fmt.Fprintf(w, "    rule    %s\n", clean(x))
		}
		if u.Links > 0 {
			fmt.Fprintf(w, "    links   %d\n", u.Links)
		}
		if u.HideDotfiles {
			fmt.Fprintf(w, "    note    names starting with a dot are hidden\n")
		}
		if u.LockPassword {
			fmt.Fprintf(w, "    note    may not change the password\n")
		}
		for _, n := range u.Notes {
			fmt.Fprintf(w, "    note    %s\n", clean(n))
		}
	}
	fmt.Fprintln(w)
	for _, x := range r.GlobalRules {
		fmt.Fprintf(w, "  Rule for everyone: %s\n", clean(x))
	}
	fmt.Fprintf(w, "  Login: %s\n", clean(r.Login))
	printLinks(w, r.Links.Working, r.Links.WithPassword, r.Links.Expired, r.Links.Blocked, r.Links.Dead)
	list := func(title string, items []importer.Item) {
		if len(items) > 0 {
			fmt.Fprintf(w, "\n%s\n\n", title)
		}
		for _, i := range items {
			fmt.Fprintf(w, "  - %s: %s\n", clean(i.What), clean(i.Detail))
		}
	}
	list("Shelflatch would not carry over", r.NotCarried)
	list("Shelflatch would ask you first", r.Decisions)
	fmt.Fprint(w, "\nThe file was not changed. Before you share this, run it again with --hide-names.\n")
}

func printLinks(w io.Writer, working, password, expired, blocked, dead int) {
	fmt.Fprintf(w, "  Share links: %d work (%d with a password), %d expired, %d blocked, %d damaged\n", working, password, expired, blocked, dead)
}

// clean keeps control characters in names away from the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return '?'
		}
		return r
	}, s)
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// Summary is made of counts and fixed words only, so that it cannot hold a
// name, a folder or a rule. Do not add text from the database to it.
type Summary struct {
	Users         int            `json:"users"`
	Admins        int            `json:"admins"`
	OneFolderOnly int            `json:"limitedToOneFolder"`
	WithRules     int            `json:"withOwnRules"`
	Limited       int            `json:"limitedByFolderOrRules"`
	SwitchedOff   int            `json:"wouldBeSwitchedOff"`
	Rules         int            `json:"rules"`
	RegexRules    int            `json:"regexRules"`
	RulesForAll   int            `json:"rulesForEveryone"`
	Login         string         `json:"login"`
	Links         map[string]int `json:"links"`
	NotCarried    []string       `json:"notCarriedOver"`
	Decisions     []string       `json:"decisions"`
}

// The kinds of findings that may be named in a summary.
var kinds = map[string]bool{
	"No login": true, "Proxy login": true, "Login by script": true, "reCAPTCHA": true, "Links to outside": true, "Sign-up": true,
	"Automatic home folders": true, "Commands": true, "Branding": true, "No admin": true, "Password bypass in share links": true,
	"Dead share links": true, "Languages": true,
}

func summarize(r *importer.Report) Summary {
	s := Summary{Users: len(r.Users), RulesForAll: len(r.GlobalRules), Login: "password", NotCarried: []string{}, Decisions: []string{}}
	rules := func(rs []string) {
		s.Rules += len(rs)
		for _, x := range rs {
			if strings.HasPrefix(x, "deny regex ") || strings.HasPrefix(x, "allow regex ") {
				s.RegexRules++
			}
		}
	}
	rules(r.GlobalRules)
	for _, u := range r.Users {
		if u.Disabled {
			s.SwitchedOff++
			continue // its folder and rules are stand-ins
		}
		rules(u.Rules)
		for _, p := range u.Permissions {
			if p == "admin" {
				s.Admins++
			}
		}
		if u.Scope != "/" {
			s.OneFolderOnly++
		}
		if len(u.Rules) > 0 {
			s.WithRules++
		}
		if u.Scope != "/" || len(u.Rules) > 0 {
			s.Limited++
		}
	}
	switch {
	case r.Login == "none":
		s.Login = "none"
	case strings.HasPrefix(r.Login, "proxy"):
		s.Login = "proxy"
	}
	s.Links = map[string]int{"working": r.Links.Working, "withPassword": r.Links.WithPassword, "expired": r.Links.Expired, "blocked": r.Links.Blocked, "damaged": r.Links.Dead}
	kind := func(items []importer.Item) []string {
		seen, list := map[string]bool{}, []string{}
		for _, i := range items {
			k := i.What
			if strings.HasPrefix(k, "User ") {
				k = "A user would be switched off"
			} else if !kinds[k] {
				k = "Other"
			}
			if !seen[k] {
				seen[k], list = true, append(list, k)
			}
		}
		return list
	}
	s.NotCarried, s.Decisions = kind(r.NotCarried), kind(r.Decisions)
	return s
}

func printSummary(w io.Writer, s Summary) {
	fmt.Fprintf(w, "File Browser database, names left out (shelflatch-check %s)\n\n", version)
	fmt.Fprintf(w, "  Users: %d (%d admin)\n", s.Users, s.Admins)
	fmt.Fprintf(w, "  Limited to one folder: %d\n  With their own rules: %d\n  Limited in either way: %d\n", s.OneFolderOnly, s.WithRules, s.Limited)
	fmt.Fprintf(w, "  Rules: %d (%d regex, %d for everyone)\n  Login: %s\n", s.Rules, s.RegexRules, s.RulesForAll, s.Login)
	printLinks(w, s.Links["working"], s.Links["withPassword"], s.Links["expired"], s.Links["blocked"], s.Links["damaged"])
	if s.SwitchedOff > 0 {
		fmt.Fprintf(w, "  Would be switched off: %d\n", s.SwitchedOff)
	}
	if len(s.NotCarried) > 0 {
		fmt.Fprintf(w, "  Not carried over: %s\n", strings.Join(s.NotCarried, ", "))
	}
	if len(s.Decisions) > 0 {
		fmt.Fprintf(w, "  Needs a decision: %s\n", strings.Join(s.Decisions, ", "))
	}
}
