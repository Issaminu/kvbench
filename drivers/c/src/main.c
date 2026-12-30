// The KVBench driver for engines with a C API.
//
// It replays a plan file on one engine and writes raw measurements. docs/driver-protocol.md defines the protocol.
#include <errno.h>
#include <inttypes.h>
#include <pthread.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include "engine.h"
#include "system.h"

static const struct engine *engine;
static const char *data_dir;
static struct settings settings;
static database *db;

static _Noreturn void fail(const char *format, ...) {
	va_list arguments;
	va_start(arguments, format);
	vfprintf(stderr, format, arguments);
	va_end(arguments);
	fputc('\n', stderr);
	exit(1);
}

static void check(int code, const char *work) {
	if (code != 0) fail("%s: %s", work, engine->error(code));
}

static void *allocate(size_t count, size_t size) {
	void *memory = calloc(count ? count : 1, size);
	if (!memory) fail("out of memory");
	return memory;
}

static void *grow(void *memory, size_t *capacity, size_t needed, size_t size) {
	if (needed <= *capacity) return memory;
	*capacity = needed > *capacity * 2 ? needed : *capacity * 2;
	memory = realloc(memory, *capacity * size);
	if (!memory) fail("out of memory");
	return memory;
}

static void values_add_slot(struct values *values, size_t length, bool found) {
	values->slots = grow(values->slots, &values->slot_capacity, values->count + 1, sizeof *values->slots);
	values->slots[values->count++] = (struct value_slot){values->size, length, found};
}

void values_add(struct values *values, const void *data, size_t length) {
	values_add_slot(values, length, true);
	// One more byte keeps the pointer valid for an empty value.
	values->data = grow(values->data, &values->capacity, values->size + length + 1, 1);
	if (length > 0) memcpy(values->data + values->size, data, length);
	values->size += length;
}

void values_add_missing(struct values *values) { values_add_slot(values, 0, false); }

// digest is the function that docs/driver-protocol.md defines.
static inline uint64_t digest(struct bytes key, struct bytes value, bool found) {
	const uint64_t prime = 1099511628211u;
	uint64_t digest = key.size * prime;
	if (key.size > 0) {
		digest = (digest ^ key.data[0]) * prime;
		digest = (digest ^ key.data[key.size - 1]) * prime;
	}
	if (!found) return digest;
	digest = (digest ^ (value.size + 1)) * prime;
	if (value.size > 0) {
		digest = (digest ^ value.data[0]) * prime;
		digest = (digest ^ value.data[value.size - 1]) * prime;
	}
	return digest;
}

// target is the prepared collection of one call.
struct target {
	uint32_t handle;
	char *name; // NULL for a call without a path.
};

// client makes a part of the calls of a run step in one thread.
struct client {
	const struct op *ops;
	const struct target *targets; // NULL if no call has a path.
	int64_t *latencies;           // NULL if the step does not measure each call.
	uint32_t count;
	session *session;
	struct values values;
	uint64_t entries, checksum;
	int error;
	struct start *start;
};

static int count_entry(void *context, struct bytes key, struct bytes value) {
	struct client *client = context;
	client->entries++;
	client->checksum += digest(key, value, true);
	return 0;
}

static void count_values(struct client *client, const struct item *keys) {
	const struct values *values = &client->values;
	for (size_t i = 0; i < values->count; i++) {
		const struct value_slot *slot = &values->slots[i];
		client->entries += slot->found;
		client->checksum += digest(item_key(&keys[i]), (struct bytes){values->data + slot->offset, slot->length}, slot->found);
	}
}

