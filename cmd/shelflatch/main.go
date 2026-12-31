// Command shelflatch is a web file manager that can take over from an existing
// File Browser install.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/tfb414/shelflatch/internal/access"
	"github.com/tfb414/shelflatch/internal/importer"
	"github.com/tfb414/shelflatch/internal/store"
	"github.com/tfb414/shelflatch/internal/web"
)

var version = "dev" // set when building a release

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "import":
		err = importCmd(args)
	case "user":
		err = userCmd(args)
	case "healthcheck":
		err = healthCmd(args)
	case "version":
		fmt.Println("Shelflatch", versionText())
	case "help":
		help(os.Stdout)
	case "config", "users", "rules", "cmds", "hash":
		err = fmt.Errorf("Shelflatch has no %q command. Users and rules are managed in the browser, under People. See: shelflatch help", cmd)
	default:
		err = fmt.Errorf("unknown command %q. See: shelflatch help", cmd)
	}
	var code exitCode
	switch {
	case err == nil:
	case errors.As(err, &code):
		os.Exit(int(code))
	case errors.Is(err, flag.ErrHelp):
	default:
		fmt.Fprintln(os.Stderr, "shelflatch:", err)
		os.Exit(1)
	}
}

type exitCode int

func (e exitCode) Error() string { return fmt.Sprint("exit ", int(e)) }

func versionText() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

func help(w io.Writer) {
	fmt.Fprint(w, `Shelflatch - a web file manager that can take over from File Browser

  shelflatch -r FOLDER                    serve a folder
  shelflatch import --from OLD.db --dry-run
                                          show what a move would carry over
  shelflatch user add NAME [--admin] [--scope /FOLDER] [--read-only]
  shelflatch user password NAME           set a new random password
  shelflatch user list
  shelflatch healthcheck                  exit 0 if the server answers
  shelflatch version

Options for serving:

`)
	f := flag.NewFlagSet("", flag.ContinueOnError)
	addFlags(f)
	usage(f, w)
	fmt.Fprint(w, `
Each option can also be set as SHELFLATCH_ROOT, SHELFLATCH_PORT and so on. The
old names FB_ROOT, FB_PORT and so on, and File Browser's JSON config file, work
too.
`)
}

func newFlags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}

func parse(f *flag.FlagSet, args []string) error {
	err := f.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		help(os.Stdout)
	}
	if err == nil && f.NArg() > 0 {
		err = fmt.Errorf("unexpected %q", f.Arg(0))
	}
	return err
}

// locate finds the old database, if there is one, and our own.
func locate(c *config) (old, state string, err error) {
	mounts := ""
	container := inContainer()
	if container {
		b, _ := os.ReadFile("/proc/self/mountinfo")
		mounts = string(b)
	}
	db := c.get("database")
	if !c.isSet("database") && container {
		if _, err := os.Stat("/database/filebrowser.db"); err == nil {
			db = "/database/filebrowser.db"
		} else if _, err := os.Stat("/database.db"); err == nil {
			db = "/database.db"
		} else {
			db = "/database/filebrowser.db"
		}
	}
	state, err = chooseState(c.get("state"), db, container, mounts)
	if err != nil {
		return "", "", err
	}
	if fi, serr := os.Stat(db); serr == nil {
		if fi.IsDir() {
			return "", "", fmt.Errorf("%s is a folder. If Docker created it, the file you meant to mount does not exist", db)
		}
		if old, err = filepath.Abs(db); err != nil {
			return "", "", err
		}
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return "", "", serr
	}
	if old == state {
		old = ""
	}
	return old, state, nil
}

