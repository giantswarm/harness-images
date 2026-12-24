#!/usr/bin/env bash
# The CLI pins of the harness images. Renovate moves a pin's version (the ARG
# line of harnesses/<name>/Dockerfile and the Pinned*Version constant the
# harness checks the installed binary against, see renovate-custom.json5); the
# per-architecture sha256 ARGs come from the vendor's own checksums, which no
# Renovate datasource reads, so this script owns them.
#
#   scripts/harness-cli-pins.sh check   # versions agree, checksums are the vendor's; exit 1 otherwise
#   scripts/harness-cli-pins.sh update  # rewrite the checksums to the vendor's for the pinned versions
#
# omp: the release's SHA256SUMS.txt.
set -euo pipefail

cd "$(dirname "$0")/.."

omp_df=harnesses/omp/Dockerfile
omp_go=harnesses/omp/internal/config/config.go

mode=${1:-}
case "$mode" in check | update) ;; *)
	echo "usage: $0 check|update" >&2
	exit 2
	;;
esac

arg() { sed -n "s/^ARG $2=//p" "$1"; }
const() { sed -n "s/^[[:space:]]*$2[[:space:]]*=[[:space:]]*\"\\(.*\\)\"/\\1/p" "$1"; }
fetch() { curl -fsSL --retry 3 --max-time 60 "$1"; }

problems=0
fail() {
	echo "harness-cli-pins: $*" >&2
	problems=1
}

# pin <label> <dockerfile> <version ARG> <amd64 ARG> <arm64 ARG> <go file> <go const> <amd64 sha> <arm64 sha>
pin() {
	local label=$1 df=$2 vararg=$3 amdarg=$4 armarg=$5 gofile=$6 goconst=$7 amd=$8 arm=$9
	local version
	version=$(arg "$df" "$vararg")
	[ -n "$version" ] || {
		fail "$label: no ARG $vararg in $df"
		return
	}
	[ "$(const "$gofile" "$goconst")" = "$version" ] ||
		fail "$label: $df pins $version, $gofile $goconst is '$(const "$gofile" "$goconst")'"
	if [ "$mode" = check ]; then
		[ "$(arg "$df" "$amdarg")" = "$amd" ] ||
			fail "$label $version: $amdarg in $df is not the vendor's checksum ($amd); run: scripts/harness-cli-pins.sh update"
		[ "$(arg "$df" "$armarg")" = "$arm" ] ||
			fail "$label $version: $armarg in $df is not the vendor's checksum ($arm); run: scripts/harness-cli-pins.sh update"
	fi
	if [ "$mode" = update ]; then
		sed -i "s/^ARG $amdarg=.*/ARG $amdarg=$amd/;s/^ARG $armarg=.*/ARG $armarg=$arm/" "$df"
	fi
}

omp_version=$(arg "$omp_df" OMP_VERSION)
sums=$(fetch "https://github.com/can1357/oh-my-pi/releases/download/v${omp_version}/SHA256SUMS.txt")
omp_amd=$(awk '$2 == "omp-linux-musl-x64" {print $1}' <<<"$sums")
omp_arm=$(awk '$2 == "omp-linux-musl-arm64" {print $1}' <<<"$sums")

for sum in "$omp_amd" "$omp_arm"; do
	[[ $sum =~ ^[0-9a-f]{64}$ ]] || {
		echo "harness-cli-pins: a vendor checksum is missing or malformed ('$sum')" >&2
		exit 1
	}
done

pin "omp" "$omp_df" OMP_VERSION OMP_AMD64_SHA256 OMP_ARM64_SHA256 \
	"$omp_go" PinnedOmpVersion "$omp_amd" "$omp_arm"

if [ "$mode" = update ]; then
	# The checksums are now the vendor's; only a version disagreement remains a problem.
	"$0" check || exit 1
	exit 0
fi
exit "$problems"