// call makes one database call and adds the entries that it returns to the client.
static inline int call(struct client *client, const struct op *op, const struct target *target) {
	session *session = client->session;
	const struct item *reads = &plan.items[op->first_item + op->path_items];
	const struct item *writes = reads + op->read_items;
	int code;
	switch (op->kind) {
	case OP_GET:
	case OP_GET_BATCH:
	case OP_COLLECTION_GET:
		client->values.size = client->values.count = 0;
		code = engine->get(session, target ? target->handle : MAIN_COLLECTION, reads, op->read_items, &client->values);
		if (code == 0) count_values(client, reads);
		return code;
	case OP_PUT:
	case OP_PUT_BATCH:
	case OP_COLLECTION_PUT_BATCH:
		return engine->put(session, target ? target->handle : MAIN_COLLECTION, writes, op->write_items);
	case OP_DELETE:
	case OP_DELETE_BATCH:
		return engine->remove(session, reads, op->read_items);
	case OP_TRANSACTION:
		client->values.size = client->values.count = 0;
		code = engine->transaction(session, reads, op->read_items, writes, op->write_items, &client->values);
		if (code == 0) count_values(client, reads);
		return code;
	case OP_SCAN_PREFIX:
	case OP_SCAN_RANGE: {
		struct scan scan = {item_key(reads), item_value(reads), op->kind == OP_SCAN_PREFIX, op->flags & OP_REVERSE, op->limit, count_entry, client};
		return engine->scan(session, &scan);
	}
	case OP_SYNC:
		return engine->sync(db);
	case OP_COLLECTION_CREATE:
	case OP_BUCKET_CREATE:
		return engine->create_collection(session, target->name, writes, op->write_items);
	case OP_BUCKET_DELETE:
		return engine->delete_collection(session, target->name);
	case OP_BUCKET_EXISTS: {
		bool exists = false;
		code = engine->collection_exists(session, target->name, &exists);
		client->entries += exists;
		return code;
	}
	default:
		fail("unknown operation kind %u", op->kind);
	}
}

static void run_client(struct client *client) {
	for (uint32_t i = 0; i < client->count && client->error == 0; i++) {
		int64_t start = client->latencies ? clock_nanoseconds() : 0;
		client->error = call(client, &client->ops[i], client->targets ? &client->targets[i] : NULL);
		if (client->latencies) client->latencies[i] = clock_nanoseconds() - start;
	}
}

// start lets all threads begin at the same moment, and tells when the last thread is complete.
struct start {
	pthread_mutex_t lock;
	pthread_cond_t changed;
	uint32_t ready, done;
	bool started, measured;
};

static void wait_until(struct start *start, const uint32_t *count, uint32_t target) {
	while (*count < target) pthread_cond_wait(&start->changed, &start->lock);
}

static void *client_thread(void *context) {
	struct client *client = context;
	struct start *start = client->start;
	// A read transaction of LMDB belongs to its thread, so the thread opens and closes its own session.
	int code = engine->open_session(db, &client->session);
	pthread_mutex_lock(&start->lock);
	start->ready++;
	pthread_cond_broadcast(&start->changed);
	while (!start->started) pthread_cond_wait(&start->changed, &start->lock);
	pthread_mutex_unlock(&start->lock);
	client->error = code;
	run_client(client);
	pthread_mutex_lock(&start->lock);
	start->done++;
	pthread_cond_broadcast(&start->changed);
	while (!start->measured) pthread_cond_wait(&start->changed, &start->lock);
	pthread_mutex_unlock(&start->lock);
	if (client->session) engine->close_session(client->session);
	return NULL;
}

// name_of joins the path of a collection. The databases of this driver have flat collections.
static char *name_of(const struct op *op) {
	size_t size = sizeof "collection";
	for (uint32_t i = 0; i < op->path_items; i++) size += 1 + plan.items[op->first_item + i].key_length;
	char *name = allocate(size, 1), *next = stpcpy(name, "collection");
	for (uint32_t i = 0; i < op->path_items; i++) {
		struct bytes part = item_key(&plan.items[op->first_item + i]);
		*next++ = '/';
		memcpy(next, part.data, part.size);
		next += part.size;
	}
	return name;
}