func serve(args []string) error {
	f := newFlags("serve")
	collect := addFlags(f)
	if err := parse(f, args); err != nil {
		return err
	}
	c, err := collect()
	if err != nil {
		return err
	}
	logs, err := logTarget(c.get("log"))
	if err != nil {
		return err
	}
	lg := log.New(logs, "", log.LstdFlags)
	if len(c.ignored) > 0 {
		lg.Printf("these old options no longer do anything: --%s", strings.Join(c.ignored, ", --"))
	}
	old, state, err := locate(c)
	if err != nil {
		return err
	}
	if err := writable(state); err != nil {
		return err
	}
	fresh := false
	if _, err := os.Stat(state); errors.Is(err, fs.ErrNotExist) {
		if old != "" {
			if err := takeOver(c, old, state, logs); err != nil {
				return err
			}
			lg.Printf("moved everything from %s; that file was not changed", old)
		} else {
			fresh = true
		}
	} else if err != nil {
		return err
	}
	st, err := store.Open(state)
	if errors.Is(err, store.ErrInUse) {
		return fmt.Errorf("%s is in use: is Shelflatch already running?", state)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", state, err)
	}
	defer st.Close()
	set, err := st.Settings()
	if err != nil {
		return err
	}
	c.fill(set.Server)
	proxies, err := c.proxies()
	if err != nil {
		return err
	}
	if set.AuthHeader != "" && len(proxies) == 0 {
		return errors.New("this server lets a proxy log users in: give the proxy's address with --trusted-proxy")
	}
	root, err := filepath.Abs(c.get("root"))
	if err != nil {
		return err
	}
	if fi, err := os.Stat(root); err != nil {
		return fmt.Errorf("the folder to serve cannot be opened: %w", err)
	} else if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", root)
	}
	us, err := st.Users()
	if err != nil {
		return err
	}
	if len(us) == 0 {
		pw := store.Token(15)
		h, err := web.HashPassword(pw, 1)
		if err != nil {
			return err
		}
		if err := st.SaveUser(&store.User{Name: "admin", Hash: h, Scope: "/", Perm: access.Perm{Admin: true, Create: true, Rename: true, Modify: true, Delete: true, Share: true, Download: true}}); err != nil {
			return err
		}
		if fresh && c.isSet("database") {
			lg.Printf("no old database at %s: this is a new install", c.get("database"))
		}
		fmt.Fprintf(os.Stderr, "\n  User:      admin\n  Password:  %s\n\n  This is shown only once. Change it under Account.\n\n", pw)
	}
	if c.noAuth {
		lg.Printf("WARNING: login is off. Everyone who can reach this address can use every file here.")
	}

	secure := c.get("cert") != "" && c.get("key") != ""
	srv, err := web.New(web.Config{
		Store: st, Root: root, Protect: protect(c, old, state), BaseURL: c.get("baseURL"),
		Proxies: proxies, NoAuth: c.noAuth, TLS: secure, Version: versionText(), Log: lg,
	})
	if err != nil {
		return err
	}
	l, where, err := listen(c, secure)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Sweep(ctx)
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan error, 1)
	go func() {
		if secure {
			done <- hs.ServeTLS(l, c.get("cert"), c.get("key"))
		} else {
			done <- hs.Serve(l)
		}
	}()
	lg.Printf("serving %s at %s", root, where)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	lg.Printf("stopping")
	quit, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if hs.Shutdown(quit) != nil {
		hs.Close() // transfers that are still going can be resumed
	}
	return nil
}

// protect lists files that decide what the server does. Nobody may read,
// change or create them through the server, even if they are in the served
// folder: a config file uploaded there would be used at the next start.
func protect(c *config, old, state string) []string {
	p := append(configPlaces(), state, state+".importing", c.get("database"))
	for _, f := range []string{old, c.file, c.get("cert"), c.get("key")} {
		if f != "" {
			p = append(p, f)
		}
	}
	if l := c.get("log"); l != "" && l != "stderr" && l != "stdout" {
		p = append(p, l)
	}
	return p
}

