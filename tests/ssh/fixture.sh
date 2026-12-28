#!/bin/bash
set -euo pipefail

root="$(cd "$(dirname "$0")/../.." && pwd)"
fixture="$root/.build/ssh-fixture"
export PORTPILOT_FIXTURE_DIR="$fixture"

compose() {
  docker compose --project-name portpilot-ssh-fixture -f "$root/tests/ssh/compose.yml" "$@"
}

prepare_keys() {
  mkdir -p "$fixture"
  chmod 700 "$fixture"
  if [[ ! -f "$fixture/id_ed25519" ]]; then
    ssh-keygen -q -t ed25519 -N '' -f "$fixture/id_ed25519"
  fi
  if [[ ! -f "$fixture/id_ed25519_encrypted" ]]; then
    ssh-keygen -q -t ed25519 -N 'portpilot-fixture-passphrase' -f "$fixture/id_ed25519_encrypted"
  fi
  if [[ ! -f "$fixture/id_rsa" ]]; then
    ssh-keygen -q -t rsa -b 2048 -N '' -f "$fixture/id_rsa"
  fi
  cat "$fixture/id_ed25519.pub" "$fixture/id_ed25519_encrypted.pub" "$fixture/id_rsa.pub" > "$fixture/authorized_keys"
}

write_config() {
  local direct_address jump_address deny_address no_sftp_address
  direct_address="$(compose port direct 22)"
  jump_address="$(compose port jump-a 22)"
  deny_address="$(compose port deny-jump 22)"
  no_sftp_address="$(compose port no-sftp 22)"
  printf '{"direct":"%s","jumpA":"%s","singleTarget":"single-target:22","jumpB":"jump-b:22","target":"target:22","denyJump":"%s","noSftp":"%s"}\n' \
    "$direct_address" "$jump_address" "$deny_address" "$no_sftp_address" > "$fixture/endpoints.json"
  cat > "$fixture/ssh_config" <<EOF
Host *
    User portpilot
    IdentityFile "$fixture/id_ed25519"
    IdentitiesOnly yes
    StrictHostKeyChecking accept-new
    UserKnownHostsFile "$fixture/known_hosts"
    GlobalKnownHostsFile /dev/null
    BatchMode yes
    ConnectTimeout 10
    LogLevel ERROR
Host direct
    HostName 127.0.0.1
    Port ${direct_address##*:}
Host jump-a
    HostName 127.0.0.1
    Port ${jump_address##*:}
Host single-target
    HostName single-target
    ProxyJump jump-a
Host jump-b
    HostName jump-b
    ProxyJump jump-a
Host target
    HostName target
    ProxyJump jump-a,jump-b
EOF
  printf '%s\n' "$fixture/ssh_config"
}

verify() {
  local host result mapping
  for host in direct single-target target; do
    result="$(ssh -F "$fixture/ssh_config" "$host" 'cat files/server.txt')"
    [[ "$result" == "$host" ]] || { printf 'Unexpected host: %s\n' "$result" >&2; exit 1; }
    printf 'pwd\nls files\n' | sftp -q -b - -F "$fixture/ssh_config" "$host"
    printf 'Verified SSH and SFTP: %s\n' "$host"
  done

  for host in single-target jump-b target; do
    mapping="$(compose port "$host" 22 2>/dev/null || true)"
    case "$mapping" in
      ''|':0') ;;
      *) printf 'Internal host %s has a published port: %s\n' "$host" "$mapping" >&2; exit 1 ;;
    esac
  done
  if compose exec -T jump-a ssh-keyscan -T 2 target >/dev/null 2>&1; then
    printf 'The final host is unexpectedly reachable directly from jump-a.\n' >&2
    exit 1
  fi
  printf 'Verified internal targets require their configured jump routes.\n'
}

case "${1:-}" in
  up)
    prepare_keys
    compose build direct
    compose up -d --no-build --wait
    rm -f "$fixture/known_hosts"
    write_config
    ;;
  verify)
    verify
    ;;
  down)
    compose down --remove-orphans
    ;;
  config)
    write_config
    ;;
  *)
    printf 'Usage: %s {up|verify|down|config}\n' "$0" >&2
    exit 2
    ;;
esac
