#include "system.h"

#include <errno.h>
#include <inttypes.h>
#include <stdio.h>
#include <sys/stat.h>
#include <time.h>

int64_t clock_nanoseconds(void) {
	struct timespec now;
	clock_gettime(CLOCK_MONOTONIC, &now);
	return (int64_t)now.tv_sec * 1000000000 + now.tv_nsec;
}

// read_field finds "name: number" in a file of /proc.
static bool read_field(const char *path, const char *format, uint64_t *value) {
	FILE *file = fopen(path, "r");
	if (!file) return false;
	char line[256];
	bool found = false;
	while (!found && fgets(line, sizeof line, file)) found = sscanf(line, format, value) == 1;
	fclose(file);
	return found;
}

bool process_io_read(struct process_io *io) {
	return read_field("/proc/self/io", "syscw: %" SCNu64, &io->write_calls) &&
	       read_field("/proc/self/io", "write_bytes: %" SCNu64, &io->storage_written_bytes);
}

uint64_t peak_memory_bytes(void) {
	uint64_t kibibytes = 0;
	return read_field("/proc/self/status", "VmHWM: %" SCNu64, &kibibytes) ? kibibytes * 1024 : 0;
}

int file_sizes(const char *dir, const char *name, uint64_t *bytes, uint64_t *allocated) {
	char path[4096];
	if ((size_t)snprintf(path, sizeof path, "%s/%s", dir, name) >= sizeof path) return ENAMETOOLONG;
	struct stat info;
	if (stat(path, &info) != 0) return errno == ENOENT ? 0 : errno;
	*bytes += (uint64_t)info.st_size;
	*allocated += (uint64_t)info.st_blocks * 512;
	return 0;
}
