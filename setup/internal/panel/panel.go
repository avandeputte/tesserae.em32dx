// Package panel reads a panel's device ID over the network with Samsung's
// sdb tool, when that tool is on this computer. The panel has to be awake,
// in Developer Mode, with this computer's address as its "Host PC IP".
package panel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var duidPattern = regexp.MustCompile(`^[A-Za-z0-9]{10,64}$`)

// SDBPath finds sdb: on the PATH, or where Tizen Studio puts it.
func SDBPath() string {
	name := "sdb"
	if runtime.GOOS == "windows" {
		name = "sdb.exe"
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, "tizen-studio", "tools"))
	}
	if runtime.GOOS == "windows" {
		dirs = append(dirs, `C:\tizen-studio\tools`)
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// Target checks an address typed by a person and adds sdb's port.
func Target(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	host, port := addr, "26101"
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host, port = h, p
	}
	if net.ParseIP(host) == nil {
		return "", fmt.Errorf("%q is not an IP address such as 192.168.1.50", addr)
	}
	return net.JoinHostPort(host, port), nil
}

// ReadDUID asks the panel at addr for its device ID.
func ReadDUID(ctx context.Context, sdb, addr string) (string, error) {
	if sdb == "" {
		return "", errors.New("sdb is not on this computer, so the ID has to be typed in")
	}
	target, err := Target(addr)
	if err != nil {
		return "", err
	}
	conn, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", target)
	if err != nil {
		return "", fmt.Errorf("the panel at %s does not answer. It has to be awake, with Developer Mode on", target)
	}
	conn.Close()

	last := ""
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			// a panel that has just woken refuses the first tries
			run(ctx, sdb, "disconnect", target)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		run(ctx, sdb, "connect", target)
		out, _ := run(ctx, sdb, "-s", target, "shell", "0", "getduid")
		last = strings.TrimSpace(out)
		for _, f := range strings.Fields(last) {
			if duidPattern.MatchString(f) && !strings.EqualFold(f, "getduid") {
				return f, nil
			}
		}
	}
	if len(last) > 200 {
		last = last[:200]
	}
	return "", fmt.Errorf("the panel did not give its ID (it said: %q). Check that its Host PC IP is this computer's address", last)
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, name, args...).CombinedOutput()
	return string(out), err
}
