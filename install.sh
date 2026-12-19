#!/bin/sh
# Install berimbau from a release: download, verify the sha256, put it in place.
#   curl -fsSL https://github.com/gmbarragam/berimbau/releases/latest/download/install.sh | sh
# BERIMBAU_BIN_DIR   where the binary goes (default $HOME/.local/bin)
# BERIMBAU_RELEASE_URL   where berimbau_<os>_<arch>.tar.gz and checksums.txt are served
# On a terminal it then offers to install the service and to set up or scan projects.
# BERIMBAU_SERVICE, BERIMBAU_SETUP   either one set, even empty: it asks nothing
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
# Absolute: init runs after a cd to the project.
case $bin in
/*) ;;
*) bin=$PWD/$bin ;;
esac
tmp=$bin/.berimbau.new.$$
trap 'rm -f "$tmp"; rm -rf "$work"' EXIT
cp "$work/x/berimbau" "$tmp"
chmod 755 "$tmp"
# On the disk before the rename: a machine that stops in between must not leave an empty program.
sync || echo "warning: sync failed: do not stop the machine in the next minute" >&2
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
next="Next: cd <your project> && $hint init"

# It asks only a person: on a terminal (the script itself may be on stdin), and with
# neither variable set.
if [ -n "${BERIMBAU_SERVICE+x}" ] || [ -n "${BERIMBAU_SETUP+x}" ] || ! (: </dev/tty) 2>/dev/null; then
	echo "$next"
	exit 0
fi

# reply PROMPT: asks on the terminal and reads $answer from it. At the end of the input
# it fails, and nothing more is asked.
ended=
reply() {
	[ -z "$ended" ] || return 1
	printf '%s ' "$1" >/dev/tty
	IFS= read -r answer </dev/tty && return 0
	ended=1
	echo >/dev/tty
	return 1
}

# confirm QUESTION: Enter is yes, the end of the input is no.
confirm() {
	while reply "$1 [Y/n]"; do
		case $answer in
		"" | y | Y | yes) return 0 ;;
		n | N | no) return 1 ;;
		esac
	done
	return 1
}

if [ "$os" = linux ] && command -v systemctl >/dev/null 2>&1 && confirm "Install the service now"; then
	"$bin/berimbau" service install </dev/null ||
		echo "install: the service was not installed; to try again: $hint service install"
fi

if top=$(git rev-parse --show-toplevel 2>/dev/null) && [ -n "$top" ]; then
	if [ -d "$top/.berimbau" ]; then
		echo "This project has a board already; to register it here: $hint boards add \"$top\""
	elif confirm "Set up this project now"; then
		# init asks only with a terminal on both, else it writes a board with defaults.
		(cd "$top" && "$bin/berimbau" init </dev/tty >/dev/tty 2>&1) ||
			echo "install: the setup did not finish; to run it: cd \"$top\" && $hint init"
	else
		echo "$next"
	fi
elif reply "Directory to scan for projects (Enter to skip):" && [ -n "$answer" ]; then
	case $answer in
	"~") answer=$HOME ;;
	"~/"*) answer=$HOME/${answer#??} ;;
	esac
	"$bin/berimbau" boards scan -i "$answer" </dev/tty >/dev/tty 2>&1 ||
		echo "install: the scan did not finish; to run it: $hint boards scan -i \"$answer\""
else
	echo "$next"
fi
