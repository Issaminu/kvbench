// SQLite as a key/value store: each collection is one table with a BLOB primary key and a BLOB value.
#include <pthread.h>
#include <sqlite3.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "engine.h"
#include "system.h"

#define FILE_NAME "sqlite.db"
#define MAIN_NAME "kvbench"
#define MAXIMUM_COLLECTIONS 512

struct database {
	sqlite3 *connection;
	char path[4096];
	struct settings settings;
	enum mode mode;
	uint32_t clients;
	// SQLite permits one writer. This lock is faster and more fair than the retry loop of its busy handler.
	pthread_mutex_t writer;
	char *names[MAXIMUM_COLLECTIONS]; // The index is the handle of the collection.
	uint32_t name_count;
};

// Each session has its own connection, with prepared statements.
struct session {
	database *db;
	sqlite3 *connection;
	sqlite3_stmt *begin_read, *begin_write, *commit, *rollback, *exists;
	sqlite3_stmt *remove, *scan_from, *scan_range, *scan_reverse;
	sqlite3_stmt *get[MAXIMUM_COLLECTIONS], *put[MAXIMUM_COLLECTIONS];
};

static int engine_close(database *db);
static void engine_close_session(session *s);

// finish_step runs a statement that returns no rows.
static int finish_step(sqlite3_stmt *statement) {
	sqlite3_step(statement);
	return sqlite3_reset(statement);
}

static int execute(sqlite3 *connection, const char *format, const char *name) {
	char *sql = sqlite3_mprintf(format, name);
	if (!sql) return SQLITE_NOMEM;
	int code = sqlite3_exec(connection, sql, NULL, NULL, NULL);
	sqlite3_free(sql);
	return code;
}

static int prepare(sqlite3 *connection, sqlite3_stmt **statement, const char *format, const char *name) {
	char *sql = sqlite3_mprintf(format, name);
	if (!sql) return SQLITE_NOMEM;
	int code = sqlite3_prepare_v3(connection, sql, -1, SQLITE_PREPARE_PERSISTENT, statement, NULL);
	sqlite3_free(sql);
	return code;
}

static int bind(sqlite3_stmt *statement, int index, struct bytes bytes) {
	return sqlite3_bind_blob64(statement, index, bytes.data, bytes.size, SQLITE_STATIC);
}

static int connect(const database *db, uint64_t cache_bytes, sqlite3 **connection) {
	int code = sqlite3_open_v2(db->path, connection, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE, NULL);
	if (code != SQLITE_OK) return code;
	// A checkpoint of another connection can hold a lock for a short time.
	sqlite3_busy_timeout(*connection, 60000);
	char sql[512];
	snprintf(sql, sizeof sql,
	         "PRAGMA page_size=%llu; PRAGMA journal_mode=WAL; PRAGMA synchronous=%s; PRAGMA cache_size=-%llu; PRAGMA wal_autocheckpoint=%llu;"
	         "PRAGMA fullfsync=1; PRAGMA checkpoint_fullfsync=1;", // The sync of macOS that reaches the storage.
	         (unsigned long long)db->settings.page_bytes, db->mode == MODE_DURABLE ? "FULL" : "OFF", (unsigned long long)cache_bytes / 1024,
	         (unsigned long long)(db->settings.log_bytes / db->settings.page_bytes));
	return sqlite3_exec(*connection, sql, NULL, NULL, NULL);
}

static int create_table(sqlite3 *connection, const char *name) {
	return execute(connection, "CREATE TABLE IF NOT EXISTS \"%w\"(key BLOB PRIMARY KEY, value BLOB) WITHOUT ROWID", name);
}

static int check_page_size(const database *db) {
	sqlite3_stmt *statement;
	int code = prepare(db->connection, &statement, "PRAGMA page_size", NULL);
	if (code != SQLITE_OK) return code;
	sqlite3_step(statement);
	bool same = (uint64_t)sqlite3_column_int64(statement, 0) == db->settings.page_bytes;
	code = sqlite3_finalize(statement);
	return code == SQLITE_OK && !same ? SQLITE_MISMATCH : code;
}

