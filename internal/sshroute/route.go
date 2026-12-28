package sshroute

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Hop describes one authenticated SSH connection in an ordered route.
type Hop struct {
	Address string
	Config  *ssh.ClientConfig
}

// Route owns the SSH connections needed to reach a destination, including any
// intermediate jump hosts. Close tears down the root transport to unblock
// forwarding channels, then releases downstream connections.
type Route struct {
	clients   []*ssh.Client
	closeOnce sync.Once
	closeErr  error
	done      chan struct{}
	waitErr   error
}

const DefaultTimeout = 15 * time.Second

// HopError identifies the exact connection stage that failed.
type HopError struct {
	Index   int
	Address string
	Via     string
	Err     error
}

func (e *HopError) Error() string {
	if e.Via != "" {
		return fmt.Sprintf("SSH hop %d (%s via %s): %v", e.Index, e.Address, e.Via, e.Err)
	}
	return fmt.Sprintf("SSH hop %d (%s): %v", e.Index, e.Address, e.Err)
}

func (e *HopError) Unwrap() error { return e.Err }

// Dial establishes each SSH hop through the preceding authenticated host.
func Dial(ctx context.Context, hops []Hop) (*Route, error) {
	if len(hops) == 0 {
		return nil, errors.New("SSH route must contain a destination")
	}
	for i, hop := range hops {
		if _, _, err := net.SplitHostPort(hop.Address); err != nil {
			return nil, fmt.Errorf("SSH hop %d: invalid address: %w", i+1, err)
		}
		if hop.Config == nil || hop.Config.HostKeyCallback == nil {
			return nil, fmt.Errorf("SSH hop %d requires a host key verifier", i+1)
		}
	}

	route := &Route{done: make(chan struct{})}
	for i, hop := range hops {
		var upstream *ssh.Client
		var root *ssh.Client
		if i > 0 {
			upstream = route.clients[i-1]
			root = route.clients[0]
		}
		client, err := dialHop(ctx, upstream, root, hop)
		if err != nil {
			_ = route.Close()
			failed := &HopError{Index: i + 1, Address: hop.Address, Err: err}
			if i > 0 {
				failed.Via = hops[i-1].Address
			}
			return nil, failed
		}
		route.clients = append(route.clients, client)
	}
	go func() {
		route.waitErr = route.Destination().Wait()
		_ = route.Close()
		close(route.done)
	}()
	return route, nil
}

func dialHop(ctx context.Context, upstream, root *ssh.Client, hop Hop) (*ssh.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timeout := hop.Config.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var transport net.Conn
	var err error
	if upstream == nil {
		transport, err = (&net.Dialer{}).DialContext(ctx, "tcp", hop.Address)
	} else {
		transport, err = upstream.DialContext(ctx, "tcp", hop.Address)
	}
	if err != nil {
		return nil, err
	}

	// Closing the transport on cancellation also interrupts SSH handshakes
	// through a forwarding channel which does not support socket deadlines.
	stop := context.AfterFunc(ctx, func() {
		if root != nil {
			watchdog := time.AfterFunc(2*time.Second, func() { _ = root.Close() })
			defer watchdog.Stop()
		}
		_ = transport.Close()
	})
	conn, channels, requests, err := ssh.NewClientConn(transport, hop.Address, hop.Config)
	stop()
	if ctxErr := ctx.Err(); ctxErr != nil {
		if conn != nil {
			_ = conn.Close()
		}
		_ = transport.Close()
		return nil, ctxErr
	}
	if err != nil {
		_ = transport.Close()
		return nil, err
	}
	return ssh.NewClient(conn, channels, requests), nil
}

// Done is closed after the destination SSH link has terminated and the route's
// resources have been released. It is independent of the dial context.
func (r *Route) Done() <-chan struct{} { return r.done }

func (r *Route) Wait() error {
	<-r.done
	return r.waitErr
}

// Destination returns the authenticated SSH client for the route's final host.
// Its lifetime is owned by the route.
func (r *Route) Destination() *ssh.Client {
	return r.clients[len(r.clients)-1]
}

func (r *Route) Close() error {
	r.closeOnce.Do(func() {
		if len(r.clients) > 0 {
			r.closeErr = errors.Join(r.closeErr, r.clients[0].Close())
		}
		for i := len(r.clients) - 1; i > 0; i-- {
			r.closeErr = errors.Join(r.closeErr, r.clients[i].Close())
		}
	})
	return r.closeErr
}

// KeepAlive checks the entire authenticated chain and closes a route that
// does not answer within the bounded interval. SSH request rejection still
// counts as a response from a live remote host.
func (r *Route) KeepAlive(interval, timeout time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-r.Done():
				return
			case <-ticker.C:
			}
			response := make(chan error, 1)
			go func() {
				_, _, err := r.Destination().SendRequest("keepalive@openssh.com", true, nil)
				response <- err
			}()
			timer := time.NewTimer(timeout)
			select {
			case err := <-response:
				timer.Stop()
				if err == nil {
					continue
				}
			case <-timer.C:
			case <-r.Done():
				timer.Stop()
				return
			}
			_ = r.Close()
			return
		}
	}()
}
