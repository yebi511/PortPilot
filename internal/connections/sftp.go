package connections

import (
	"context"
	"fmt"
	"io"
	"path"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"golang.org/x/crypto/ssh"
)

const OperationTimeout = 30 * time.Second

// Session owns an SFTP channel. A pooled session can be canceled independently
// of other channels on the same authenticated SSH route.
type Session struct {
	route     *sshroute.Route
	channel   *ssh.Session
	client    *sftp.Client
	responses *io.PipeReader
	ownRoute  bool
	done      chan struct{}
	closeOnce sync.Once
}

type sessionWriter struct {
	io.Writer
	channel *ssh.Session
}

func (w sessionWriter) Close() error { return w.channel.Close() }

func OpenSFTP(ctx context.Context, route *sshroute.Route) (*Session, error) {
	session, err := openSFTP(ctx, route, true)
	if err != nil {
		_ = route.Close()
	}
	return session, err
}

func openSFTP(ctx context.Context, route *sshroute.Route, ownRoute bool) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, sshroute.DefaultTimeout)
	defer cancel()
	// No independent channel exists until NewSession receives an SSH reply.
	// A stalled channel-open handshake is a failure of the transport itself.
	stop := context.AfterFunc(ctx, func() { _ = route.Close() })
	channel, err := route.Destination().NewSession()
	stop()
	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = route.Close()
		return nil, ctxErr
	}
	if err != nil {
		return nil, fmt.Errorf("无法打开 SSH 会话: %w", err)
	}
	stop = context.AfterFunc(ctx, func() { closeChannel(route, channel) })
	client, responses, err := connectSFTPChannel(channel)
	stop()
	if ctxErr := ctx.Err(); ctxErr != nil {
		if responses != nil {
			_ = responses.Close()
		}
		closeChannel(route, channel)
		return nil, ctxErr
	}
	if err != nil {
		closeChannel(route, channel)
		return nil, fmt.Errorf("无法打开 SFTP 子系统: %w", err)
	}
	s := &Session{route: route, channel: channel, client: client, responses: responses, ownRoute: ownRoute, done: make(chan struct{})}
	go func() {
		_ = client.Wait()
		s.Close()
	}()
	return s, nil
}

func connectSFTPChannel(channel *ssh.Session) (*sftp.Client, *io.PipeReader, error) {
	input, err := channel.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	output, err := channel.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	stderr, err := channel.StderrPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := channel.RequestSubsystem("sftp"); err != nil {
		return nil, nil, err
	}
	go io.Copy(io.Discard, stderr)
	// Client.Close waits for the receive loop. Closing this local pipe wakes
	// it immediately even if the server delays acknowledging a channel close.
	reader, writer := io.Pipe()
	go func() {
		_, err := io.Copy(writer, output)
		_ = writer.CloseWithError(err)
	}()
	client, err := sftp.NewClientPipe(reader, sessionWriter{Writer: input, channel: channel})
	if err != nil {
		_ = reader.Close()
		return nil, nil, err
	}
	return client, reader, nil
}

func closeChannel(route *sshroute.Route, channel *ssh.Session) {
	watchdog := time.AfterFunc(2*time.Second, func() { _ = route.Close() })
	_ = channel.Close()
	watchdog.Stop()
}

func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Close() {
	s.closeOnce.Do(func() {
		defer close(s.done)
		if s.ownRoute {
			_ = s.route.Close()
		}
		_ = s.responses.Close()
		_ = s.channel.Close()
		_ = s.client.Close()
	})
}

// Do applies the request context to otherwise synchronous protocol methods.
func (s *Session) Do(ctx context.Context, action func(*sftp.Client) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, OperationTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, s.Close)
	err := action(s.client)
	stop()
	if ctxErr := ctx.Err(); ctxErr != nil {
		s.Close()
		return ctxErr
	}
	return err
}

func (s *Session) InitialDirectory(ctx context.Context, configured string) (filesystem.Directory, error) {
	return s.List(ctx, "", configured)
}

// List resolves the server's canonical path. Relative paths are relative to
// the current browser directory, or the remote home if no directory is open.
func (s *Session) List(ctx context.Context, current, requested string) (filesystem.Directory, error) {
	var result filesystem.Directory
	err := s.Do(ctx, func(client *sftp.Client) error {
		if current == "" {
			home, err := client.Getwd()
			if err != nil {
				return err
			}
			current = home
		}
		if !path.IsAbs(requested) {
			requested = path.Join(current, requested)
		}
		canonical, err := client.RealPath(requested)
		if err != nil {
			return err
		}
		entries, err := client.ReadDirContext(ctx, canonical)
		if err != nil {
			return err
		}
		result = filesystem.Directory{Path: canonical, Entries: make([]filesystem.Entry, 0, len(entries))}
		for _, info := range entries {
			result.Entries = append(result.Entries, filesystem.Metadata(path.Join(canonical, info.Name()), info))
		}
		return nil
	})
	if err != nil {
		return filesystem.Directory{}, fmt.Errorf("无法读取远程目录 %q: %w", requested, err)
	}
	return result, nil
}
