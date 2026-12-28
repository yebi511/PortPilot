#!/bin/sh
set -eu

ssh-keygen -A
mkdir -p /run/sshd /home/portpilot/.ssh /home/portpilot/files
chmod 700 /home/portpilot/.ssh
cp /fixture/authorized_keys /home/portpilot/.ssh/authorized_keys
chmod 600 /home/portpilot/.ssh/authorized_keys
chown -R portpilot:portpilot /home/portpilot
printf '%s\n' "$(hostname)" > /home/portpilot/files/server.txt
chown portpilot:portpilot /home/portpilot/files/server.txt

if [ "${PORTPILOT_DISABLE_FORWARDING:-}" = "1" ]; then
    exec /usr/sbin/sshd -D -e -f /etc/ssh/portpilot_sshd_config -o AllowTcpForwarding=no
fi
if [ "${PORTPILOT_DISABLE_SFTP:-}" = "1" ]; then
    sed '/^Subsystem sftp /d' /etc/ssh/portpilot_sshd_config > /tmp/portpilot_no_sftp_config
    exec /usr/sbin/sshd -D -e -f /tmp/portpilot_no_sftp_config
fi
exec /usr/sbin/sshd -D -e -f /etc/ssh/portpilot_sshd_config