static int engine_open(const char *dir, enum mode mode, uint32_t clients, const struct settings *settings, database **result) {
	database *db = calloc(1, sizeof *db);
	if (!db) return SQLITE_NOMEM;
	db->settings = *settings;
	db->mode = mode;
	db->clients = clients;
	pthread_mutex_init(&db->writer, NULL);
	snprintf(db->path, sizeof db->path, "%s/%s", dir, FILE_NAME);
	// This connection makes no calls of the plan, so it needs only a small cache.
	int code = connect(db, 1 << 20, &db->connection);
	if (code == SQLITE_OK) code = create_table(db->connection, MAIN_NAME);
	if (code == SQLITE_OK) code = check_page_size(db);
	if (code == SQLITE_OK && !(db->names[db->name_count++] = strdup(MAIN_NAME))) code = SQLITE_NOMEM;
	if (code != SQLITE_OK) {
		engine_close(db);
		return code;
	}
	*result = db;
	return SQLITE_OK;
}

static int engine_close(database *db) {
	int code = sqlite3_close(db->connection);
	pthread_mutex_destroy(&db->writer);
	for (uint32_t i = 0; i < db->name_count; i++) free(db->names[i]);
	free(db);
	return code;
}

// prepare_collection makes the statements of one collection. A deleted collection has no statements.
static int prepare_collection(session *s, uint32_t handle) {
	const char *name = s->db->names[handle];
	if (sqlite3_table_column_metadata(s->connection, "main", name, NULL, NULL, NULL, NULL, NULL, NULL) != SQLITE_OK) return SQLITE_OK;
	int code = prepare(s->connection, &s->get[handle], "SELECT value FROM \"%w\" WHERE key=?1", name);
	return code != SQLITE_OK ? code : prepare(s->connection, &s->put[handle], "INSERT OR REPLACE INTO \"%w\" VALUES(?1,?2)", name);
}

static int engine_open_session(database *db, session **result) {
	session *s = calloc(1, sizeof *s);
	if (!s) return SQLITE_NOMEM;
	s->db = db;
	// Each connection has its own cache, so the clients share the limit.
	int code = connect(db, db->settings.cache_bytes / (db->clients > 0 ? db->clients : 1), &s->connection);
	const struct {
		sqlite3_stmt **statement;
		const char *sql;
	} statements[] = {
		{&s->begin_read, "BEGIN"},
		{&s->begin_write, "BEGIN IMMEDIATE"},
		{&s->commit, "COMMIT"},
		{&s->rollback, "ROLLBACK"},
		{&s->exists, "SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?1"},
		{&s->remove, "DELETE FROM " MAIN_NAME " WHERE key=?1"},
		{&s->scan_from, "SELECT key, value FROM " MAIN_NAME " WHERE key>=?1 ORDER BY key"},
		{&s->scan_range, "SELECT key, value FROM " MAIN_NAME " WHERE key>=?1 AND key<?2 ORDER BY key"},
		{&s->scan_reverse, "SELECT key, value FROM " MAIN_NAME " WHERE key>=?1 ORDER BY key DESC"},
	};
	for (size_t i = 0; i < sizeof statements / sizeof *statements && code == SQLITE_OK; i++)
		code = prepare(s->connection, statements[i].statement, statements[i].sql, NULL);
	for (uint32_t i = 0; i < db->name_count && code == SQLITE_OK; i++) code = prepare_collection(s, i);
	if (code != SQLITE_OK) {
		engine_close_session(s);
		return code;
	}
	*result = s;
	return SQLITE_OK;
}

static void engine_close_session(session *s) {
	for (sqlite3_stmt *statement; (statement = sqlite3_next_stmt(s->connection, NULL));) sqlite3_finalize(statement);
	sqlite3_close(s->connection);
	free(s);
}

static int engine_collection(database *db, const char *name, uint32_t *handle) {
	for (*handle = 0; *handle < db->name_count; ++*handle)
		if (strcmp(db->names[*handle], name) == 0) return SQLITE_OK;
	if (db->name_count == MAXIMUM_COLLECTIONS) return SQLITE_FULL;
	// Another connection can have made the table. This call reads the new schema and gives an error for a missing table.
	sqlite3_stmt *statement;
	int code = prepare(db->connection, &statement, "SELECT value FROM \"%w\"", name);
	if (code != SQLITE_OK) return code;
	sqlite3_finalize(statement);
	if (!(db->names[db->name_count] = strdup(name))) return SQLITE_NOMEM;
	db->name_count++;
	return SQLITE_OK;
}

