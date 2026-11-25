#!/usr/bin/env bash
# Collect electron-builder's platform-native desktop bundles under stable release names.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
bundles="app/out"
out="dist/app"

if [ ! -d "$bundles" ]; then
	echo "no bundles at $bundles — run make app rather than this script" >&2
	exit 1
fi

mkdir -p "$out"

case "$(uname -m)" in
x86_64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) arch="$(uname -m)" ;;
esac

shopt -s nullglob

made=0
for deb in "$bundles"/*.deb; do
	cp "$deb" "$out/distributed-app_${version}_linux_${arch}.deb"
	made=1
done

for dmg in "$bundles"/*.dmg; do
	cp "$dmg" "$out/distributed-app_${version}_darwin_${arch}.dmg"
	made=1
done

for bundle in "$bundles"/mac*/Distributed.app; do
	# Package metadata must match the supported Mac minimum, regardless of the
	# SDK and Electron defaults on the native builder.
	minimum=$(/usr/libexec/PlistBuddy -c 'Print :LSMinimumSystemVersion' "$bundle/Contents/Info.plist")
	if [ "$minimum" != 26.0 ]; then
		echo "$bundle must declare LSMinimumSystemVersion 26.0, got $minimum" >&2
		exit 1
	fi
	tar -czf "$out/distributed-app_${version}_darwin_${arch}.app.tar.gz" \
		-C "$(dirname "$bundle")" "$(basename "$bundle")"
done

if [ "$made" -eq 0 ]; then
	echo "electron-builder made no .deb or .dmg under $bundles" >&2
	exit 1
fi

ls -l "$out"
