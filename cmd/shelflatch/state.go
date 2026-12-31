package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const stateName = "shelflatch.db"

func inContainer() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return os.Getenv("KUBERNETES_SERVICE_HOST") != ""
}

// onVolume reports whether dir survives the container, going by the text of
// /proc/self/mountinfo: something other than the container's own root file
// system must be mounted at dir or above it.
func onVolume(mountinfo, dir string) bool {
	best, kind := "", ""
	for line := range strings.Lines(mountinfo) {
		left, right, ok := strings.Cut(line, " - ")
		f := strings.Fields(left)
		if !ok || len(f) < 5 {
			continue
		}
		at := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(f[4])
		if (dir == at || strings.HasPrefix(dir, strings.TrimSuffix(at, "/")+"/")) && len(at) >= len(best) {
			best, kind = at, strings.Fields(right)[0]
		}
	}
	return best != "" && best != "/" && kind != "tmpfs"
}

// errLost explains what to add to the compose file.
type errLost struct{ old string }

func (e errLost) Error() string {
	return `Shelflatch would lose its data. It keeps users, links and sessions in its own file, ` + stateName + `,
but no folder for that is mounted into this container` + map[bool]string{true: " (only the single file " + e.old + " is)"}[e.old != ""] + `.

Add this line to the "volumes:" of the service, keeping the existing lines:

      - ./shelflatch:/database

and create the folder first, so that it belongs to the container's user:

    mkdir -p shelflatch && sudo chown 1000:1000 shelflatch
`
}

// chooseState finds the place for our own database. old is the old database's
// path, which need not exist.
func chooseState(explicit, old string, container bool, mountinfo string) (string, error) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		if container && !onVolume(mountinfo, filepath.Dir(abs)) {
			return "", errLost{}
		}
		return abs, nil
	}
	abs, err := filepath.Abs(old)
	if err != nil {
		return "", err
	}
	dirs := []string{filepath.Dir(abs)}
	if container {
		for _, d := range []string{"/database", "/config"} {
			if d != dirs[0] {
				dirs = append(dirs, d)
			}
		}
	}
	var good []string
	for _, d := range dirs {
		if !container || onVolume(mountinfo, d) {
			good = append(good, d)
		}
	}
	for _, d := range good {
		p := filepath.Join(d, stateName)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if len(good) == 0 {
		if _, err := os.Stat(abs); err != nil {
			abs = ""
		}
		return "", errLost{abs}
	}
	return filepath.Join(good[0], stateName), nil
}

// writable gives a clear message before a database library gives a vague one.
func writable(file string) error {
	dir := filepath.Dir(file)
	t, err := os.CreateTemp(dir, ".shelflatch-test-")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("cannot write to %s as user %d. Give that user the folder: sudo chown %d:%d <folder>", dir, os.Getuid(), os.Getuid(), os.Getgid())
		}
		return fmt.Errorf("cannot write to %s: %w", dir, err)
	}
	t.Close()
	return os.Remove(t.Name())
}
