#!/bin/sh
# Moves the archify pinned in the Dockerfile to another release tag:
#   scripts/update-archify.sh 3.5.0
# Downloads the tag's tarball, pins its sha256 and refreshes
# third_party/archify/LICENSE and NOTICE from it.
set -eu

if [ $# -ne 1 ]; then
	echo "usage: $0 <version, without the leading v>" >&2
	exit 2
fi
version=$1
case $version in
*[!0-9.]* | "") echo "not a version: $version" >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

url="https://codeload.github.com/tt-a1i/archify/tar.gz/refs/tags/v$version"
curl -fsSL -o "$tmp/archify.tgz" "$url"
sha=$(sha256sum "$tmp/archify.tgz" | cut -d' ' -f1)

dir="archify-$version/archify"
# Kept after the script ends, to run the tests against.
copy=$(mktemp -d)
tar -xzf "$tmp/archify.tgz" -C "$copy" --strip-components=2 "$dir"
if ! grep -q "\"version\": \"$version\"" "$copy/package.json"; then
	echo "warning: $dir/package.json does not say version $version" >&2
fi

sed -i \
	-e "s/^ARG ARCHIFY_VERSION=.*/ARG ARCHIFY_VERSION=$version/" \
	-e "s/^ARG ARCHIFY_SHA256=.*/ARG ARCHIFY_SHA256=$sha/" \
	"$root/Dockerfile"
mkdir -p "$root/third_party/archify"
cp "$copy/LICENSE" "$copy/NOTICE" "$root/third_party/archify/"
sed -i "s/^\[archify\](https:\/\/github.com\/tt-a1i\/archify) [0-9.]*,/[archify](https:\/\/github.com\/tt-a1i\/archify) $version,/" \
	"$root/THIRD_PARTY_NOTICES.md"

echo "archify $version pinned (sha256 $sha)."
echo "Read the release notes before merging: https://github.com/tt-a1i/archify/releases/tag/v$version"
echo "Then re-run the map's tests against it and build the image:"
echo "  ARCHIFY_DIR=$copy go test -count=1 ./cmd/farranest-archify"
echo "  docker build --target archify ."
