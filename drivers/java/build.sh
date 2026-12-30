#!/bin/sh
# Build the Java driver with a pinned H2 MVStore: build.sh OUTPUT
# OUTPUT is a script that starts the JVM. The classes and the library are in OUTPUT.classes.
set -eu

output="$1"
cd "$(dirname "$0")"
cache="${KVBENCH_CACHE:-${HOME}/.cache/kvbench}/java"
mkdir -p "${cache}"
objects="$(mktemp -d "${cache}/build.XXXXXX")"
trap 'rm -r "${objects}" </dev/null' EXIT
. ../fetch.sh

# H2 MVStore 2.6.260
fetch_file h2-mvstore.jar https://repo1.maven.org/maven2/com/h2database/h2-mvstore/2.6.260/h2-mvstore-2.6.260.jar \
	37c260cd10f4fe5f6a6f6a996d3182a2a87fba5a28e3976319a7ab77c2cec0dd
library="${source}/h2-mvstore.jar"

# Prefer Java 25 to the default version of a Linux system.
java="$(dirname "$(command -v javac)")"
for jdk in /usr/lib/jvm/*-25-*/bin; do
	[ ! -x "${jdk}/javac" ] || java="${jdk}"
done
"${java}/javac" --release 21 -Xlint:all -Werror -cp "${library}" -d "${output}.classes" src/*.java
cp "${library}" "${output}.classes/"
cat >"${output}" <<END
#!/bin/sh
exec '${java}/java' -cp '${output}.classes:${output}.classes/h2-mvstore.jar' Main "\$@"
END
chmod +x "${output}"
