package connections

import (
	"errors"
	"os"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"golang.org/x/crypto/ssh"
)

// IsTransient distinguishes transport failures from authentication,
// permission and other errors requiring a user decision.
func IsTransient(err error) bool {
	if errors.Is(err, ErrSuspended) {
		return true
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) {
		return false
	}
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, sftp.ErrSSHFxNoConnection) {
		return true
	}
	var status *sftp.StatusError
	if errors.As(err, &status) {
		return status.FxCode() == sftp.ErrSSHFxConnectionLost || status.FxCode() == sftp.ErrSSHFxNoConnection
	}
	var channel *ssh.OpenChannelError
	if errors.As(err, &channel) {
		return channel.Reason == ssh.ConnectionFailed || channel.Reason == ssh.ResourceShortage
	}
	kind := sshroute.Classify(err)
	return kind == sshroute.ErrorNetwork || kind == sshroute.ErrorTimeout
}