static int read_one(sqlite3_stmt *get, struct bytes key, struct values *values) {
	int code = bind(get, 1, key);
	if (code != SQLITE_OK) return code;
	// The size must come after the pointer, because the first call can convert the value.
	if (sqlite3_step(get) == SQLITE_ROW) {
		const void *data = sqlite3_column_blob(get, 0);
		values_add(values, data, (size_t)sqlite3_column_bytes(get, 0));
		return sqlite3_reset(get);
	}
	code = sqlite3_reset(get);
	if (code == SQLITE_OK) values_add_missing(values);
	return code;
}

static int read_all(session *s, uint32_t collection, const struct item *keys, uint32_t count, struct values *values) {
	int code = SQLITE_OK;
	for (uint32_t i = 0; i < count && code == SQLITE_OK; i++) code = read_one(s->get[collection], item_key(&keys[i]), values);
	return code;
}

static int write_all(sqlite3_stmt *put, const struct item *entries, uint32_t count) {
	int code = SQLITE_OK;
	for (uint32_t i = 0; i < count && code == SQLITE_OK; i++) {
		code = bind(put, 1, item_key(&entries[i]));
		if (code == SQLITE_OK) code = bind(put, 2, item_value(&entries[i]));
		if (code == SQLITE_OK) code = finish_step(put);
	}
	return code;
}

static int remove_all(session *s, const struct item *keys, uint32_t count) {
	int code = SQLITE_OK;
	for (uint32_t i = 0; i < count && code == SQLITE_OK; i++) {
		code = bind(s->remove, 1, item_key(&keys[i]));
		if (code == SQLITE_OK) code = finish_step(s->remove);
	}
	return code;
}

// finish commits the open transaction, or cancels it after an error.
static int finish(session *s, int code) {
	if (code == SQLITE_OK) code = finish_step(s->commit);
	if (code != SQLITE_OK && !sqlite3_get_autocommit(s->connection)) finish_step(s->rollback);
	return code;
}

// begin_write takes the writer lock, and end_write releases it.
static int begin_write(session *s) {
	pthread_mutex_lock(&s->db->writer);
	return finish_step(s->begin_write);
}

static int end_write(session *s, int code) {
	code = finish(s, code);
	pthread_mutex_unlock(&s->db->writer);
	return code;
}

static int engine_get(session *s, uint32_t collection, const struct item *keys, uint32_t count, struct values *values) {
	// One statement is a transaction.
	if (count == 1) return read_one(s->get[collection], item_key(keys), values);
	int code = finish_step(s->begin_read);
	return code != SQLITE_OK ? code : finish(s, read_all(s, collection, keys, count, values));
}

static int engine_put(session *s, uint32_t collection, const struct item *entries, uint32_t count) {
	if (count == 1) {
		pthread_mutex_lock(&s->db->writer);
		int code = write_all(s->put[collection], entries, 1);
		pthread_mutex_unlock(&s->db->writer);
		return code;
	}
	int code = begin_write(s);
	if (code == SQLITE_OK) code = write_all(s->put[collection], entries, count);
	return end_write(s, code);
}

static int engine_remove(session *s, const struct item *keys, uint32_t count) {
	if (count == 1) {
		pthread_mutex_lock(&s->db->writer);
		int code = remove_all(s, keys, 1);
		pthread_mutex_unlock(&s->db->writer);
		return code;
	}
	int code = begin_write(s);
	if (code == SQLITE_OK) code = remove_all(s, keys, count);
	return end_write(s, code);
}

static int engine_transaction(session *s, const struct item *keys, uint32_t key_count, const struct item *entries, uint32_t entry_count, struct values *values) {
	int code = begin_write(s);
	if (code == SQLITE_OK) code = read_all(s, MAIN_COLLECTION, keys, key_count, values);
	if (code == SQLITE_OK) code = write_all(s->put[MAIN_COLLECTION], entries, entry_count);
	return end_write(s, code);
}

static struct bytes column(sqlite3_stmt *statement, int index) {
	const void *data = sqlite3_column_blob(statement, index);
	return (struct bytes){data, (size_t)sqlite3_column_bytes(statement, index)};
}

