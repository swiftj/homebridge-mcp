//go:build unix

package main

import (
	"context"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// execNode runs cmd with no shell, as the helper's own user (root), in its
// own process group so the whole tree is killed when ctx ends. stdin is
// empty; stdout and stderr both go to stdout.
func execNode(ctx context.Context, cmd nodeCommand, stdout io.Writer) error {
	c := exec.CommandContext(ctx, cmd.path, cmd.args[1:]...)
	c.Dir = cmd.dir
	c.Env = cmd.env
	c.Stdin = nil
	c.Stdout = stdout
	c.Stderr = stdout
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		// Kill the process group: hb-service starts children (npm, node,
		// downloads) that would otherwise survive it.
		if c.Process == nil {
			return nil
		}
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
	c.WaitDelay = 5 * time.Second
	return c.Run()
}
