FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2

RUN apk add --no-cache openssh \
    && adduser -D -s /bin/sh portpilot \
    && echo 'portpilot:portpilot-fixture' | chpasswd

COPY sshd_config /etc/ssh/portpilot_sshd_config
COPY entrypoint.sh /usr/local/bin/portpilot-sshd

RUN chmod +x /usr/local/bin/portpilot-sshd

EXPOSE 22
ENTRYPOINT ["/usr/local/bin/portpilot-sshd"]