static int engine_scan(session *s, const struct scan *scan) {
	sqlite3_stmt *statement = scan->reverse ? s->scan_reverse : scan->end.data && !scan->prefix ? s->scan_range : s->scan_from;
	struct bytes start = scan->start;
	// A NULL pointer would bind an SQL NULL, and a comparison with NULL finds nothing.
	if (!start.data) start.data = (const uint8_t *)"";
	int code = bind(statement, 1, start);
	if (code == SQLITE_OK && statement == s->scan_range) code = bind(statement, 2, scan->end);
	if (code != SQLITE_OK) return code;
	uint32_t visited = 0;
	int stopped = 0;
	while (stopped == 0 && sqlite3_step(statement) == SQLITE_ROW) {
		struct bytes key = column(statement, 0);
		if (scan->prefix && (key.size < start.size || (start.size > 0 && memcmp(key.data, start.data, start.size) != 0))) break;
		stopped = scan->visit(scan->context, key, column(statement, 1));
		if (++visited == scan->limit) break;
	}
	code = sqlite3_reset(statement);
	return stopped != 0 ? stopped : code;
}

static int sync_file(sqlite3 *connection, int pointer) {
	sqlite3_file *file = NULL;
	int code = sqlite3_file_control(connection, "main", pointer, &file);
	if (code != SQLITE_OK || !file || !file->pMethods) return code;
	return file->pMethods->xSync(file, SQLITE_SYNC_FULL | SQLITE_SYNC_DATAONLY);
}

// engine_sync syncs both files, because a commit is in the log or in the database file.
// SQLite has no function for this. A checkpoint would do more work.
static int engine_sync(database *db) {
	pthread_mutex_lock(&db->writer);
	int code = sync_file(db->connection, SQLITE_FCNTL_JOURNAL_POINTER);
	if (code == SQLITE_OK) code = sync_file(db->connection, SQLITE_FCNTL_FILE_POINTER);
	pthread_mutex_unlock(&db->writer);
	return code;
}

static int engine_create_collection(session *s, const char *name, const struct item *entries, uint32_t count) {
	int code = begin_write(s);
	if (code == SQLITE_OK) code = create_table(s->connection, name);
	if (code == SQLITE_OK && count > 0) {
		sqlite3_stmt *put;
		code = prepare(s->connection, &put, "INSERT INTO \"%w\" VALUES(?1,?2)", name);
		if (code == SQLITE_OK) {
			code = write_all(put, entries, count);
			sqlite3_finalize(put);
		}
	}
	return end_write(s, code);
}

static int engine_delete_collection(session *s, const char *name) {
	pthread_mutex_lock(&s->db->writer);
	int code = execute(s->connection, "DROP TABLE \"%w\"", name);
	pthread_mutex_unlock(&s->db->writer);
	return code;
}

static int engine_collection_exists(session *s, const char *name, bool *exists) {
	int code = sqlite3_bind_text(s->exists, 1, name, -1, SQLITE_STATIC);
	if (code != SQLITE_OK) return code;
	*exists = sqlite3_step(s->exists) == SQLITE_ROW;
	return sqlite3_reset(s->exists);
}

static int engine_sizes(const char *dir, struct sizes *sizes) {
	int code = file_sizes(dir, FILE_NAME, &sizes->primary, &sizes->allocated);
	if (code == 0) code = file_sizes(dir, FILE_NAME "-wal", &sizes->log, &sizes->allocated);
	return code == 0 ? file_sizes(dir, FILE_NAME "-shm", &sizes->primary, &sizes->allocated) : SQLITE_IOERR;
}

const struct engine sqlite_engine = {
	.name = "sqlite",
	.version = sqlite3_libversion,
	.error = sqlite3_errstr,
	.open = engine_open,
	.close = engine_close,
	.open_session = engine_open_session,
	.close_session = engine_close_session,
	.collection = engine_collection,
	.get = engine_get,
	.put = engine_put,
	.remove = engine_remove,
	.transaction = engine_transaction,
	.scan = engine_scan,
	.sync = engine_sync,
	.create_collection = engine_create_collection,
	.delete_collection = engine_delete_collection,
	.collection_exists = engine_collection_exists,
	.sizes = engine_sizes,
};
