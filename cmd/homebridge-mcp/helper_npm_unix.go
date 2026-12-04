//go:build unix

package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// fileOwner returns the uid owning the file info describes.
func fileOwner(info os.FileInfo) (uint32, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

// execNpm runs cmd with no shell, as cmd.as, in its own process group so
// the whole tree is killed when ctx ends. stdin is empty; stdout and stderr
// both go to stdout.
func execNpm(ctx context.Context, cmd npmCommand, stdout io.Writer) error {
	c := exec.CommandContext(ctx, cmd.path, cmd.args[1:]...)
	c.Dir = cmd.dir
	c.Env = cmd.env
	c.Stdin = nil
	c.Stdout = stdout
	c.Stderr = stdout
	c.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
		Credential: &syscall.Credential{
			Uid:    cmd.as.uid,
			Gid:    cmd.as.gid,
			Groups: cmd.as.groups,
		},
	}
	c.Cancel = func() error {
		// Kill the process group: npm starts children (node, lifecycle
		// scripts) that would otherwise survive it.
		if c.Process == nil {
			return nil
		}
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
	c.WaitDelay = 5 * time.Second
	return c.Run()
}