// prepare_targets finds the collections before the timer starts. A program keeps such handles too.
static struct target *prepare_targets(const struct op *ops, uint32_t count) {
	bool paths = false;
	for (uint32_t i = 0; i < count; i++) paths = paths || ops[i].path_items > 0;
	if (!paths) return NULL;
	struct target *targets = allocate(count, sizeof *targets);
	for (uint32_t i = 0; i < count; i++) {
		targets[i].handle = MAIN_COLLECTION;
		if (ops[i].path_items == 0) continue;
		targets[i].name = name_of(&ops[i]);
		if (ops[i].kind == OP_COLLECTION_GET || ops[i].kind == OP_COLLECTION_PUT_BATCH)
			check(engine->collection(db, targets[i].name, &targets[i].handle), "open a collection");
	}
	return targets;
}

// snapshot holds the counters and sizes at one moment.
struct snapshot {
	struct process_io io;
	bool has_io, has_sizes;
	struct sizes sizes;
};

static struct snapshot take_snapshot(void) {
	struct snapshot snapshot = {0};
	snapshot.has_io = process_io_read(&snapshot.io);
	if (!db) return snapshot;
	snapshot.has_sizes = true;
	check(engine->sizes(data_dir, &snapshot.sizes), "read the file sizes");
	return snapshot;
}

static void print_snapshot(FILE *file, const char *name, const struct snapshot *snapshot) {
	fprintf(file, ", \"%s\": {\"counters\": {", name);
	if (snapshot->has_io)
		fprintf(file, "\"write-calls\": %" PRIu64 ", \"storage-written-B\": %" PRIu64, snapshot->io.write_calls, snapshot->io.storage_written_bytes);
	fprintf(file, "}, \"gauges\": {");
	if (snapshot->has_sizes)
		fprintf(file, "\"primary-B\": %" PRIu64 ", \"log-B\": %" PRIu64 ", \"os-allocated-B\": %" PRIu64, snapshot->sizes.primary, snapshot->sizes.log,
		        snapshot->sizes.allocated);
	fprintf(file, "}}");
}

struct result {
	uint64_t step;
	int64_t nanoseconds;
	struct snapshot before, after;
	bool timed;
};

static struct result *results;
static size_t result_count;
static uint64_t peak_memory;

static void begin_measurement(struct result *result) { result->before = take_snapshot(); }

static void end_measurement(struct result *result, int64_t start) {
	result->nanoseconds = clock_nanoseconds() - start;
	result->timed = true;
	// Read the peak before the checks, because they read the complete database.
	peak_memory = peak_memory_bytes();
	result->after = take_snapshot();
	result_count++;
}

static void run_step(const struct step *step, struct result *result, const char *latency_path) {
	const struct op *ops = &plan.ops[step->first];
	struct target *targets = prepare_targets(ops, step->count);
	int64_t *latencies = step->flags & STEP_LATENCY ? allocate(step->count, sizeof *latencies) : NULL;
	// The first write to each page is slow, so do it before the timer starts.
	if (latencies) memset(latencies, 1, step->count * sizeof *latencies);
	struct start start = {.lock = PTHREAD_MUTEX_INITIALIZER, .changed = PTHREAD_COND_INITIALIZER};
	struct client *clients = allocate(step->clients, sizeof *clients);
	for (uint64_t i = 0; i < step->clients; i++) {
		uint32_t first = (uint32_t)(step->count * i / step->clients);
		clients[i] = (struct client){
			.ops = ops + first,
			.targets = targets ? targets + first : NULL,
			.latencies = latencies ? latencies + first : NULL,
			.count = (uint32_t)(step->count * (i + 1) / step->clients) - first,
			.start = &start,
		};
	}
	pthread_t *threads = NULL;
	if (step->clients == 1) {
		check(engine->open_session(db, &clients->session), "open a session");
	} else {
		threads = allocate(step->clients, sizeof *threads);
		for (uint32_t i = 0; i < step->clients; i++)
			if (pthread_create(&threads[i], NULL, client_thread, &clients[i]) != 0) fail("cannot create a thread");
		pthread_mutex_lock(&start.lock);
		wait_until(&start, &start.ready, step->clients);
		pthread_mutex_unlock(&start.lock);
	}

	bool timed = step->flags & STEP_TIMED;
	if (timed) begin_measurement(result);
	int64_t began = clock_nanoseconds();
	if (!threads) {
		run_client(clients);
	} else {
		pthread_mutex_lock(&start.lock);
		start.started = true;
		pthread_cond_broadcast(&start.changed);
		wait_until(&start, &start.done, step->clients);
		pthread_mutex_unlock(&start.lock);
	}
	if (timed) end_measurement(result, began);

	if (!threads) {
		engine->close_session(clients->session);
	} else {
		pthread_mutex_lock(&start.lock);
		start.measured = true;
		pthread_cond_broadcast(&start.changed);
		pthread_mutex_unlock(&start.lock);
		for (uint32_t i = 0; i < step->clients; i++) pthread_join(threads[i], NULL);
	}
	uint64_t entries = 0, checksum = 0;
	for (uint32_t i = 0; i < step->clients; i++) {
		check(clients[i].error, "make a call");
		entries += clients[i].entries;
		checksum += clients[i].checksum;
		free(clients[i].values.data);
		free(clients[i].values.slots);
	}
	if (entries != step->entries) fail("the calls returned %" PRIu64 " entries, want %" PRIu64, entries, step->entries);
	if (step->flags & STEP_CHECKSUM && checksum != step->checksum)
		fail("the checksum of the returned entries is %#" PRIx64 ", want %#" PRIx64, checksum, step->checksum);
	if (latencies) {
		FILE *file = fopen(latency_path, "wb");
		if (!file || fwrite(latencies, sizeof *latencies, step->count, file) != step->count || fclose(file) != 0)
			fail("%s: %s", latency_path, strerror(errno));
	}
	for (uint32_t i = 0; targets && i < step->count; i++) free(targets[i].name);
	free(targets);
	free(latencies);
	free(clients);
	free(threads);
}

