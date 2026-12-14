#!/bin/sh
# Install berimbau from a release: download, verify the sha256, put it in place.
#   curl -fsSL https://github.com/gmbarragam/berimbau/releases/latest/download/install.sh | sh
# BERIMBAU_BIN_DIR   where the binary goes (default $HOME/.local/bin)
# BERIMBAU_RELEASE_URL   where berimbau_<os>_<arch>.tar.gz and checksums.txt are served
set -eu

fail() {
	echo "install: $*" >&2
	exit 1
}

os=$(uname -s)
machine=$(uname -m)
case $os in
Linux) os=linux ;;
Darwin) os=darwin ;;
esac
case $machine in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
esac
case ${os}/${arch:-} in
linux/amd64 | linux/arm64 | darwin/amd64 | darwin/arm64) ;;
*) fail "unsupported $os/$machine; berimbau supports linux and darwin on amd64 and arm64" ;;
esac

if command -v curl >/dev/null 2>&1; then
	download() { curl -fsSL -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
	download() { wget -qO "$2" "$1"; }
else
	fail "need curl or wget to download the release"
fi
command -v tar >/dev/null 2>&1 || fail "need tar"
if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | { read -r sum _; echo "$sum"; }; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | { read -r sum _; echo "$sum"; }; }
else
	fail "need sha256sum or shasum"
fi

url=${BERIMBAU_RELEASE_URL:-https://github.com/gmbarragam/berimbau/releases/latest/download}
url=${url%/}
file=berimbau_${os}_${arch}.tar.gz

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

download "$url/$file" "$work/$file" || fail "could not download $url/$file"
download "$url/checksums.txt" "$work/checksums.txt" || fail "could not download $url/checksums.txt"

expected=
while read -r sum name; do
	if [ "${name#\*}" = "$file" ]; then
		expected=$sum
		break
	fi
done <"$work/checksums.txt"
[ -n "$expected" ] || fail "no checksum for $file in $url/checksums.txt"

got=$(sha256 "$work/$file")
if [ "$got" != "$expected" ]; then
	fail "checksum mismatch for $file: expected $expected, got $got"
fi

mkdir "$work/x"
tar -xzf "$work/$file" -C "$work/x" berimbau || fail "could not extract berimbau from $file"

bin=${BERIMBAU_BIN_DIR:-$HOME/.local/bin}
mkdir -p "$bin"
tmp=$bin/.berimbau.new.$$
trap 'rm -f "$tmp"; rm -rf "$work"' EXIT
cp "$work/x/berimbau" "$tmp"
chmod 755 "$tmp"
mv -f "$tmp" "$bin/berimbau"

hint=berimbau
case ":$PATH:" in
*":$bin:"*) ;;
*)
	hint=$bin/berimbau
	echo "$bin is not on your PATH; add it, for example: export PATH=\"$bin:\$PATH\""
	;;
esac

"$bin/berimbau" version
echo "Next: cd <your project> && $hint init"
