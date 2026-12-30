#include "engine.h"

extern const struct engine lmdb_engine, libmdbx_engine, sqlite_engine;

const struct engine *const engines[] = {&lmdb_engine, &libmdbx_engine, &sqlite_engine};
const size_t engine_count = sizeof engines / sizeof *engines;