func logTarget(s string) (io.Writer, error) {
	switch s {
	case "stderr", "":
		return os.Stderr, nil
	case "stdout":
		return os.Stdout, nil
	}
	return os.OpenFile(s, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

func listen(c *config, secure bool) (net.Listener, string, error) {
	if p := c.get("socket"); p != "" && !(c.from["port"] == "flag" || c.from["address"] == "flag") {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSocket != 0 {
			os.Remove(p)
		}
		l, err := net.Listen("unix", p)
		if err == nil {
			err = os.Chmod(p, 0o660)
		}
		return l, p, err
	}
	addr := net.JoinHostPort(c.get("address"), c.get("port"))
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	host, port, _ := net.SplitHostPort(l.Addr().String())
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	scheme := "http"
	if secure {
		scheme = "https"
	}
	return l, scheme + "://" + net.JoinHostPort(host, port) + "/" + strings.Trim(c.get("baseURL"), "/"), nil
}

// takeOver imports the old database into a new one.
func takeOver(c *config, old, state string, out io.Writer) error {
	raw, err := importer.Read(old)
	if err != nil {
		return fmt.Errorf("%s: %w", old, err)
	}
	srv, err := raw.ServerSettings()
	if err != nil {
		return err
	}
	c.fill(srv.Options())
	plan, err := importer.Convert(raw, c.get("root"), time.Now())
	if err != nil {
		return fmt.Errorf("%s: %w. Nothing was changed", old, err)
	}
	printReport(out, &plan.Report)
	if open := plan.Report.Settled(c.flags()...); len(open) > 0 {
		flags := []string{}
		for _, d := range open {
			if s := d.Flag + map[bool]string{true: " ADDRESS"}[d.Flag == importer.FlagProxies]; !strings.Contains(strings.Join(flags, " "), s) {
				flags = append(flags, s)
			}
		}
		return fmt.Errorf("not started, because of the points marked with ? above. If you agree, start with: %s", strings.Join(flags, " "))
	}
	return plan.Write(state)
}

func importCmd(args []string) error {
	f := newFlags("import")
	collect := addFlags(f)
	from := f.String("from", "", "")
	dry := f.Bool("dry-run", false, "")
	asJSON := f.Bool("json", false, "")
	if err := parse(f, args); err != nil {
		return err
	}
	if *from == "" {
		return errors.New("say which database: shelflatch import --from filebrowser.db --dry-run")
	}
	c, err := collect()
	if err != nil {
		return err
	}
	raw, err := importer.Read(*from)
	if err != nil {
		return fmt.Errorf("%s: %w", *from, err)
	}
	srv, err := raw.ServerSettings()
	if err != nil {
		return err
	}
	c.fill(srv.Options())
	root := c.get("root")
	if _, err := os.Stat(root); err != nil || !filepath.IsAbs(root) && !c.isSet("root") {
		root = "" // checked on another machine: folders cannot be looked up
	}
	plan, err := importer.Convert(raw, root, time.Now())
	if err != nil {
		return err
	}
	if *asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		e.SetEscapeHTML(false)
		if err := e.Encode(plan.Report); err != nil {
			return err
		}
	} else {
		printReport(os.Stdout, &plan.Report)
	}
	open := plan.Report.Settled(c.flags()...)
	if *dry {
		if !*asJSON {
			fmt.Println("\nThis was a trial run. Nothing was changed.")
		}
		if len(open) > 0 {
			return exitCode(3)
		}
		return nil
	}
	if len(open) > 0 {
		fmt.Fprintln(os.Stderr, "\nNot imported: settle the points marked with ? first.")
		return exitCode(3)
	}
	state := c.get("state")
	if state == "" {
		state = filepath.Join(filepath.Dir(*from), stateName)
	}
	if err := writable(state); err != nil {
		return err
	}
	if err := plan.Write(state); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\nWrote %s. The old database was not changed.\n", state)
	return nil
}

func printReport(w io.Writer, r *importer.Report) {
	fmt.Fprintf(w, "\nMoving from File Browser\n\n")
	for _, u := range r.Users {
		perms := strings.Join(u.Permissions, ", ")
		if perms == "" {
			perms = "look only"
		}
		state := ""
		if u.Disabled {
			state = "  SWITCHED OFF"
		}
		fmt.Fprintf(w, "  %s%s\n      folder  %s\n      may     %s\n", u.Name, state, u.Scope, perms)
		for _, x := range u.Rules {
			fmt.Fprintf(w, "      rule    %s\n", x)
		}
		if u.Links > 0 {
			fmt.Fprintf(w, "      links   %d\n", u.Links)
		}
		if u.HideDotfiles {
			fmt.Fprintf(w, "      note    names starting with a dot stay hidden\n")
		}
		if u.LockPassword {
			fmt.Fprintf(w, "      note    may not change the password, as before\n")
		}
		for _, n := range u.Notes {
			fmt.Fprintf(w, "      note    %s\n", n)
		}
	}
	for _, x := range r.GlobalRules {
		fmt.Fprintf(w, "  Rule for everyone: %s\n", x)
	}
	fmt.Fprintf(w, "\n  Share links: %d keep working (%d with a password), %d had expired.\n", r.Links.Working, r.Links.WithPassword, r.Links.Expired)
	if r.Links.Blocked > 0 {
		fmt.Fprintf(w, "  %d more stay blocked, as before: their owner may not share.\n", r.Links.Blocked)
	}
	fmt.Fprintf(w, "  Login: %s\n", r.Login)
	if len(r.NotCarried) > 0 {
		fmt.Fprintf(w, "\nNot carried over\n\n")
		for _, i := range r.NotCarried {
			fmt.Fprintf(w, "  - %s: %s\n", i.What, i.Detail)
		}
	}
	if len(r.Decisions) > 0 {
		fmt.Fprintf(w, "\nNeeds your decision\n\n")
		for _, i := range r.Decisions {
			fmt.Fprintf(w, "  ? %s: %s\n    To go on: %s\n", i.What, i.Detail, i.Flag)
		}
	}
}

func userCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("say what to do: shelflatch user add|password|list")
	}
	what, args := args[0], args[1:]
	name := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	f := newFlags("user")
	collect := addFlags(f)
	admin := f.Bool("admin", false, "")
	ro := f.Bool("read-only", false, "")
	scope := f.String("scope", "/", "")
	stdin := f.Bool("password-stdin", false, "")
	if err := parse(f, args); err != nil {
		return err
	}
	c, err := collect()
	if err != nil {
		return err
	}
	_, state, err := locate(c)
	if err != nil {
		return err
	}
	if _, err := os.Stat(state); err != nil {
		return fmt.Errorf("there is no %s yet: start the server once first", state)
	}
	st, err := store.Open(state)
	if errors.Is(err, store.ErrInUse) {
		return errors.New("the server is running: stop it first, or manage users in the browser")
	}
	if err != nil {
		return err
	}
	defer st.Close()
	set, err := st.Settings()
	if err != nil {
		return err
	}
	password := func(u *store.User) (string, error) {
		pw, minLen := store.Token(15), 1
		if *stdin {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
			if err != nil {
				return "", err
			}
			pw, minLen = strings.TrimRight(string(b), "\r\n"), set.MinPassword
		}
		u.Hash, err = web.HashPassword(pw, minLen)
		return pw, err
	}
	tell := func(pw string) {
		if !*stdin {
			fmt.Printf("Password for %s: %s\nIt is shown only once.\n", name, pw)
		}
	}
	switch what {
	case "list":
		us, err := st.Users()
		if err != nil {
			return err
		}
		for _, u := range us {
			note := ""
			if u.Perm.Admin {
				note = "admin"
			}
			if u.Disabled {
				note += " switched off"
			}
			fmt.Printf("%-20s %-20s %s\n", u.Name, u.Scope, strings.TrimSpace(note))
		}
		return nil
	case "add":
		if name == "" {
			return errors.New("give a name: shelflatch user add NAME")
		}
		p := access.Perm{Admin: *admin, Download: true}
		if !*ro {
			p.Create, p.Rename, p.Modify, p.Delete, p.Share = true, true, true, true, true
		}
		if strings.Contains(*scope, "..") {
			return errors.New("the folder must be a plain path such as /photos")
		}
		u := store.User{Name: name, Scope: filepath.ToSlash(filepath.Clean("/" + *scope)), Perm: p}
		pw, err := password(&u)
		if err != nil {
			return err
		}
		if err := st.SaveUser(&u); err != nil {
			return err
		}
		tell(pw)
		return nil
	case "password":
		u, err := st.UserByName(name)
		if err != nil {
			return fmt.Errorf("there is no user %q", name)
		}
		pw, err := password(&u)
		if err != nil {
			return err
		}
		if err := st.SaveUser(&u); err != nil {
			return err
		}
		tell(pw)
		return nil
	}
	return fmt.Errorf("unknown: user %s", what)
}

func healthCmd(args []string) error {
	f := newFlags("healthcheck")
	collect := addFlags(f)
	if err := parse(f, args); err != nil {
		return err
	}
	c, err := collect()
	if err != nil {
		return err
	}
	host := c.get("address")
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} // our own server, on this machine
	if p := c.get("socket"); p != "" {
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", p)
		}
	}
	scheme := "http"
	if c.get("cert") != "" {
		scheme = "https"
	}
	r, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get(scheme + "://" + net.JoinHostPort(host, c.get("port")) + "/health")
	if err != nil {
		return err
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("the server answered %s", r.Status)
	}
	return nil
}
