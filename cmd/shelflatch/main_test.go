package main

import (
	"bytes"
	"crypto/sha256"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var bin string

func TestMain(m *testing.M) {
	flag.Parse()
	dir, err := os.MkdirTemp("", "shelflatch-test")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "shelflatch")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// command runs in its own folder, away from any config file of the tester.
func command(dir string, args ...string) *exec.Cmd {
	c := exec.Command(bin, args...)
	c.Dir = dir
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "FB_") && !strings.HasPrefix(v, "SHELFLATCH_") && !strings.HasPrefix(v, "HOME=") {
			c.Env = append(c.Env, v)
		}
	}
	c.Env = append(c.Env, "HOME="+dir)
	return c
}

func run(t *testing.T, dir string, want int, args ...string) string {
	t.Helper()
	c := command(dir, args...)
	out, _ := c.CombinedOutput()
	if got := c.ProcessState.ExitCode(); got != want {
		t.Fatalf("%v: exit %d, want %d\n%s", args, got, want, out)
	}
	return string(out)
}

// output is a buffer that can be read while the program still writes to it.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

func start(t *testing.T, c *exec.Cmd, url string) *output {
	t.Helper()
	var log output
	c.Stderr = &log
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	for range 100 {
		if r, err := http.Get(url + "/health"); err == nil {
			r.Body.Close()
			return &log
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("did not start: %s", log.String())
	return nil
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, p, _ := net.SplitHostPort(l.Addr().String())
	return p
}

func login(t *testing.T, url, name, pw string) int {
	t.Helper()
	r, err := http.Post(url+"/api/login", "application/json", strings.NewReader(`{"username":"`+name+`","password":"`+pw+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

var update = flag.Bool("update", false, "rewrite testdata/report.golden.json")

func TestReportGolden(t *testing.T) {
	old, _ := filepath.Abs("../../testdata/old.db")
	before, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// A folder of our own: the report must not depend on whether this computer has /srv.
	files := t.TempDir()
	for _, d := range []string{"team", "docs"} {
		os.Mkdir(filepath.Join(files, d), 0o755)
	}
	c := command(dir, "import", "--from", old, "--dry-run", "--json", "-r", files)
	got, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	golden := "../../testdata/report.golden.json"
	got = bytes.ReplaceAll(got, []byte(filepath.ToSlash(old)), []byte("OLD.db"))
	if *update {
		os.WriteFile(golden, got, 0o644)
	}
	want, _ := os.ReadFile(golden)
	if !bytes.Equal(got, want) {
		t.Errorf("the report changed. If that is right: go test ./cmd/shelflatch -run Golden -update\n%s", got)
	}
	after, _ := os.ReadFile(old)
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Error("the old database was changed")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("a trial run left %v", left)
	}
}

func TestFirstRun(t *testing.T) {
	dir, port := t.TempDir(), freePort(t)
	url := "http://127.0.0.1:" + port
	os.Mkdir(filepath.Join(dir, "files"), 0o755)
	c := command(dir, "-r", "files", "-p", port)
	log := start(t, c, url)
	pw := ""
	for l := range strings.Lines(log.String()) {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "Password:"); ok {
			pw = strings.TrimSpace(s)
		}
	}
	if len(pw) < 12 || login(t, url, "admin", pw) != 200 || login(t, url, "admin", "admin") != 401 {
		t.Fatalf("the printed password does not work:\n%s", log)
	}
	run(t, dir, 0, "healthcheck", "-p", port)
	c.Process.Kill()
	c.Wait()
	if out, _ := command(dir, "healthcheck", "-p", port).CombinedOutput(); len(out) == 0 {
		t.Error("a failed health check says nothing")
	}

	// The second start does not print or change it.
	log2 := start(t, command(dir, "-r", "files", "-p", port), url)
	if strings.Contains(log2.String(), "Password:") || login(t, url, "admin", pw) != 200 {
		t.Errorf("second start: %s", log2)
	}
}

func TestTakeOver(t *testing.T) {
	dir, port := t.TempDir(), freePort(t)
	url := "http://127.0.0.1:" + port
	os.MkdirAll(filepath.Join(dir, "files/team"), 0o755)
	os.MkdirAll(filepath.Join(dir, "files/docs"), 0o755)
	b, _ := os.ReadFile("../../testdata/old.db")
	os.WriteFile(filepath.Join(dir, "filebrowser.db"), b, 0o444)
	log := start(t, command(dir, "-r", "files", "-p", port, "-a", "127.0.0.1"), url)
	if login(t, url, "reader", "fixture-reader-pw") != 200 || login(t, url, "reader", "wrong") != 401 {
		t.Errorf("old passwords do not work: %s", log)
	}
	if strings.Contains(log.String(), "fixture-") {
		t.Error("a password is in the log")
	}
	now, _ := os.ReadFile(filepath.Join(dir, "filebrowser.db"))
	if !bytes.Equal(b, now) {
		t.Error("the old database was changed")
	}
}

func TestUserCommands(t *testing.T) {
	dir, port := t.TempDir(), freePort(t)
	if out := run(t, dir, 1, "user", "add", "kim"); !strings.Contains(out, "start the server once") {
		t.Error(out)
	}
	c := command(dir, "-p", port)
	start(t, c, "http://127.0.0.1:"+port)
	if out := run(t, dir, 1, "user", "add", "kim"); !strings.Contains(out, "running") {
		t.Error("while the server runs:", out)
	}
	c.Process.Kill()
	c.Wait()
	run(t, dir, 0, "user", "add", "kim", "--read-only", "--scope", "/")
	run(t, dir, 1, "user", "add", "kim")
	run(t, dir, 1, "user", "password", "nobody")
	if out := run(t, dir, 0, "user", "list"); !strings.Contains(out, "kim") {
		t.Error(out)
	}
	run(t, dir, 1, "users", "ls")
	run(t, dir, 1, "nonsense")
	run(t, dir, 1, "--nonsense")
}

func TestRefusesUnclearConfig(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".filebrowser.yaml"), []byte("root: /x"), 0o644)
	if out := run(t, dir, 1); !strings.Contains(out, "JSON") {
		t.Error(out)
	}
	os.Remove(filepath.Join(dir, ".filebrowser.yaml"))
	run(t, dir, 1, "-c", "missing.json")
	run(t, dir, 1, "-r", "missing-folder")
	run(t, dir, 1, "--trusted-proxy", "0.0.0.0/0")
}

func settings(t *testing.T, env map[string]string, args ...string) *config {
	t.Helper()
	for _, o := range options {
		t.Setenv("FB_"+envName(o.name), "")
		t.Setenv("SHELFLATCH_"+envName(o.name), "")
	}
	t.Setenv("FB_CONFIG", "")
	t.Setenv("FB_BASEURL", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELFLATCH_IMAGE", "")
	for k, v := range env {
		t.Setenv(k, v)
	}
	f := flag.NewFlagSet("", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	collect := addFlags(f)
	if err := f.Parse(args); err != nil {
		t.Fatal(err)
	}
	c, err := collect()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPrecedence(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(file, []byte(`{"port":80,"baseURL":"/f","address":"","log":"stdout","database":"/database/filebrowser.db","root":"/srv"}`), 0o644)
	old := map[string]string{"port": "9", "cert": "old.pem"}
	c := settings(t, nil, "-c", file)
	c.fill(old)
	if c.get("port") != "80" || c.get("address") != "" || c.get("root") != "/srv" || c.get("baseURL") != "/f" || c.get("cert") != "old.pem" {
		t.Errorf("%v", c.vals)
	}
	if c = settings(t, map[string]string{"FB_PORT": "81"}, "-c", file); c.get("port") != "81" {
		t.Error("environment does not beat the file")
	}
	if c = settings(t, map[string]string{"FB_PORT": "81", "SHELFLATCH_PORT": "82"}, "-c", file); c.get("port") != "82" {
		t.Error("the new name does not beat the old one")
	}
	if c = settings(t, map[string]string{"SHELFLATCH_PORT": "82"}, "-c", file, "-p", "83"); c.get("port") != "83" {
		t.Error("a flag does not win")
	}
	if c = settings(t, nil); c.get("address") != "127.0.0.1" || c.noAuth {
		t.Error("not private by default")
	}
	if c = settings(t, nil, "--noauth", "--disable-exec"); c.noAuth || len(c.ignored) != 2 {
		t.Error("the old --noauth flag must not open the server by itself")
	}
	if c = settings(t, map[string]string{"SHELFLATCH_IMAGE": "1"}); c.get("port") != "80" || c.get("address") != "" || c.get("root") != "/srv" {
		t.Errorf("image defaults: %v", c.vals)
	}
}

func TestStatePlacement(t *testing.T) {
	const root = "1 0 0:1 / / rw - overlay overlay rw\n"
	mount := func(at, kind string) string { return "2 1 0:2 / " + at + " rw - " + kind + " x rw\n" }
	tmp := t.TempDir()
	for _, c := range []struct {
		name, explicit, old string
		container           bool
		mounts, want        string
	}{
		{"beside the old one", "", tmp + "/filebrowser.db", false, "", tmp + "/shelflatch.db"},
		{"folder layout", "", "/database/filebrowser.db", true, root + mount("/database", "ext4"), "/database/shelflatch.db"},
		{"single-file layout", "", "/database.db", true, root + mount("/database.db", "ext4"), ""},
		{"single file, folder added", "", "/database.db", true, root + mount("/database.db", "ext4") + mount("/database", "ext4"), "/database/shelflatch.db"},
		{"only a config folder", "", "/database/filebrowser.db", true, root + mount("/config", "ext4"), "/config/shelflatch.db"},
		{"nothing mounted", "", "/database/filebrowser.db", true, root, ""},
		{"memory only", "", "/database/filebrowser.db", true, root + mount("/database", "tmpfs"), ""},
		{"similar name", "", "/database/filebrowser.db", true, root + mount("/data", "ext4"), ""},
		{"explicit, lost", "/x/s.db", "/database.db", true, root, ""},
		{"explicit, kept", "/x/s.db", "/database.db", true, root + mount("/x", "ext4"), "/x/s.db"},
	} {
		got, err := chooseState(c.explicit, c.old, c.container, c.mounts)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}

// Started inside the folder it serves, the server would find a config file
// there at its next start. So nobody may put one there.
func TestConfigCannotBeUploaded(t *testing.T) {
	dir, port := t.TempDir(), freePort(t)
	url := "http://127.0.0.1:" + port
	log := start(t, command(dir, "-p", port), url)
	pw := ""
	for l := range strings.Lines(log.String()) {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), "Password:"); ok {
			pw = strings.TrimSpace(s)
		}
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	post := func(p, body string) int {
		r, err := c.Post(url+p, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if post("/api/login", `{"username":"admin","password":"`+pw+`"}`) != 200 {
		t.Fatal("login")
	}
	for _, name := range []string{".filebrowser.json", ".filebrowser.yml", "filebrowser.db", "shelflatch.db"} {
		if got := post("/api/uploads", `{"path":"/`+name+`","size":0,"overwrite":true}`); got != 403 {
			t.Errorf("%s: %d", name, got)
		}
	}
	if got := post("/api/uploads", `{"path":"/ordinary.json","size":0}`); got != 201 {
		t.Errorf("an ordinary file: %d", got)
	}
}
