package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// option is a setting that a flag, an environment variable, the config file or
// the old database can give, in this order.
type option struct{ name, short, def, help string }

var options = []option{
	{"root", "r", ".", "folder to serve"},
	{"address", "a", "127.0.0.1", "address to listen on; 0.0.0.0 for the whole network"},
	{"port", "p", "8080", "port to listen on"},
	{"baseURL", "b", "", "path prefix behind a reverse proxy, such as /files"},
	{"cert", "t", "", "TLS certificate file"},
	{"key", "k", "", "TLS key file"},
	{"socket", "", "", "listen on this Unix socket instead of a port"},
	{"log", "l", "stderr", "log to stdout, stderr or a file"},
	{"database", "d", "./filebrowser.db", "old File Browser database to take over (read only)"},
	{"state", "", "", "Shelflatch's own database (default: shelflatch.db beside the old one)"},
	{"trusted-proxy", "", "", "addresses of your reverse proxy, such as 172.18.0.0/16, separated by commas"},
}

// Old flags that no longer do anything. They are accepted so that an existing
// command line keeps working.
var (
	ignoredBool   = []string{"noauth", "disableThumbnails", "disablePreviewResize", "disableExec", "disableTypeDetectionByHeader", "disableImageResolutionCalc", "followExternalSymlinks", "disable-thumbnails", "disable-preview-resize", "disable-exec", "disable-type-detection-by-header"}
	ignoredString = []string{"username", "password", "socketPerm", "cacheDir", "redisCacheUrl", "imageProcessors", "tokenExpirationTime", "cache-dir", "img-processors", "token-expiration-time", "socket-perm", "redis-cache-url"}
)

type config struct {
	vals       map[string]string
	from       map[string]string
	acceptLoss bool
	noAuth     bool
	ignored    []string
	file       string
}

func (c *config) get(name string) string { return c.vals[name] }
func (c *config) isSet(name string) bool { return c.from[name] != "" }

// flags lists the decisions already made on the command line.
func (c *config) flags() (out []string) {
	if c.acceptLoss {
		out = append(out, "--accept-loss")
	}
	if c.noAuth {
		out = append(out, "--insecure-no-auth")
	}
	if c.get("trusted-proxy") != "" {
		out = append(out, "--trusted-proxy")
	}
	return
}

func envName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '-':
			b.WriteByte('_')
			continue
		case unicode.IsUpper(r) && b.Len() > 0 && name != "baseURL":
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	if name == "baseURL" {
		return "BASE_URL"
	}
	return b.String()
}

func truthy(s string) bool { return s == "1" || strings.EqualFold(s, "true") }

// addFlags registers the shared options and returns a function that collects
// them after parsing.
func addFlags(f *flag.FlagSet) func() (*config, error) {
	vals := map[string]*string{}
	for _, o := range options {
		if o.help == "" {
			continue
		}
		v := new(string)
		vals[o.name] = v
		f.StringVar(v, o.name, o.def, o.help)
		if o.short != "" {
			f.StringVar(v, o.short, o.def, "short for --"+o.name)
		}
	}
	f.StringVar(vals["baseURL"], "baseurl", "", "")
	var cfgFile string
	f.StringVar(&cfgFile, "config", "", "File Browser config file (JSON)")
	f.StringVar(&cfgFile, "c", "", "short for --config")
	c := &config{vals: map[string]string{}, from: map[string]string{}}
	f.BoolVar(&c.acceptLoss, "accept-loss", truthy(os.Getenv("SHELFLATCH_ACCEPT_LOSS")), "start although the report lists things that will stop working")
	f.BoolVar(&c.noAuth, "insecure-no-auth", truthy(os.Getenv("SHELFLATCH_INSECURE_NO_AUTH")), "let everyone in as the first user, without a password")
	for _, n := range ignoredBool {
		f.Bool(n, false, "")
	}
	for _, n := range ignoredString {
		f.String(n, "", "")
	}
	return func() (*config, error) {
		short := map[string]string{"baseurl": "baseURL"}
		for _, o := range options {
			if o.short != "" {
				short[o.short] = o.name
			}
		}
		old := map[string]bool{}
		for _, n := range append(append([]string{}, ignoredBool...), ignoredString...) {
			old[n] = true
		}
		f.Visit(func(fl *flag.Flag) {
			n := fl.Name
			if l := short[n]; l != "" {
				n = l
			}
			if v, ok := vals[n]; ok {
				c.vals[n], c.from[n] = *v, "flag"
			} else if old[n] {
				c.ignored = append(c.ignored, n)
			}
		})
		for _, o := range options {
			for _, pre := range []string{"SHELFLATCH_", "FB_"} {
				if v, ok := os.LookupEnv(pre + envName(o.name)); ok && v != "" && !c.isSet(o.name) {
					c.vals[o.name], c.from[o.name] = v, "environment"
				}
			}
		}
		if v := os.Getenv("FB_BASEURL"); v != "" && !c.isSet("baseURL") {
			c.vals["baseURL"], c.from["baseURL"] = v, "environment"
		}
		if cfgFile == "" {
			cfgFile = os.Getenv("FB_CONFIG")
		}
		if err := c.readFile(cfgFile); err != nil {
			return nil, err
		}
		if os.Getenv("SHELFLATCH_IMAGE") != "" && c.file == "" {
			// The original image came with a config file saying this.
			for k, v := range map[string]string{"port": "80", "address": "", "root": "/srv"} {
				if !c.isSet(k) {
					c.vals[k], c.from[k] = v, "image"
				}
			}
		}
		for _, o := range options {
			if !c.isSet(o.name) {
				c.vals[o.name] = o.def
			}
		}
		return c, nil
	}
}

