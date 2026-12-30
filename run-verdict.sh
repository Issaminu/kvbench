#!/usr/bin/env bash
# Run kvbench on Verdict (https://verdict.build). The host needs Git and the Verdict CLI. The import command also needs Go and jq.

set -euo pipefail

readonly usage="usage: ./run-verdict.sh COMMAND [kvbench options] [-- verdict options]

  engines        measure all engines with the KVLite working tree
  compare REF    compare the KVLite working tree with a branch, tag, or commit
  import RUN_ID  write the kvbench report of a finished run

Environment:
  KVLITE_DIR            KVLite checkout to measure (default: ../kvlite)
  KVBENCH_RESULTS_DIR   directory for import (default: ./results/RUN_ID)

kvbench options: -scale, -workloads, -case, -mode, -engines
Useful verdict options: --rounds N (default: 5 for engines, 10 for compare), --cores N (default: 4), --max-usd 5, --detach, and --local (no upload and no cost)"

fail() {
	echo "$1" >&2
	exit 1
}

command="${1:-}"
[[ $# -eq 0 ]] || shift
suite_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
readonly command suite_dir

# import_side writes the report of the rounds of one side, or of both sides if they have the same code.
import_side() {
	local directory="$1"
	shift
	verdict logs "${run_id}" --phase bench --no-summary --no-color "$@" |
		(cd "${suite_dir}" && go run ./cmd/kvbench import -results "${directory}")
	echo "Results: ${directory}"
}

case "${command}" in
engines) base="." ;;
compare)
	base="${1:-}"
	[[ -n "${base}" && "${base}" != -* ]] || fail "${usage}"
	shift
	;;
import)
	run_id="${1:-}"
	[[ -n "${run_id}" ]] || fail "${usage}"
	results_dir="${KVBENCH_RESULTS_DIR:-${suite_dir}/results/${run_id}}"
	mkdir -p "${results_dir}"
	results_dir="$(cd "${results_dir}" && pwd -P)"
	# This file has the processor, the versions, and the result of Verdict.
	# The build log has the versions of the compilers.
	verdict logs "${run_id}" --phase build --no-summary --no-color >"${results_dir}/build.log"
	verdict results "${run_id}" --cases --full-commands --json >"${results_dir}/verdict.json"
	if jq -e '.baseline.ref == .candidate.ref' "${results_dir}/verdict.json" >/dev/null; then
		import_side "${results_dir}"
	else
		import_side "${results_dir}/baseline" --side baseline
		import_side "${results_dir}/candidate" --side candidate
	fi
	exit
	;;
*) fail "${usage}" ;;
esac

kvlite_dir="${KVLITE_DIR:-${suite_dir}/../kvlite}"
[[ -f "${kvlite_dir}/go.mod" ]] || fail "${kvlite_dir} is not a KVLite checkout: set KVLITE_DIR"
kvlite_dir="$(cd "${kvlite_dir}" && pwd -P)"
readonly kvlite_dir

options=()
while [[ $# -gt 0 && "$1" != -- ]]; do
	options+=("$1")
	shift
done
[[ $# -eq 0 ]] || shift

if [[ "${command}" == compare && " ${options[*]-} " != *" -engines "* ]]; then
	options+=(-engines kvlite)
fi
verdict_options=("$@")
# add_default adds a Verdict option that the caller did not set.
add_default() {
	[[ " ${verdict_options[*]-} " == *" $1"[\ =]* ]] || verdict_options+=("$1" "$2")
}
if [[ "${command}" == engines ]]; then
	# Both sides have the same code, so each round gives two samples.
	add_default --rounds 5
else
	add_default --rounds 10
fi
add_default --cores 4

# Copy only the files that Git knows or would add, because --mount also uploads results and build outputs.
copy="$(mktemp -d)"
readonly copy
trap 'rm -r "${copy}"' EXIT
(
	cd "${suite_dir}"
	git ls-files --cached --others --exclude-standard -z |
		while IFS= read -r -d '' file; do [[ ! -f "${file}" ]] || printf '%s\0' "${file}"; done |
		tar --null -cf - -T -
) | tar -xf - -C "${copy}"

arguments=""
[[ ${#options[@]} -eq 0 ]] || printf -v arguments ' %q' "${options[@]}"
# Verdict does not see changes in the mounted files, so a saved build can have old code.
verdict bench "${base}" . \
	--repo-path "${kvlite_dir}" \
	--repo "kvbench-${command}" \
	--mount "${copy}:kvbench" \
	--build "bash kvbench/verdict/step.sh build${arguments}" \
	--bench "bash kvbench/verdict/step.sh round${arguments}" \
	--no-build-cache \
	"${verdict_options[@]}"
