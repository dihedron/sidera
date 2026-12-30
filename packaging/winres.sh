#!/bin/sh
# Gives the Windows binary its icon and the details that the properties of the
# file show, from the Makefile and the version: writes a .syso file for each
# architecture next to the main package, where "go build" for Windows finds it.
# GoReleaser runs it before each build; the files are not committed.
#
#   packaging/winres.sh VERSION    such as 1.2.3 or 1.2.4-SNAPSHOT-abcdef0
set -eu

version=${1:?want a version}
cd "$(dirname "$0")/.."

# value NAME: what the Makefile sets _APPLICATION_NAME to
value() { sed -n "s/^_APPLICATION_$1 *:*= *//p" Makefile | tr -d '\r'; }

name=$(value NAME)
rm -f "cmd/$name"/rsrc_windows_*.syso
# the version of the file is four numbers, and cannot say more
go run github.com/tc-hib/go-winres@v0.3.3 simply \
	--arch amd64,arm64 --out "cmd/$name/rsrc" --manifest none \
	--icon assets/logo/sidera-windows.ico \
	--product-name "$name" --file-description "$(value DESCRIPTION)" \
	--copyright "$(value COPYRIGHT)" --original-filename "$name.exe" \
	--product-version "$version" --file-version "${version%%-*}"