// configPlaces lists where a config file is found without being named.
func configPlaces() (out []string) {
	home, _ := os.UserHomeDir()
	for _, dir := range []string{".", home, "/etc/filebrowser"} {
		if dir == "" {
			continue
		}
		for _, ext := range []string{"json", "toml", "yaml", "yml"} {
			out = append(out, filepath.Join(dir, ".filebrowser."+ext))
		}
	}
	return out
}

// readFile reads a File Browser config file. The original looks in the same
// places if none is named.
func (c *config) readFile(name string) error {
	if name == "" {
		for _, p := range configPlaces() {
			if _, err := os.Stat(p); err == nil {
				name = p
				break
			}
		}
	}
	// The place the original container image keeps it.
	if name == "" && inContainer() {
		if _, err := os.Stat("/config/settings.json"); err == nil {
			name = "/config/settings.json"
		}
	}
	if name == "" {
		return nil
	}
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the config file %s does not exist", name)
	}
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Ext(name), ".json") {
		return fmt.Errorf("found the config file %s, but only JSON can be read: convert it, or move it away and use flags", name)
	}
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return fmt.Errorf("the config file %s is not valid JSON: %w", name, err)
	}
	c.file = name
	for k, v := range m {
		if v == nil {
			continue
		}
		for _, o := range options {
			if strings.EqualFold(k, o.name) && !c.isSet(o.name) {
				// An empty address means every address, as it always did.
				if s := fmt.Sprint(v); s != "" || o.name == "address" {
					c.vals[o.name], c.from[o.name] = s, "config file"
				}
			}
		}
	}
	return nil
}

// fill uses the old server's own settings where nothing else is set.
func (c *config) fill(old map[string]string) {
	for k, v := range old {
		if !c.isSet(k) {
			c.vals[k], c.from[k] = v, "old database"
		}
	}
}

func (c *config) proxies() (out []netip.Prefix, err error) {
	for s := range strings.SplitSeq(c.get("trusted-proxy"), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil {
				return nil, fmt.Errorf("--trusted-proxy: %q is not an address or range", s)
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		if p.Bits() == 0 {
			return nil, errors.New("--trusted-proxy: this range covers every address, so anyone could pose as your proxy")
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func usage(f *flag.FlagSet, w io.Writer) {
	for _, o := range options {
		if o.help == "" {
			continue
		}
		s := "    "
		if o.short != "" {
			s = "-" + o.short + ", "
		}
		def := ""
		if o.def != "" {
			def = " (default " + o.def + ")"
		}
		fmt.Fprintf(w, "  %s--%-18s %s%s\n", s, o.name, o.help, def)
	}
	fmt.Fprintf(w, "  -c, --%-18s %s\n", "config", f.Lookup("config").Usage)
	for _, n := range []string{"accept-loss", "insecure-no-auth"} {
		fmt.Fprintf(w, "      --%-18s %s\n", n, f.Lookup(n).Usage)
	}
}
