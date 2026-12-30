#include <errno.h>
#include <mdbx.h>
#include <stdio.h>

#include "engine.h"
#include "system.h"

#define LIB(name) mdbx_##name
#define FLAG(name) MDBX_##name
#define VAL_DATA iov_base
#define VAL_SIZE iov_len
#define FILE_NAME "libmdbx.db"
#define LOCK_FILE_NAME "libmdbx.db-lck"

typedef MDBX_val mdbx_val;
typedef MDBX_txn mdbx_txn;
typedef MDBX_cursor mdbx_cursor;
typedef MDBX_dbi mdbx_dbi;
typedef MDBX_env mdbx_env;

#define MDBX_RDONLY MDBX_TXN_RDONLY

#include "lmdb_family.h"

static int open_environment(const char *path, enum mode mode, const struct settings *settings, MDBX_env **env) {
	MDBX_env_flags_t flags = MDBX_NOSUBDIR | MDBX_SYNC_DURABLE;
	if (mode == MODE_NO_COMMIT_SYNC) flags = MDBX_NOSUBDIR | MDBX_UTTERLY_NOSYNC | MDBX_WRITEMAP;
	int code = mdbx_env_create(env);
	// The other values are defaults, so the file grows as usual.
	if (code == 0) code = mdbx_env_set_geometry(*env, -1, -1, MAP_SIZE, -1, -1, (intptr_t)settings->page_bytes);
	if (code == 0) code = mdbx_env_set_maxdbs(*env, MAXIMUM_COLLECTIONS);
	if (code == 0) code = mdbx_env_open(*env, path, flags, 0600);
	MDBX_stat stat;
	if (code == 0) code = mdbx_env_stat_ex(*env, NULL, &stat, sizeof stat);
	return code == 0 && stat.ms_psize != settings->page_bytes ? EINVAL : code;
}

static int sync_environment(MDBX_env *env) {
	int code = mdbx_env_sync(env);
	// This result means that there is nothing to sync.
	return code == MDBX_RESULT_TRUE ? 0 : code;
}

static const char *version(void) {
	static char text[32];
	snprintf(text, sizeof text, "%u.%u.%u", mdbx_version.major, mdbx_version.minor, mdbx_version.patch);
	return text;
}

static const char *error(int code) { return mdbx_strerror(code); }

const struct engine libmdbx_engine = {
	.name = "libmdbx",
	.version = version,
	.max_key_bytes = 2022,
	.error = error,
	ENGINE_FUNCTIONS,
};
