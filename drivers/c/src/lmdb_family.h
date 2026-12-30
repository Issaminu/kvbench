// The adapter for LMDB and for libmdbx, which is a fork of LMDB with almost the same API.
// One adapter gives both databases the same treatment. lmdb.c and libmdbx.c define the names and include this file.
//
//   LIB(name)            function or type of the library
//   FLAG(name)           constant of the library
//   VAL_DATA, VAL_SIZE   field names of a value
//   open_environment     opens the environment in one durability mode, and checks its page size
//   sync_environment     syncs all earlier commits

#include <stdlib.h>
#include <string.h>

typedef LIB(val) val;
typedef LIB(txn) txn;
typedef LIB(cursor) cursor;
typedef LIB(dbi) dbi;

#define MAXIMUM_COLLECTIONS 512
#define MAP_SIZE ((size_t)1 << 30)
#define MAIN_NAME "kvbench"

// The library allocates its handles in order, so a handle is not equal to MAIN_COLLECTION.
struct database {
	LIB(env) * env;
	dbi main;
};

// Each session keeps one read transaction. Reset and renew are cheaper than a new transaction for each read.
struct session {
	LIB(env) * env;
	dbi main;
	txn *read;
};

static int open_environment(const char *path, enum mode mode, const struct settings *settings, LIB(env) * *env);
static int sync_environment(LIB(env) * env);

static val to_val(struct bytes bytes) {
	val result;
	result.VAL_DATA = (void *)bytes.data;
	result.VAL_SIZE = bytes.size;
	return result;
}

static struct bytes to_bytes(val value) {
	return (struct bytes){value.VAL_DATA, value.VAL_SIZE};
}

static int engine_open(const char *dir, enum mode mode, uint32_t clients, const struct settings *settings, database **result) {
	(void)clients; // The default limit is 126 sessions.
	char path[4096];
	if ((size_t)snprintf(path, sizeof path, "%s/%s", dir, FILE_NAME) >= sizeof path) return ENAMETOOLONG;
	database *db = calloc(1, sizeof *db);
	if (!db) return ENOMEM;
	int code = open_environment(path, mode, settings, &db->env);
	if (code == 0) {
		txn *write;
		code = LIB(txn_begin)(db->env, NULL, 0, &write);
		if (code == 0) {
			code = LIB(dbi_open)(write, MAIN_NAME, FLAG(CREATE), &db->main);
			// A commit without a change writes nothing.
			if (code == 0) code = LIB(txn_commit)(write);
			else LIB(txn_abort)(write);
		}
	}
	if (code != 0) {
		if (db->env) LIB(env_close)(db->env);
		free(db);
		return code;
	}
	*result = db;
	return 0;
}

static int engine_close(database *db) {
	LIB(env_close)(db->env);
	free(db);
	return 0;
}

static int engine_open_session(database *db, session **result) {
	session *s = calloc(1, sizeof *s);
	if (!s) return ENOMEM;
	s->env = db->env;
	s->main = db->main;
	int code = LIB(txn_begin)(s->env, NULL, FLAG(RDONLY), &s->read);
	if (code != 0) {
		free(s);
		return code;
	}
	LIB(txn_reset)(s->read);
	*result = s;
	return 0;
}

static void engine_close_session(session *s) {
	LIB(txn_abort)(s->read);
	free(s);
}

static int engine_collection(database *db, const char *name, uint32_t *handle) {
	txn *read;
	int code = LIB(txn_begin)(db->env, NULL, FLAG(RDONLY), &read);
	if (code != 0) return code;
	dbi opened;
	code = LIB(dbi_open)(read, name, 0, &opened);
	if (code != 0) {
		LIB(txn_abort)(read);
		return code;
	}
	*handle = opened;
	// The commit keeps the handle open.
	return LIB(txn_commit)(read);
}

static int read_all(txn *t, dbi collection, const struct item *keys, uint32_t count, struct values *values) {
	for (uint32_t i = 0; i < count; i++) {
		val key = to_val(item_key(&keys[i])), value;
		int code = LIB(get)(t, collection, &key, &value);
		if (code == 0) values_add(values, value.VAL_DATA, value.VAL_SIZE);
		else if (code == FLAG(NOTFOUND)) values_add_missing(values);
		else return code;
	}
	return 0;
}

static int write_all(txn *t, dbi collection, const struct item *entries, uint32_t count) {
	if (count == 1) {
		val key = to_val(item_key(entries)), value = to_val(item_value(entries));
		return LIB(put)(t, collection, &key, &value, 0);
	}
	cursor *c;
	int code = LIB(cursor_open)(t, collection, &c);
	if (code != 0) return code;
	for (uint32_t i = 0; i < count && code == 0; i++) {
		val key = to_val(item_key(&entries[i])), value = to_val(item_value(&entries[i]));
		code = LIB(cursor_put)(c, &key, &value, 0);
	}
	LIB(cursor_close)(c);
	return code;
}

// finish commits a write transaction, or aborts it after an error.
static int finish(txn *write, int code) {
	if (code == 0) return LIB(txn_commit)(write);
	LIB(txn_abort)(write);
	return code;
}

static dbi handle_of(const session *s, uint32_t collection) {
	return collection == MAIN_COLLECTION ? s->main : (dbi)collection;
}

