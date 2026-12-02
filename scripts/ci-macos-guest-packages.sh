#!/usr/bin/env bash
# Runs inside the Debian cloud image for the target architecture.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
desktop_packages=(locales tzdata iproute2 iptables tigervnc-standalone-server tigervnc-tools
  openbox xdg-utils x11-xserver-utils novnc websockify fonts-noto-cjk fonts-noto-color-emoji
  python3-xlib python3-pil xsettingsd xdotool libgtk-3-0 ibus ibus-gtk3
  gir1.2-ibus-1.0 gir1.2-gtk-3.0 python3-gi dbus-x11 pulseaudio pulseaudio-utils
  rsync uidmap fuse3 dbus-user-session openssh-server sudo gnupg)
case "$1" in
  collect)
    out=/inputs/collected
    arch=$(dpkg --print-architecture)
    echo "$arch" > "$out/arch"
    cp /etc/os-release "$out/os-release"
    install -m 0644 "$out/keys/nodesource.asc" /usr/share/keyrings/cage-ci-nodesource.asc
    cat > /tmp/cage-ci.list <<EOF
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] https://deb.debian.org/debian trixie main
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] https://deb.debian.org/debian trixie-updates main
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] https://deb.debian.org/debian-security trixie-security main
deb [signed-by=/usr/share/keyrings/cage-ci-nodesource.asc] https://deb.nodesource.com/node_24.x nodistro main
EOF
    mkdir -p /tmp/cage-lists/partial /tmp/cage-archives/partial
    apt_opts=(-o Dir::Etc::sourcelist=/tmp/cage-ci.list -o Dir::Etc::sourceparts=-
      -o Dir::State::lists=/tmp/cage-lists -o Dir::Cache::archives=/tmp/cage-archives
      -o Acquire::Languages=none -o Acquire::Retries=3 -o APT::Update::Error-Mode=any)
    apt-get "${apt_opts[@]}" update
    packages=(apt apt-utils libapt-pkg7.0 git curl jq zsh wget build-essential pkgconf patch
      ripgrep fd-find htop unzip zip ca-certificates sshfs libssl-dev libreadline-dev
      zlib1g-dev libyaml-dev libffi-dev python3 python3-pip python3-venv python3-dev
      chromium chromium-l10n fonts-liberation fonts-dejavu-core xvfb xauth)
    apt-get "${apt_opts[@]}" --download-only -y --no-install-recommends install \
      "${packages[@]}" "${desktop_packages[@]}" "$out"/initial-tools/nodejs_*.deb
    cp /tmp/cage-archives/*.deb "$out/archives/"
    cp /tmp/cage-lists/*_InRelease "$out/lists/"
    # APT may recompress indexes on disk. The signed Release covers their plain text.
    for index in /tmp/cage-lists/*_Packages*; do
      base=${index##*/}
      /usr/lib/apt/apt-helper cat-file "$index" > "$out/lists/${base%_Packages*}_Packages"
    done
    ;;
  verify)
    # This container has no network. Run the guest script emitted by the actual Mac app.
    printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d
    chmod 0755 /usr/sbin/policy-rc.d
    useradd -m -s /bin/bash cage
    printf 'cage ALL=(ALL) NOPASSWD: ALL\n' > /etc/sudoers.d/90-cage-ci
    chmod 0440 /etc/sudoers.d/90-cage-ci
    install -d /var/cache/cage-offline
    cp -a /offline/{apt,tools,files,schemas,node,claude} /var/cache/cage-offline/
    sudo -Hu cage bash /src/internal/offlinepack/guest-prepare.sh
    sudo -Hu cage bash /guest/tools.sh
    apt-get install -y --no-install-recommends "${desktop_packages[@]}"
    sudo -Hu cage bash /src/internal/offlinepack/guest-finish.sh
    test -f /etc/workbench/offline-install-finished
    test ! -e /var/cache/cage-offline
    test -z "$(dpkg --audit)"
    sudo -Hu cage bash -ec '
      export PATH="$HOME/.local/bin:$PATH"
      node --version; npm --version; claude --version; chromium --version; code-server --version
      test -s "$HOME/.local/share/code-server/Machine/settings.json"
    '
    ;;
  *) exit 2 ;;
esac
