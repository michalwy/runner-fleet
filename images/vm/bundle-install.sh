#!/bin/bash
# Turns a plain Ubuntu 24.04 into a VM of the fleet, from the files beside this one, and starts the agent. Runs as root at the first start of
# a VM. Jobs wait for it, so everything that can happen at the same time does.
#
# usage: install.sh <address of job-image.tar.zst>
set -euo pipefail
cd "$(dirname "$0")"
since() { echo "$SECONDS s: $1"; }

# fetch <address> <file>: some downloads hang for minutes, and the next try is fast. So one below 5 MB/s is given up after some seconds. The next
# try goes on where it was and may be slower, so that a slow network gets there too. The start script of the VM has the same function.
fetch() {
  local try from=- least=5000000
  for try in 1 2 3 4 5 6 7 8; do
    curl -sSf --connect-timeout 5 --speed-limit "$least" --speed-time 5 --continue-at "$from" --output "$2" "$1" && return
    case $? in 22 | 33 | 36) from=0 ;; *) from=- ;; esac # after a refusal from the beginning
    least=$((least / 4 + 1))
    sleep "$try"
  done
  return 1
}
fetch "$1" job-image.tar.zst &
download=$!

# The VM has a public address, and the cloud has no firewall in front of it. Nobody has to reach the VM.
for command in iptables ip6tables; do
  "$command" -w -A INPUT -i lo -j ACCEPT
  "$command" -w -A INPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
done
iptables -w -A INPUT -p udp --dport 68 -j ACCEPT # DHCP
ip6tables -w -A INPUT -p ipv6-icmp -j ACCEPT
iptables -w -P INPUT DROP
ip6tables -w -P INPUT DROP

# A new Ubuntu looks for updates at its first start. Updates come with the next bundle.
systemctl mask --now apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service 2> /dev/null

export DEBIAN_FRONTEND=noninteractive
newer=()
for package in debs/*.deb; do
  # shellcheck disable=SC2016 # dpkg fills these in
  read -r name version < <(dpkg-deb --show --showformat '${Package} ${Version}\n' "$package")
  present=$(dpkg-query --show --showformat '${Version}' "$name" 2> /dev/null) || present=
  # Not only what is missing: some packages want another one in exactly their own version.
  if [ -z "$present" ] || dpkg --compare-versions "$present" lt "$version"; then newer+=("$package"); fi
done
since "${#newer[@]} packages to install"
# Without fsync, because a VM that breaks down is not used again. If something is missing after all, Ubuntu's servers have it.
from_ubuntu() {
  echo 'the bundle is not enough, the rest comes from the servers of Ubuntu'
  apt-get update
  apt-get install --yes --no-install-recommends --option DPkg::Lock::Timeout=120 "$@"
}
[ ${#newer[@]} -eq 0 ] || dpkg --force-unsafe-io --install "${newer[@]}" || from_ubuntu --fix-broken
# After the others, because it wants them to be ready before it is even unpacked.
dpkg --force-unsafe-io --install sysbox-ce.deb || from_ubuntu ./sysbox-ce.deb
since 'packages installed'

install -m 0755 runner-fleet-agent /usr/local/bin/
install -m 0644 runner-fleet-agent.service /etc/systemd/system/
# A part of Sysbox sometimes hangs when it starts, and starts at once at the next try.
for _ in 1 2 3; do timeout 20 systemctl start sysbox docker && break; done
{ systemctl is-active sysbox && systemctl is-active docker; } || { journalctl --no-pager --lines 50 --unit 'sysbox*' --unit docker; exit 1; }
since 'Docker and Sysbox run'

wait "$download"
since 'job image downloaded'
docker load --input job-image.tar.zst
since 'job image loaded'
rm -rf job-image.tar.zst sysbox-ce.deb debs

systemctl daemon-reload
systemctl enable --now runner-fleet-agent
since 'agent started'