static int engine_get(session *s, uint32_t collection, const struct item *keys, uint32_t count, struct values *values) {
	int code = LIB(txn_renew)(s->read);
	if (code != 0) return code;
	code = read_all(s->read, handle_of(s, collection), keys, count, values);
	LIB(txn_reset)(s->read);
	return code;
}

static int engine_put(session *s, uint32_t collection, const struct item *entries, uint32_t count) {
	txn *write;
	int code = LIB(txn_begin)(s->env, NULL, 0, &write);
	if (code != 0) return code;
	return finish(write, write_all(write, handle_of(s, collection), entries, count));
}

static int engine_remove(session *s, const struct item *keys, uint32_t count) {
	txn *write;
	int code = LIB(txn_begin)(s->env, NULL, 0, &write);
	if (code != 0) return code;
	for (uint32_t i = 0; i < count && code == 0; i++) {
		val key = to_val(item_key(&keys[i]));
		code = LIB(del)(write, s->main, &key, NULL);
		if (code == FLAG(NOTFOUND)) code = 0;
	}
	return finish(write, code);
}

static int engine_transaction(session *s, const struct item *keys, uint32_t key_count, const struct item *entries, uint32_t entry_count, struct values *values) {
	txn *write;
	int code = LIB(txn_begin)(s->env, NULL, 0, &write);
	if (code != 0) return code;
	code = read_all(write, s->main, keys, key_count, values);
	if (code == 0) code = write_all(write, s->main, entries, entry_count);
	return finish(write, code);
}

static bool after_last(txn *t, dbi collection, const struct scan *scan, const val *key) {
	if (scan->prefix) return key->VAL_SIZE < scan->start.size || memcmp(key->VAL_DATA, scan->start.data, scan->start.size) != 0;
	struct bytes bound = scan->reverse ? scan->start : scan->end;
	if (!bound.data || (scan->reverse && bound.size == 0)) return false;
	val limit = to_val(bound);
	int order = LIB(cmp)(t, collection, key, &limit);
	return scan->reverse ? order < 0 : order >= 0;
}

static int scan_cursor(session *s, cursor *c, const struct scan *scan) {
	val key = to_val(scan->start), value;
	int first = scan->reverse ? FLAG(LAST) : scan->start.size > 0 ? FLAG(SET_RANGE) : FLAG(FIRST);
	int next = scan->reverse ? FLAG(PREV) : FLAG(NEXT);
	uint32_t visited = 0;
	int code = LIB(cursor_get)(c, &key, &value, first);
	while (code == 0 && !after_last(s->read, s->main, scan, &key)) {
		code = scan->visit(scan->context, to_bytes(key), to_bytes(value));
		if (code != 0 || ++visited == scan->limit) return code;
		code = LIB(cursor_get)(c, &key, &value, next);
	}
	return code == FLAG(NOTFOUND) ? 0 : code;
}

static int engine_scan(session *s, const struct scan *scan) {
	int code = LIB(txn_renew)(s->read);
	if (code != 0) return code;
	cursor *c;
	code = LIB(cursor_open)(s->read, s->main, &c);
	if (code == 0) {
		code = scan_cursor(s, c, scan);
		LIB(cursor_close)(c);
	}
	LIB(txn_reset)(s->read);
	return code;
}

static int engine_sizes(const char *dir, struct sizes *sizes) {
	int code = file_sizes(dir, FILE_NAME, &sizes->primary, &sizes->allocated);
	return code != 0 ? code : file_sizes(dir, LOCK_FILE_NAME, &sizes->primary, &sizes->allocated);
}

static int engine_sync(database *db) { return sync_environment(db->env); }

static int engine_create_collection(session *s, const char *name, const struct item *entries, uint32_t count) {
	txn *write;
	int code = LIB(txn_begin)(s->env, NULL, 0, &write);
	if (code != 0) return code;
	dbi created;
	code = LIB(dbi_open)(write, name, FLAG(CREATE), &created);
	if (code == 0 && count > 0) code = write_all(write, created, entries, count);
	return finish(write, code);
}

static int engine_delete_collection(session *s, const char *name) {
	txn *write;
	int code = LIB(txn_begin)(s->env, NULL, 0, &write);
	if (code != 0) return code;
	dbi opened;
	code = LIB(dbi_open)(write, name, 0, &opened);
	if (code == 0) code = LIB(drop)(write, opened, 1);
	return finish(write, code);
}

static int engine_collection_exists(session *s, const char *name, bool *exists) {
	txn *write;
	int code = LIB(txn_begin)(s->env, NULL, 0, &write);
	if (code != 0) return code;
	dbi opened;
	code = LIB(dbi_open)(write, name, 0, &opened);
	LIB(txn_abort)(write);
	*exists = code == 0;
	return code == FLAG(NOTFOUND) ? 0 : code;
}

#define ENGINE_FUNCTIONS \
	.open = engine_open, .close = engine_close, .open_session = engine_open_session, .close_session = engine_close_session, \
	.collection = engine_collection, .get = engine_get, .put = engine_put, .remove = engine_remove, .transaction = engine_transaction, \
	.scan = engine_scan, .sync = engine_sync, .sizes = engine_sizes, .create_collection = engine_create_collection, \
	.delete_collection = engine_delete_collection, .collection_exists = engine_collection_exists
