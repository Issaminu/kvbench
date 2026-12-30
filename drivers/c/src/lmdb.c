#include <errno.h>
#include <lmdb.h>
#include <stdio.h>

#include "engine.h"
#include "system.h"

#define LIB(name) mdb_##name
#define FLAG(name) MDB_##name
#define VAL_DATA mv_data
#define VAL_SIZE mv_size
#define FILE_NAME "lmdb.db"
#define LOCK_FILE_NAME "lmdb.db-lock"

typedef MDB_val mdb_val;
typedef MDB_txn mdb_txn;
typedef MDB_cursor mdb_cursor;
typedef MDB_dbi mdb_dbi;
typedef MDB_env mdb_env;

#include "lmdb_family.h"

static int open_environment(const char *path, enum mode mode, const struct settings *settings, MDB_env **env) {
	unsigned flags = MDB_NOSUBDIR;
	if (mode == MODE_NO_COMMIT_SYNC) flags |= MDB_NOSYNC | MDB_WRITEMAP;
	int code = mdb_env_create(env);
	// The map size only reserves addresses. It is not the size of the data.
	if (code == 0) code = mdb_env_set_mapsize(*env, MAP_SIZE);
	if (code == 0) code = mdb_env_set_pagesize(*env, (int)settings->page_bytes);
	if (code == 0) code = mdb_env_set_maxdbs(*env, MAXIMUM_COLLECTIONS);
	if (code == 0) code = mdb_env_open(*env, path, flags, 0600);
	MDB_stat stat;
	if (code == 0) code = mdb_env_stat(*env, &stat);
	return code == 0 && stat.ms_psize != settings->page_bytes ? EINVAL : code;
}

static int sync_environment(MDB_env *env) { return mdb_env_sync(env, 1); }

static const char *version(void) {
	static char text[32];
	int major, minor, patch;
	mdb_version(&major, &minor, &patch);
	snprintf(text, sizeof text, "%d.%d.%d", major, minor, patch);
	return text;
}

static const char *error(int code) { return mdb_strerror(code); }

const struct engine lmdb_engine = {
	.name = "lmdb",
	.version = version,
	.max_key_bytes = 511,
	.error = error,
	ENGINE_FUNCTIONS,
};
