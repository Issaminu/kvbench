#!/bin/sh
# Build the C driver with pinned database sources: build.sh OUTPUT
# KVBENCH_CACHE keeps the sources. KVBENCH_CFLAGS adds compiler flags, for example for a sanitizer.
set -eu

output="$1"
cd "$(dirname "$0")"
cache="${KVBENCH_CACHE:-${HOME}/.cache/kvbench}/c"
cc="${CC:-cc}"
mkdir -p "${cache}"
objects="$(mktemp -d "${cache}/build.XXXXXX")"
trap 'rm -r "${objects}" </dev/null' EXIT

. ../fetch.sh

# LMDB 1.0.2
fetch_commit lmdb https://github.com/LMDB/lmdb.git c279e0477c713076893e8c2b1a6337e421c15867
lmdb="${source}/libraries/liblmdb"
# libmdbx 0.14.4
fetch_commit libmdbx https://github.com/erthink/libmdbx.git a032e40c1c06eaf695a163cfc32d4a01ffb8b26c
libmdbx="${source}"
# SQLite 3.55.0
fetch_file sqlite.tar.gz https://sqlite.org/2026/sqlite-autoconf-3550000.tar.gz 1d9c4569215c99f8e8e1c4a8aa405a89105de45bb1ce010a6bfba9dfa74049e8
tar -xzf "${source}/sqlite.tar.gz" -C "${objects}"
sqlite="${objects}/sqlite-autoconf-3550000"

# The databases use the optimization flags of their own makefiles.
"${cc}" -std=gnu11 -pthread -O2 -g -w -c "${lmdb}/mdb.c" -o "${objects}/mdb.o" &
"${cc}" -std=gnu11 -pthread -O2 -g -w -c "${lmdb}/midl.c" -o "${objects}/midl.o" &
"${cc}" -std=gnu11 -pthread -O2 -g -w -ffunction-sections -fPIC -fvisibility=hidden -DNDEBUG=1 \
	-DMDBX_BUILD_FLAGS='"-O2"' -c "${libmdbx}/mdbx.c" -o "${objects}/mdbx.o" &
# These options are in the recommended list of SQLite. Without HAVE_FDATASYNC, it uses the slower fsync on Linux.
fdatasync=""
[ "$(uname)" != Linux ] || fdatasync="-DHAVE_FDATASYNC=1"
# shellcheck disable=SC2086
"${cc}" -std=gnu11 -pthread -O2 -g -w -DSQLITE_DQS=0 -DSQLITE_THREADSAFE=2 -DSQLITE_DEFAULT_MEMSTATUS=0 -DSQLITE_LIKE_DOESNT_MATCH_BLOBS \
	-DSQLITE_OMIT_DEPRECATED -DSQLITE_OMIT_SHARED_CACHE -DSQLITE_USE_ALLOCA ${fdatasync} -c "${sqlite}/sqlite3.c" -o "${objects}/sqlite3.o" &
for file in src/*.c; do
	# shellcheck disable=SC2086 # KVBENCH_CFLAGS can have more than one flag.
	"${cc}" -std=gnu11 -pthread -O2 -g -Wall -Wextra -Werror ${KVBENCH_CFLAGS:-} -isystem "${lmdb}" -isystem "${libmdbx}" -isystem "${sqlite}" \
		-c "${file}" -o "${objects}/driver-$(basename "${file}" .c).o" &
done
wait
# shellcheck disable=SC2086
"${cc}" -pthread ${KVBENCH_CFLAGS:-} "${objects}"/*.o -lm -o "${output}"
