#!/bin/sh
# Build the C++ driver with a pinned RocksDB: build.sh OUTPUT
# The first build compiles RocksDB and takes some minutes. KVBENCH_CACHE keeps the library.
set -eu

output="$1"
cd "$(dirname "$0")"
cache="${KVBENCH_CACHE:-${HOME}/.cache/kvbench}/cpp"
cc="${CC:-cc}"
cxx="${CXX:-c++}"
mkdir -p "${cache}"
objects="$(mktemp -d "${cache}/build.XXXXXX")"
trap 'rm -r "${objects}" </dev/null' EXIT
. ../fetch.sh

# RocksDB 11.14.0, with the optimization flags of its own makefile and without optional libraries.
commit=3f56cbf410d680da46af16e6f19ab10da52be2f5
rocksdb="${cache}/rocksdb-${commit}"
if [ ! -d "${rocksdb}" ]; then
	# The cache keeps only the library without debug data, because the other files are large.
	mkdir "${objects}/source" "${objects}/library"
	(cache="${objects}/source" && fetch_commit rocksdb https://github.com/meta/rocksdb.git "${commit}")
	source="${objects}/source/rocksdb-${commit}"
	# nproc counts only the cores that this process can use. A Mac does not have it, and keeps some cores free.
	jobs="$(nproc 2>/dev/null || echo "$((($(getconf _NPROCESSORS_ONLN) + 1) / 2))")"
	ROCKSDB_DISABLE_SNAPPY=1 ROCKSDB_DISABLE_ZLIB=1 ROCKSDB_DISABLE_BZIP=1 ROCKSDB_DISABLE_LZ4=1 ROCKSDB_DISABLE_ZSTD=1 \
		ROCKSDB_DISABLE_GFLAGS=1 ROCKSDB_DISABLE_TBB=1 ROCKSDB_DISABLE_JEMALLOC=1 ROCKSDB_DISABLE_NUMA=1 \
		ROCKSDB_DISABLE_MEMKIND=1 ROCKSDB_USE_IO_URING=0 \
		make -s -C "${source}" -j "${jobs}" DISABLE_WARNING_AS_ERROR=1 static_lib >"${objects}/log" 2>&1 ||
		{ tail -n 40 "${objects}/log" >&2; exit 1; }
	strip -S "${source}/librocksdb.a"
	mv "${source}/include" "${source}/librocksdb.a" "${objects}/library/"
	source="${rocksdb}"
	keep "${objects}/library"
fi

# The replay is the same code as in the C driver.
for file in main plan system; do
	"${cc}" -std=gnu11 -pthread -O2 -g -Wall -Wextra -Werror -c "../c/src/${file}.c" -o "${objects}/${file}.o" &
done
"${cxx}" -std=c++20 -pthread -O2 -g -Wall -Wextra -Werror -I ../c/src -isystem "${rocksdb}/include" -c src/rocksdb.cc -o "${objects}/engine.o" &
wait
"${cxx}" -pthread "${objects}"/*.o "${rocksdb}/librocksdb.a" -ldl -o "${output}"