struct verification {
	const struct item *next, *last;
};

static int verify_entry(void *context, struct bytes key, struct bytes value) {
	struct verification *v = context;
	if (v->next == v->last) fail("the database has more entries than expected");
	struct bytes want_key = item_key(v->next), want_value = item_value(v->next);
	if (key.size != want_key.size || memcmp(key.data, want_key.data, key.size) != 0) fail("the database has a wrong key");
	if (value.size != want_value.size || (value.size > 0 && memcmp(value.data, want_value.data, value.size) != 0)) fail("the database has a wrong value");
	v->next++;
	return 0;
}

// verify compares every stored entry with the expected content, in key order.
static void verify(const struct step *step) {
	struct verification v = {plan.items + step->first, plan.items + step->first + step->count};
	struct scan scan = {.visit = verify_entry, .context = &v};
	session *session;
	check(engine->open_session(db, &session), "open a session");
	check(engine->scan(session, &scan), "read the complete database");
	engine->close_session(session);
	if (v.next != v.last) fail("the database has %td entries fewer than expected", v.last - v.next);
}

static void close_database(void) {
	if (!db) return;
	database *closing = db;
	db = NULL;
	check(engine->close(closing), "close the database");
}

static void replay(const char *latency_path) {
	results = allocate(plan.step_count, sizeof *results);
	for (uint64_t number = 0; number < plan.step_count; number++) {
		const struct step *step = &plan.steps[number];
		struct result *result = &results[result_count];
		result->step = number;
		bool timed = step->flags & STEP_TIMED;
		if (step->kind == STEP_OPEN || step->kind == STEP_CLOSE) {
			if (timed) begin_measurement(result);
			int64_t start = clock_nanoseconds();
			if (step->kind == STEP_OPEN) check(engine->open(data_dir, step->mode, step->clients, &settings, &db), "open the database");
			else close_database();
			if (timed) end_measurement(result, start);
		} else if (step->kind == STEP_RUN) {
			run_step(step, result, latency_path);
		} else if (step->kind == STEP_VERIFY) {
			verify(step);
		} else if (step->kind == STEP_SNAPSHOT) {
			result->after = take_snapshot();
			result_count++;
		} else if (step->kind == STEP_CRASH) {
			kill(getpid(), SIGKILL);
			pause();
		} else {
			fail("unknown step kind %u", step->kind);
		}
	}
	close_database();
}

