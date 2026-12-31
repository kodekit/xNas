package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// allowed is the complete list of programs xNas may start. Arguments are always
// passed as an array; no shell is involved anywhere.
var allowed = map[string]bool{
	"lsblk": true, "blkid": true, "wipefs": true, "sfdisk": true, "udevadm": true,
	"mkfs.ext4": true, "mkfs.btrfs": true, "umount": true, "chattr": true,
	"smartctl": true, "systemctl": true, "journalctl": true,
	"testparm": true, "smbcontrol": true, "smbpasswd": true, "smbstatus": true, "exportfs": true,
	"useradd": true, "userdel": true, "usermod": true,
	"mergerfs": true, "snapraid": true, "rsync": true, "rclone": true, "ssh-keygen": true,
	"systemd-run": true, "systemd-detect-virt": true, "ifup": true, "ifdown": true, "ip": true, "networkctl": true,
	"docker": true, "docker-compose": true,
}

const safePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func lookBin(name string) (string, error) {
	if !allowed[name] {
		return "", fmt.Errorf("program %q is not allowed", name)
	}
	for _, d := range strings.Split(safePath, ":") {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s is not installed", name)
}

func hasBin(name string) bool { _, err := lookBin(name); return err == nil }

type cmdOpts struct {
	stdin   string
	timeout time.Duration
	cred    *syscall.Credential
	env     []string
	dir     string
	stream  io.Writer // receives combined output as it arrives
	okCodes []int     // extra exit codes that are not failures
}

type exitError struct {
	name string
	code int
	msg  string
}

func (e *exitError) Error() string {
	if e.msg == "" {
		return fmt.Sprintf("%s failed (exit code %d)", e.name, e.code)
	}
	return fmt.Sprintf("%s: %s", e.name, e.msg)
}

// capped keeps at most n bytes, so a runaway program cannot exhaust memory.
type capped struct {
	bytes.Buffer
	n int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.n - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func runCmd(ctx context.Context, o cmdOpts, name string, args ...string) (string, error) {
	bin, err := lookBin(name)
	if err != nil {
		return "", err
	}
	if o.timeout == 0 {
		o.timeout = 60 * time.Second
	}
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append([]string{"PATH=" + safePath, "LC_ALL=C.UTF-8", "HOME=/root"}, o.env...)
	cmd.Dir = "/"
	if o.dir != "" {
		cmd.Dir = o.dir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: o.cred}
	// Interrupt first so tools such as snapraid can save their state.
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	cmd.WaitDelay = 20 * time.Second
	if o.stdin != "" {
		cmd.Stdin = strings.NewReader(o.stdin)
	}
	stdout, stderr := &capped{n: 16 << 20}, &capped{n: 64 << 10}
	if o.stream != nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, o.stream), io.MultiWriter(stderr, o.stream)
	} else {
		cmd.Stdout, cmd.Stderr = stdout, stderr
	}
	err = cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	if ctx.Err() == context.DeadlineExceeded {
		return stdout.String(), fmt.Errorf("%s timed out", name)
	}
	if ctx.Err() != nil {
		return stdout.String(), errors.New("cancelled")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		for _, c := range o.okCodes {
			if ee.ExitCode() == c {
				return stdout.String(), nil
			}
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if len(msg) > 600 {
			msg = "…" + strings.ToValidUTF8(msg[len(msg)-600:], "")
		}
		return stdout.String(), &exitError{name, ee.ExitCode(), msg}
	}
	return stdout.String(), fmt.Errorf("%s: %w", name, err)
}

func run(name string, args ...string) (string, error) {
	return runCmd(context.Background(), cmdOpts{}, name, args...)
}
