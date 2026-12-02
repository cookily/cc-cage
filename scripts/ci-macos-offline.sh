#!/usr/bin/env bash
# Linux runner, native CPU. Inputs are the release's pinned disk, packages and generated guest script.
set -euo pipefail
arch=$(dpkg --print-architecture)
case "$arch" in
  amd64) lima_arch=x86_64; mise_arch=x64 ;;
  arm64) lima_arch=aarch64; mise_arch=arm64 ;;
  *) exit 2 ;;
esac
repo=$(pwd -P)
guest=$(cd "$1" && pwd -P)
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/cage-inputs.XXXXXXXX")
out=$2
mkdir -p "$out"
out=$(cd "$out" && pwd -P)
cd "$work"
mkdir -p disk collected/{archives,lists,keys,schemas,tools,initial-tools} mnt
download() { curl --fail --location --silent --show-error --retry 4 --connect-timeout 20 --max-time 900 "$1" -o "$2"; }

/usr/bin/python3 - "$repo/third_party/lima/templates/_images/debian-13.yaml" "$lima_arch" <<'PY'
import pathlib, sys, yaml
images = yaml.safe_load(pathlib.Path(sys.argv[1]).read_text())['images']
image = next(i for i in images if i['arch'] == sys.argv[2] and i['variant'] == 'genericcloud'
             and i['location'].startswith('https://cloud.debian.org/') and i.get('digest', '').startswith('sha512:'))
pathlib.Path('disk/url').write_text(image['location'] + '\n')
pathlib.Path('disk/sha512.digest').write_text(image['digest'] + '\n')
PY
download "$(cat disk/url)" disk/data
digest=$(cat disk/sha512.digest)
echo "${digest#sha512:}  disk/data" | sha512sum -c -
qemu-img convert -f qcow2 -O raw disk/data root.raw
# The Debian data partition is the largest; assert its identity by reading its dpkg database.
offset=$(sfdisk --json root.raw | jq -er '.partitiontable | .sectorsize * (.partitions | max_by(.size).start)')
sudo mount -t ext4 -o "loop,ro,noload,offset=$offset" root.raw mnt
trap 'sudo umount "$work/mnt"' EXIT
sudo test -s mnt/var/lib/dpkg/status
sudo tar --numeric-owner --one-file-system -C mnt -cf - . | docker import - cage-ci-debian:base
sudo umount mnt
trap - EXIT
rm root.raw

download https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key collected/keys/nodesource.asc
echo 'b42e0321dabdc24e892115da705cf061167eac12a317f23d329862d0aa0a271d  collected/keys/nodesource.asc' | sha256sum -c -
while IFS=$'\t' read -r platform target algorithm digest url; do
  [[ "$platform" == all || "$platform" == "$arch" ]] || continue
  file="collected/initial-tools/${url##*/}"
  download "$url" "$file"
  echo "$digest  $file" | "${algorithm}sum" -c -
done < "$repo/cmd/cage-offline-data/first-install.tsv"

source "$repo/internal/cage/tool-versions.env"
fetch_tool() {
  local key="CAGE_${1}_${arch^^}_SHA256" file=$2 url=$3
  local sum=${!key}
  mkdir -p "collected/tools/$sum"
  download "$url" "collected/tools/$sum/$file"
  echo "$sum  collected/tools/$sum/$file" | sha256sum -c -
}
fetch_tool GH gh.deb "https://github.com/cli/cli/releases/download/v$CAGE_GH_VERSION/gh_${CAGE_GH_VERSION}_linux_${arch}.deb"
fetch_tool MISE mise.tar.gz "https://github.com/jdx/mise/releases/download/v$CAGE_MISE_VERSION/mise-v$CAGE_MISE_VERSION-linux-$mise_arch.tar.gz"
fetch_tool CODE_SERVER code-server.deb "https://github.com/coder/code-server/releases/download/v$CAGE_CODE_SERVER_VERSION/code-server_${CAGE_CODE_SERVER_VERSION}_$arch.deb"
dpkg-deb -x collected/tools/*/code-server.deb editor
# Use the release's own schema collector against its exact bundled extensions.
sed -n '/^schema_url_resolve() {/,/^}/p; /^code_server_schemas() {/,/^}/p' "$repo/agent-vm.setup.sh" > schemas.sh
source ./schemas.sh
code_server_schemas editor/usr/lib/code-server/lib/vscode/extensions collected/schemas/code-server-machine-settings.json
jq -e '."json.schemas" | length > 0' collected/schemas/code-server-machine-settings.json
rm -rf editor

docker run --rm -v "$repo:/src:ro" -v "$work:/inputs" cage-ci-debian:base \
  bash /src/scripts/ci-macos-guest-packages.sh collect
tar --hard-dereference -C collected -cf collected.tar .
cd "$repo"
go run ./cmd/cage-offline-data assemble -collected "$work/collected.tar" -image-entry "$work/disk" \
  -version "$(cat VERSION)" -out "$out/offline"
docker run --rm --network none -v "$repo:/src:ro" -v "$guest:/guest:ro" -v "$out/offline:/offline:ro" \
  cage-ci-debian:base bash /src/scripts/ci-macos-guest-packages.sh verify
tar -C "$out" -cf "$out/payload.tar" offline