static void write_results(const char *path) {
	FILE *file = fopen(path, "w");
	if (!file) fail("%s: %s", path, strerror(errno));
	fprintf(file, "{\"peak_memory_bytes\": %" PRIu64 ", \"steps\": [", peak_memory);
	for (size_t i = 0; i < result_count; i++) {
		fprintf(file, "%s{\"step\": %" PRIu64 ", \"nanoseconds\": %" PRId64, i ? ", " : "", results[i].step, results[i].nanoseconds);
		if (results[i].timed) print_snapshot(file, "before", &results[i].before);
		print_snapshot(file, "after", &results[i].after);
		fprintf(file, "}");
	}
	fprintf(file, "]}\n");
	if (fclose(file) != 0) fail("%s: %s", path, strerror(errno));
}

static void describe(void) {
	printf("{\"runtime\": \"%s\", \"profiles\": false, \"engines\": [", __VERSION__);
	for (size_t i = 0; i < engine_count; i++) {
		const struct engine *e = engines[i];
		const struct {
			const char *names;
			bool supported;
		} operations[] = {
			{"\"get\", \"get-batch\"", e->get},
			{"\"put\", \"put-batch\"", e->put},
			{"\"delete\", \"delete-batch\"", e->remove},
			{"\"transaction\"", e->transaction},
			{"\"scan-prefix\", \"scan-range\"", e->scan},
			{"\"sync\"", e->sync},
			{"\"collection-create\", \"collection-put-batch\", \"collection-get\"", e->create_collection && e->collection},
			{"\"bucket-create\", \"bucket-delete\", \"bucket-exists\"", e->create_collection && e->delete_collection && e->collection_exists},
		};
		printf("%s{\"name\": \"%s\", \"version\": \"%s\", \"max_key_bytes\": %zu, \"operations\": [", i ? ", " : "", e->name, e->version(), e->max_key_bytes);
		const char *separator = "";
		for (size_t j = 0; j < sizeof operations / sizeof *operations; j++) {
			if (!operations[j].supported) continue;
			printf("%s%s", separator, operations[j].names);
			separator = ", ";
		}
		printf("]}");
	}
	printf("]}\n");
}

static uint64_t parse_size(const char *text) {
	char *end;
	uint64_t size = strtoull(text, &end, 10);
	if (*end != '\0' || size == 0) fail("%s is not a size", text);
	return size;
}

int main(int argc, char **argv) {
	if (argc == 2 && strcmp(argv[1], "--describe") == 0) {
		describe();
		return 0;
	}
	const char *engine_name = NULL, *plan_path = NULL, *result_path = NULL, *latency_path = NULL;
	const char *page_bytes = NULL, *cache_bytes = NULL, *log_bytes = NULL;
	const struct {
		const char *name;
		const char **value;
	} options[] = {{"--engine", &engine_name}, {"--plan", &plan_path}, {"--data", &data_dir}, {"--result", &result_path}, {"--latencies", &latency_path}, {"--page-bytes", &page_bytes}, {"--cache-bytes", &cache_bytes}, {"--log-bytes", &log_bytes}};
	const size_t option_count = sizeof options / sizeof *options;
	for (int i = 1; i < argc; i += 2) {
		size_t option = 0;
		while (option < option_count && strcmp(argv[i], options[option].name) != 0) option++;
		if (option == option_count || i + 1 == argc) fail("unknown option or missing value: %s", argv[i]);
		*options[option].value = argv[i + 1];
	}
	for (size_t i = 0; i < option_count; i++)
		if (!*options[i].value) fail("%s is required", options[i].name);
	for (size_t i = 0; i < engine_count; i++)
		if (strcmp(engines[i]->name, engine_name) == 0) engine = engines[i];
	if (!engine) fail("unknown engine %s", engine_name);
	settings = (struct settings){parse_size(page_bytes), parse_size(cache_bytes), parse_size(log_bytes)};
	if (plan_read(plan_path) != 0) return 1;
	replay(latency_path);
	write_results(result_path);
	return 0;
}
