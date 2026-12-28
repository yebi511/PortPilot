package sshroute

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"

	"golang.org/x/crypto/ssh"
)

type ErrorKind string

const (
	ErrorCanceled ErrorKind = "canceled"
	ErrorTimeout  ErrorKind = "timeout"
	ErrorNetwork  ErrorKind = "network"
	ErrorAuth     ErrorKind = "authentication"
	ErrorForward  ErrorKind = "forwarding"
	ErrorOther    ErrorKind = "other"
)

// Classify preserves the underlying error while identifying recoverable
// connection failures and failures that require user input.
func Classify(err error) ErrorKind {
	if errors.Is(err, context.Canceled) {
		return ErrorCanceled
	}
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return ErrorTimeout
	}
	var channel *ssh.OpenChannelError
	if errors.As(err, &channel) {
		return ErrorForward
	}
	if err != nil && strings.Contains(err.Error(), "ssh: unable to authenticate") {
		return ErrorAuth
	}
	if errors.As(err, &network) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return ErrorNetwork
	}
	return ErrorOther
}
