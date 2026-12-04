//go:build unix

package main

import (
	"context"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// aptNoFollow makes open fail on a symbolic link.
const aptNoFollow = syscall.O_NOFOLLOW

// execApt runs cmd with no shell and the fixed environment, in its own
// process group so the whole tree is killed when ctx ends. stdin is empty.
func execApt(ctx context.Context, cmd aptCommand, stdout, stderr io.Writer) error {
	c := exec.CommandContext(ctx, cmd.path, cmd.args...)
	c.Dir = "/"
	c.Env = append([]string(nil), aptCommandEnv...)
	c.Stdin = nil
	c.Stdout = stdout
	c.Stderr = stderr
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		// Kill the process group: apt and dpkg start children (dpkg,
		// maintainer scripts) that would otherwise survive.
		if c.Process == nil {
			return nil
		}
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
	c.WaitDelay = 5 * time.Second
	return c.Run()
}

// aptFreeBytes returns the bytes available to unprivileged users on dir's
// filesystem (the conservative figure: root may also use reserved blocks).
func aptFreeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
