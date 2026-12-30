#include "plan.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#define HEADER_SIZE 72

_Static_assert(sizeof(struct step) == 40 && sizeof(struct op) == 32 && sizeof(struct item) == 24, "the plan tables have no padding");
_Static_assert(__BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__, "plans need a little-endian processor");

struct plan plan;

// section returns one table of the file without a copy, or NULL if it is not in the file.
static const void *section(const uint8_t *file, uint64_t file_size, int number, uint64_t size, uint64_t *count) {
	uint64_t header[2];
	memcpy(header, file + 8 + number * 16, sizeof header);
	*count = header[1];
	if (header[0] > file_size || header[1] > (file_size - header[0]) / size || (size > 1 && header[0] % 8 != 0)) return NULL;
	return file + header[0];
}

int plan_read(const char *path) {
	int descriptor = open(path, O_RDONLY);
	struct stat info;
	if (descriptor < 0 || fstat(descriptor, &info) != 0) {
		fprintf(stderr, "%s: %s\n", path, strerror(errno));
		return -1;
	}
	uint64_t size = (uint64_t)info.st_size;
	const uint8_t *file = size < HEADER_SIZE ? MAP_FAILED : mmap(NULL, size, PROT_READ, MAP_PRIVATE, descriptor, 0);
	close(descriptor);
	if (file == MAP_FAILED || memcmp(file, "KVBPLAN\x01", 8) != 0) {
		fprintf(stderr, "%s is not a plan of this version\n", path);
		return -1;
	}
	plan.steps = section(file, size, 0, sizeof(struct step), &plan.step_count);
	plan.ops = section(file, size, 1, sizeof(struct op), &plan.op_count);
	plan.items = section(file, size, 2, sizeof(struct item), &plan.item_count);
	plan.blob = section(file, size, 3, 1, &plan.blob_size);
	if (!plan.steps || !plan.ops || !plan.items || !plan.blob) {
		fprintf(stderr, "a section of %s is outside the file\n", path);
		return -1;
	}
	// Load each page now, so that a timed step does not wait for the plan file.
	uint8_t sum = 0;
	for (uint64_t i = 0; i < size; i += 4096) sum ^= file[i];
	__asm__ volatile("" : : "r"(sum));
	return 0;
}
