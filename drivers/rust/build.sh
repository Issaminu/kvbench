#!/bin/sh
# Build the Rust driver with the versions of Cargo.lock: build.sh OUTPUT
# KVBENCH_CACHE keeps the compiled crates.
set -eu

output="$1"
cd "$(dirname "$0")"
target="${KVBENCH_CACHE:-${HOME}/.cache/kvbench}/rust"
cargo build --quiet --release --locked --target-dir "${target}"
cp "${target}/release/kvbench-driver" "${output}"
