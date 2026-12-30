// Measurements of the process and of its files.
#ifndef KVBENCH_SYSTEM_H
#define KVBENCH_SYSTEM_H

#include <stdbool.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

struct process_io {
	uint64_t write_calls, storage_written_bytes;
};

int64_t clock_nanoseconds(void);

// The next two functions work only on Linux.
bool process_io_read(struct process_io *);
uint64_t peak_memory_bytes(void); // 0 if it is not known.

// file_sizes adds the sizes of one file. A file that does not exist has the size 0.
int file_sizes(const char *dir, const char *name, uint64_t *bytes, uint64_t *allocated);

#ifdef __cplusplus
}
#endif

#endif
