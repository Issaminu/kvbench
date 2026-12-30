#!/usr/bin/env bash
# Build the drivers, or run one round, in the checkout that Verdict makes for one version of KVLite.
# run-verdict.sh copies this repository to the kvbench directory of the checkout.
#
#   bash kvbench/verdict/step.sh build [kvbench options]
#   bash kvbench/verdict/step.sh round [kvbench options]

set -euo pipefail

step="$1"
shift
checkout="${PWD}"
# This directory holds the drivers and the database files of this version.
work="${checkout}/kvbench-work"
readonly step checkout work

export KVBENCH_CACHE="${KVBENCH_CACHE:-${work}/cache}"
if [[ -d "${work}/jdk/bin" ]]; then
	export PATH="${work}/jdk/bin:${PATH}"
fi

# install_compilers selects fixed versions on Verdict (Linux, x86-64). A local test uses the compilers of the machine.
install_compilers() {
	export GOTOOLCHAIN=go1.26.8
	[[ "$(uname -sm)" == "Linux x86_64" ]] || return 0
	export RUSTUP_TOOLCHAIN=1.100.1
	rustup toolchain install "${RUSTUP_TOOLCHAIN}" --profile minimal --no-self-update
	# Eclipse Temurin 25.0.5.1
	curl -fsSL --retry 3 -o "${work}/jdk.tar.gz" \
		https://github.com/adoptium/temurin25-binaries/releases/download/jdk-25.0.5.1%2B2/OpenJDK25U-jdk_x64_linux_hotspot_25.0.5.1_2.tar.gz
	echo "760f91b22c3efc9bd1b64ff950598231be82928cc807e30691a0e7a2995a62c0  ${work}/jdk.tar.gz" | sha256sum -c -
	mkdir "${work}/jdk"
	tar -xzf "${work}/jdk.tar.gz" -C "${work}/jdk" --strip-components 1
	export PATH="${work}/jdk/bin:${PATH}"
}

round() {
	"${work}/kvbench" round -built "${work}/drivers" -data "${work}/data" "$@"
}

if [[ "${step}" == build ]]; then
	mkdir -p "${work}"
	install_compilers
	# The workspace makes the driver use this version of KVLite and not the release in its go.mod.
	printf 'go 1.26.0\nuse (\n\t"%s"\n\t"%s/kvbench"\n\t"%s/kvbench/drivers/go"\n)\n' "${checkout}" "${checkout}" "${checkout}" >"${work}/go.work"
	export GOWORK="${work}/go.work" GOFLAGS=-buildvcs=false
fi
cd kvbench
case "${step}" in
build)
	go version
	rustc --version
	java --version
	cc --version
	go build -o "${work}/kvbench" ./cmd/kvbench
	engines=()
	for ((i = 1; i < $#; i++)); do
		[[ "${!i}" != -engines ]] || engines=("${@:i:2}")
	done
	"${work}/kvbench" build -built "${work}/drivers" ${engines[@]+"${engines[@]}"}
	# The first round after a build is slower, so it is not a part of the measurement.
	round "$@"
	;;
round)
	round "$@"
	;;
*)
	echo "unknown step ${step}" >&2
	exit 1
	;;
esac
