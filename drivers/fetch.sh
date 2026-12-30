# Functions for the build scripts of the drivers. The caller sets cache and objects.
# shellcheck shell=sh disable=SC2154

# fetch_commit NAME URL COMMIT sets source to a directory with the files of one commit. Git checks the content.
fetch_commit() {
	source="${cache}/$1-$3"
	[ ! -d "${source}" ] || return 0
	git init -q "${objects}/$1"
	git -C "${objects}/$1" fetch -q --depth 1 "$2" "$3"
	git -C "${objects}/$1" -c advice.detachedHead=false checkout -q FETCH_HEAD
	keep "${objects}/$1"
}

# fetch_file NAME URL SHA256 sets source to a directory with one file that has this name.
fetch_file() {
	source="${cache}/$1-$3"
	[ ! -d "${source}" ] || return 0
	mkdir "${objects}/$1.new"
	curl -fsSL -o "${objects}/$1.new/$1" "$2"
	echo "$3  ${objects}/$1.new/$1" | { sha256sum -c - 2>/dev/null || shasum -a 256 -c -; } >/dev/null
	keep "${objects}/$1.new"
}

# keep moves a directory to its place in the cache. Another build can finish first, and its files are the same.
keep() {
	mv "$1" "${source}" 2>/dev/null || [ -d "${source}" ]
}
