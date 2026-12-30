// The plan format of docs/driver-protocol.md.
#ifndef KVBENCH_PLAN_H
#define KVBENCH_PLAN_H

#include <stddef.h>
#include <stdint.h>

#define NO_VALUE UINT32_MAX

enum step_kind { STEP_OPEN = 1, STEP_CLOSE, STEP_RUN, STEP_VERIFY, STEP_SNAPSHOT, STEP_CRASH };
enum step_flag { STEP_TIMED = 1, STEP_LATENCY = 2, STEP_CHECKSUM = 4 };
enum mode { MODE_DURABLE = 1, MODE_NO_COMMIT_SYNC };
enum op_flag { OP_REVERSE = 1 };

enum op_kind {
	OP_GET = 1,
	OP_PUT,
	OP_DELETE,
	OP_GET_BATCH,
	OP_PUT_BATCH,
	OP_DELETE_BATCH,
	OP_TRANSACTION,
	OP_SCAN_PREFIX,
	OP_SCAN_RANGE,
	OP_SYNC,
	OP_COLLECTION_CREATE,
	OP_COLLECTION_PUT_BATCH,
	OP_COLLECTION_GET,
	OP_BUCKET_CREATE,
	OP_BUCKET_DELETE,
	OP_BUCKET_EXISTS,
};

struct step {
	uint32_t kind, mode, clients, flags, first, count;
	uint64_t entries, checksum;
};

struct op {
	uint32_t kind, first_item, path_items, read_items, write_items, limit, flags, reserved;
};

struct item {
	uint64_t key_offset, value_offset;
	uint32_t key_length, value_length;
};

struct plan {
	const struct step *steps;
	const struct op *ops;
	const struct item *items;
	const uint8_t *blob;
	uint64_t step_count, op_count, item_count, blob_size;
};

struct bytes {
	const uint8_t *data;
	size_t size;
};

#ifdef __cplusplus
extern "C" {
#endif

// The process replays one plan.
extern struct plan plan;

// plan_read maps the plan file. It prints an error and returns -1 if the file is not valid.
int plan_read(const char *path);

#ifdef __cplusplus
}
#endif

static inline struct bytes item_key(const struct item *item) {
	return (struct bytes){plan.blob + item->key_offset, item->key_length};
}

// item_value returns a NULL pointer for an item without a value.
static inline struct bytes item_value(const struct item *item) {
	if (item->value_length == NO_VALUE) return (struct bytes){NULL, 0};
	return (struct bytes){plan.blob + item->value_offset, item->value_length};
}

#endif
