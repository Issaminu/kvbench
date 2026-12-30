// The interface between the driver and one database.
#ifndef KVBENCH_ENGINE_H
#define KVBENCH_ENGINE_H

#include <stdbool.h>

#include "plan.h"

// The C++ driver uses this interface too.
#ifdef __cplusplus
extern "C" {
#endif

// values holds the values that one call returned. The memory belongs to the client and not to the database.
// The next call uses the same memory again.
struct values {
	uint8_t *data;
	size_t size, capacity;
	struct value_slot {
		size_t offset, length;
		bool found;
	} *slots;
	size_t count, slot_capacity;
};

void values_add(struct values *values, const void *data, size_t length);
void values_add_missing(struct values *values);

// A visitor gets borrowed memory. A result other than 0 stops the scan, and the scan returns it.
typedef int visitor(void *context, struct bytes key, struct bytes value);

struct scan {
	struct bytes start; // The first key, or the prefix.
	struct bytes end;   // The end key. A NULL pointer is no end key.
	bool prefix, reverse;
	uint32_t limit; // 0 is no limit.
	visitor *visit;
	void *context;
};

// settings holds the limits that every engine must use.
struct settings {
	uint64_t page_bytes;
	uint64_t cache_bytes; // Limit of a cache that the engine manages itself.
	uint64_t log_bytes;   // Amount of new data that starts a move from the log to the main data structure.
};

// sizes holds the sizes of the database files.
struct sizes {
	uint64_t primary, log, allocated;
};

typedef struct database database;
typedef struct session session;

// Each function returns 0, or an error code for the error function.
// A NULL function is an operation that the engine does not support.
struct engine {
	const char *name;
	const char *(*version)(void);
	size_t max_key_bytes;
	const char *(*error)(int code);

	// clients is the largest number of open sessions.
	int (*open)(const char *dir, enum mode mode, uint32_t clients, const struct settings *, database **);
	int (*close)(database *);

	// A session belongs to one thread. The driver opens it before the timer starts.
	int (*open_session)(database *, session **);
	void (*close_session)(session *);

	// collection returns a handle for later calls. The driver calls it before the timer starts.
	int (*collection)(database *, const char *name, uint32_t *handle);

	int (*get)(session *, uint32_t collection, const struct item *keys, uint32_t count, struct values *);
	int (*put)(session *, uint32_t collection, const struct item *entries, uint32_t count);
	int (*remove)(session *, const struct item *keys, uint32_t count);
	int (*transaction)(session *, const struct item *keys, uint32_t key_count, const struct item *entries, uint32_t entry_count, struct values *);
	int (*scan)(session *, const struct scan *);
	int (*sync)(database *);
	int (*create_collection)(session *, const char *name, const struct item *entries, uint32_t count);
	int (*delete_collection)(session *, const char *name);
	int (*collection_exists)(session *, const char *name, bool *exists);

	int (*sizes)(const char *dir, struct sizes *);
};

// MAIN_COLLECTION is the handle of the collection that the operations without a path use.
#define MAIN_COLLECTION 0

// The engines of the driver, in the order of driver.json. engines.c defines them.
extern const struct engine *const engines[];
extern const size_t engine_count;

#ifdef __cplusplus
}
#endif

#endif
