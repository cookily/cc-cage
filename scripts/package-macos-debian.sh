#!/usr/bin/env bash
# Package a built Cage.app with the Debian disk pinned for its native architecture.
set -euo pipefail
if [[ $# -lt 2 || $# -gt 3 ]]; then
  echo 'Usage: package-macos-debian.sh Cage.app output-directory [downloaded.qcow2 | offline-directory]' >&2
  exit 2
fi
app=$(cd "$1" && pwd -P)
mkdir -p "$2"
out=$(cd "$2" && pwd -P)
repo=$(cd "$(dirname "$0")/.." && pwd -P)
version=$(tr -d '\r\n' < "$repo/VERSION")
plist="$app/Contents/Info.plist"
[[ "$(plutil -extract CageVersion raw "$plist")" == "$version" ]]
codesign --verify --deep --strict "$app"
case "$(lipo -archs "$app/Contents/MacOS/Cage")" in
  arm64) arch=arm64; lima_arch=aarch64 ;;
  x86_64) arch=amd64; lima_arch=x86_64 ;;
  *) echo 'Expected a single-architecture macOS build' >&2; exit 1 ;;
esac
name="Cage-lite-$version-macos-$arch-with-debian.dmg"
if [[ -d "${3:-}" ]]; then name="Cage-lite-$version-macos-$arch-offline.dmg"; fi
[[ ! -e "$out/$name" ]] || { echo "File already exists: $out/$name" >&2; exit 1; }
work=$(mktemp -d "$out/.cage-debian.XXXXXXXX")
mounted=false
cleanup() {
  if [[ "$mounted" == true ]]; then hdiutil detach -quiet "$work/mount" || return 1; fi
  rm -rf "$work"
}
trap cleanup EXIT
mkdir "$work/volume" "$work/mount"
bundle="$work/volume/Cage.app"
ditto "$app" "$bundle"
ln -s /Applications "$work/volume/Applications"
# offlinepack.Dir resolves Contents/Resources/cage to Contents/offline.
offline="$bundle/Contents/offline"
mkdir "$offline" "$offline/image"
ruby - "$repo/third_party/lima/templates/_images/debian-13.yaml" "$version" "$arch" "$lima_arch" "$offline" "${3:-}" <<'RUBY'
require 'yaml'
require 'json'
require 'digest'
require 'fileutils'
template, version, arch, lima_arch, offline, local_image = ARGV
images = YAML.safe_load(File.read(template)).fetch('images')
img = images.find { |i| i['arch'] == lima_arch && i['variant'] == 'genericcloud' &&
  i['location'].start_with?('https://cloud.debian.org/images/cloud/') && i['digest'].to_s.match?(/\Asha512:[a-f0-9]{128}\z/) }
abort "No pinned Debian genericcloud image for #{arch}" unless img
relative = 'image/debian.qcow2'
disk = File.join(offline, relative)
if File.directory?(local_image)
  manifest = JSON.parse(File.read(File.join(local_image, 'manifest.json')))
  abort 'Wrong offline package' unless manifest.values_at('format','version','arch') == [1, version, arch]
  meta = manifest.fetch('image')
  abort 'Wrong pinned disk' unless meta.values_at('url','digest') == img.values_at('location','digest')
  entries = manifest.fetch('files')
  names = entries.map { |entry| entry.fetch('path') }
  required = %w[apt/sources.list apt/security.list node/nodejs.deb claude/cli.tgz claude/platform.tgz]
  abort 'Incomplete first-install tools' unless (required - names).empty? && names.uniq == names
  files = entries + [meta]
  files.each do |entry|
    rel = entry.fetch('path')
    abort 'Unsafe file path' if rel.split('/', -1).any? { |p| ['', '.', '..'].include?(p) }
    abort 'Reserved path' if rel == 'manifest.json'
    src = File.realpath(File.join(local_image, rel))
    abort 'Source path escaped' unless src.start_with?(File.realpath(local_image) + '/')
    dst = File.join(offline, rel)
    FileUtils.mkdir_p(File.dirname(dst))
    FileUtils.copy_file(src, dst)
    abort "Size mismatch: #{rel}" unless File.size(dst) == entry.fetch('size')
    valid = if entry.equal?(meta)
      'sha512:' + Digest::SHA512.file(dst).hexdigest == img.fetch('digest')
    else
      Digest::SHA256.file(dst).hexdigest == entry.fetch('sha256')
    end
    abort "Digest mismatch: #{rel}" unless valid
  end
  # Use one conventional path in both variants for the mounted-copy check.
  unless meta['path'] == relative
    abort 'Conflicting disk path' if File.exist?(disk)
    File.rename(File.join(offline, meta['path']), disk)
    meta['path'] = relative
  end
  File.write(File.join(offline, 'manifest.json'), JSON.pretty_generate(manifest) + "\n")
  exit
elsif local_image.empty?
  ok = system('curl', '-fLsS', '--retry', '3', '--connect-timeout', '20', '--max-time', '1200', '-o', disk, img.fetch('location'))
  abort 'Failed to download the pinned Debian disk' unless ok
else
  FileUtils.copy_file(local_image, disk)
end
abort 'Debian disk SHA-512 mismatch' unless 'sha512:' + Digest::SHA512.file(disk).hexdigest == img.fetch('digest')
meta = { 'format' => 1, 'version' => version, 'arch' => arch, 'files' => [],
         'image' => { 'path' => relative, 'url' => img.fetch('location'), 'digest' => img.fetch('digest'), 'size' => File.size(disk) } }
File.write(File.join(offline, 'manifest.json'), JSON.pretty_generate(meta) + "\n")
RUBY
codesign --force --sign - --entitlements "$repo/packaging/macos/cage-app.entitlements" "$bundle"
codesign --verify --deep --strict "$bundle"
kbytes=$(du -sk "$work/volume" | awk '{print $1}')
size=$(( kbytes / 1024 + 192 ))
hdiutil create -quiet -size "${size}m" -fs HFS+ -volname "Cage lite $version + Debian" \
  -srcfolder "$work/volume" -format UDZO "$work/$name"
hdiutil verify -quiet "$work/$name"
hdiutil attach -quiet -readonly -nobrowse -mountpoint "$work/mount" "$work/$name"
mounted=true
actual="$work/mount/Cage.app"
codesign --verify --deep --strict "$actual"
[[ "$(readlink "$work/mount/Applications")" == /Applications ]]
cmp "$offline/manifest.json" "$actual/Contents/offline/manifest.json"
cmp "$offline/image/debian.qcow2" "$actual/Contents/offline/image/debian.qcow2"
hdiutil detach -quiet "$work/mount"
mounted=false
ln "$work/$name" "$out/$name"
shasum -a 256 "$out/$name"
