package workbench

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// Browser control goes through this instance's authenticated SSH connection.
// It never relies on a host port that another application or VM can occupy.
func (s *Server) dialGuestBrowser(ctx context.Context, lifetime context.Context) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	processContext, cancel := context.WithCancel(lifetime)
	cmd := s.sshCommand(processContext, "-T", "-W", "127.0.0.1:18500", s.sshTarget())
	cmd.WaitDelay = 2 * time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		cancel()
		return nil, err
	}
	local, remote := net.Pipe()
	conn := &browserSSHConnection{Conn: local, cancel: cancel, closers: []io.Closer{input, output}}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := cmd.Start(); err != nil {
		conn.Close()
		remote.Close()
		return nil, err
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		_, _ = io.Copy(input, remote)
		_ = input.Close()
	}()
	go func() {
		_, _ = io.Copy(remote, output)
		_ = remote.Close()
		cancel()
		<-written
		_ = cmd.Wait()
	}()
	if err := ctx.Err(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

type browserSSHConnection struct {
	net.Conn
	cancel  context.CancelFunc
	closers []io.Closer
	once    sync.Once
}

func (c *browserSSHConnection) Close() error {
	c.once.Do(func() {
		c.cancel()
		for _, closer := range c.closers {
			_ = closer.Close()
		}
	})
	return c.Conn.Close()
}
