#!/usr/bin/env bash
set -euo pipefail
image=$1
variant=$2
version=$3
machine=$4
qa=$(mktemp -d /private/tmp/cage-ci.XXXXXXXX)
mkdir "$qa/mount" "$qa/profile"
mounted=false
started=false
c="$qa/Cage.app/Contents"
export CLAUDE_CAGE_CONFIG="$qa/profile/config.json"
cleanup() {
  if [[ "$started" == true ]]; then "$c/Resources/cage" prepare-update --json >/dev/null || true; fi
  if [[ "$mounted" == true ]]; then hdiutil detach -quiet "$qa/mount" || return 1; fi
  rm -rf "$qa"
}
trap cleanup EXIT
hdiutil verify -quiet "$image"
hdiutil attach -quiet -readonly -nobrowse -mountpoint "$qa/mount" "$image"
mounted=true
test "$(readlink "$qa/mount/Applications")" = /Applications
ditto "$qa/mount/Cage.app" "$qa/Cage.app"
hdiutil detach -quiet "$qa/mount"
mounted=false
codesign --verify --deep --strict "$qa/Cage.app"
test "$(plutil -extract CageVersion raw "$c/Info.plist")" = "$version"
for program in "$c/MacOS/Cage" "$c/Resources/cage" "$c/Resources/mihomo" "$c/Resources/CageUpdateInstaller"; do
  test "$(lipo -archs "$program")" = "$machine"
done
case "$variant" in
  online) test ! -e "$c/offline" ;;
  offline)
    ruby -rjson -rdigest - "$c/offline" "$version" "$machine" <<'RUBY'
root, version, machine = ARGV
manifest = JSON.parse(File.read(File.join(root, 'manifest.json')))
arch = {'arm64' => 'arm64', 'x86_64' => 'amd64'}.fetch(machine)
abort 'Wrong payload' unless manifest.values_at('format', 'version', 'arch') == [1, version, arch]
files = manifest.fetch('files')
paths = files.map { |item| item.fetch('path') }
required = %w[apt/sources.list apt/security.list node/nodejs.deb claude/cli.tgz claude/platform.tgz]
abort 'Missing offline tools' unless (required - paths).empty?
files.each do |item|
  path = File.join(root, item.fetch('path'))
  abort "Invalid #{path}" unless File.size(path) == item.fetch('size') && Digest::SHA256.file(path).hexdigest == item.fetch('sha256')
end
disk = manifest.fetch('image')
path = File.join(root, disk.fetch('path'))
abort 'Invalid guest disk' unless File.size(path) == disk.fetch('size') && 'sha512:' + Digest::SHA512.file(path).hexdigest == disk.fetch('digest')
RUBY
    ;;
  *) exit 2 ;;
esac
cage="$c/Resources/cage"
test "$("$cage" version)" = "$version"
"$cage" verify-vm-assets
"$cage" verify-web-assets
started=true
"$cage" desktop --json > "$qa/entry.json"
url=$(jq -er 'select(.status == "ready") | .url | select(test("^http://(127\\.0\\.0\\.1|localhost|\\[::1\\]):[0-9]+/"))' "$qa/entry.json")
curl --noproxy '*' -fsS --max-time 15 "$url" -o "$qa/home.html"
grep -q '<title>Cage lite</title>' "$qa/home.html"
shasum -a 256 "$image"
