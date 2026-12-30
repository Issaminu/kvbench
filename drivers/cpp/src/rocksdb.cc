// RocksDB through its C++ API. The replay is the code of the C driver, and each function here implements ../../c/src/engine.h.
#include <rocksdb/cache.h>
#include <rocksdb/filter_policy.h>
#include <rocksdb/table.h>
#include <rocksdb/utilities/optimistic_transaction_db.h>
#include <rocksdb/utilities/transaction.h>
#include <rocksdb/version.h>

#include <filesystem>
#include <memory>
#include <mutex>
#include <string>
#include <unordered_map>
#include <vector>

#include "engine.h"
#include "system.h"

using rocksdb::ColumnFamilyHandle;
using rocksdb::Slice;
using rocksdb::Status;

// The Bloom filters of every LSM engine have this size.
constexpr double kFilterBitsPerKey = 10;

// Each collection is a column family. The main collection is the default column family.
struct database {
	rocksdb::OptimisticTransactionDB *transactions = nullptr;
	// This database has no cost for transactions. A transaction still finds a conflict with its writes.
	rocksdb::DB *db = nullptr;
	rocksdb::ColumnFamilyOptions collection_options;
	rocksdb::WriteOptions write;
	std::mutex lock; // Protects the collections.
	std::vector<ColumnFamilyHandle *> collections; // The index is the handle. A deleted collection is a null pointer.
	std::unordered_map<std::string, uint32_t> handles;
};

struct session {
	database *db;
	rocksdb::ReadOptions read;
	std::vector<Slice> keys;
	std::vector<rocksdb::PinnableSlice> values;
	std::vector<Status> statuses;
	std::unique_ptr<rocksdb::Transaction> transaction; // The next transaction uses this memory again.
};

namespace {

std::mutex error_lock;
std::string last_error;

// result keeps the message of an error for the error function.
int result(const Status &status) {
	if (status.ok()) return 0;
	std::lock_guard<std::mutex> guard(error_lock);
	last_error = status.ToString();
	return 1;
}

const char *error(int) { return last_error.c_str(); }

const char *version() {
	static const std::string text = rocksdb::GetRocksVersionAsString();
	return text.c_str();
}

Slice slice(struct bytes bytes) { return Slice(reinterpret_cast<const char *>(bytes.data), bytes.size); }

struct bytes to_bytes(const Slice &slice) { return {reinterpret_cast<const uint8_t *>(slice.data()), slice.size()}; }

rocksdb::ColumnFamilyOptions make_collection_options(const struct settings &settings) {
	rocksdb::BlockBasedTableOptions table;
	table.block_cache = rocksdb::HyperClockCacheOptions(settings.cache_bytes, 0).MakeSharedCache();
	table.block_size = settings.page_bytes;
	table.filter_policy.reset(rocksdb::NewBloomFilterPolicy(kFilterBitsPerKey));
	table.checksum = rocksdb::kNoChecksum;
	rocksdb::ColumnFamilyOptions options;
	options.table_factory.reset(rocksdb::NewBlockBasedTableFactory(table));
	options.write_buffer_size = settings.log_bytes;
	options.compression = rocksdb::kNoCompression;
	return options;
}

int close(database *db) {
	Status status;
	for (ColumnFamilyHandle *handle : db->collections)
		if (handle) status.UpdateIfOk(db->db->DestroyColumnFamilyHandle(handle));
	if (db->transactions) status.UpdateIfOk(db->transactions->Close());
	delete db->transactions;
	delete db;
	return result(status);
}

int open(const char *dir, enum mode mode, uint32_t, const struct settings *settings, database **opened) {
	const std::string path = std::string(dir) + "/rocksdb.db";
	auto db = std::make_unique<database>();
	db->collection_options = make_collection_options(*settings);
	db->write.sync = mode == MODE_DURABLE;
	rocksdb::DBOptions options;
	options.create_if_missing = true;
	options.info_log_level = rocksdb::ERROR_LEVEL;

	std::vector<std::string> names;
	// A new database gives an error here and has only the default column family.
	if (!rocksdb::DB::ListColumnFamilies(options, path, &names).ok()) names = {rocksdb::kDefaultColumnFamilyName};
	std::vector<rocksdb::ColumnFamilyDescriptor> descriptors;
	for (const std::string &name : names) {
		db->handles[name] = static_cast<uint32_t>(descriptors.size());
		descriptors.emplace_back(name, db->collection_options);
	}
	Status status = rocksdb::OptimisticTransactionDB::Open(options, path, descriptors, &db->collections, &db->transactions);
	if (!status.ok()) return result(status);
	db->db = db->transactions->GetBaseDB();
	*opened = db.release();
	return 0;
}

int open_session(database *db, session **opened) {
	*opened = new session{.db = db, .read = {}, .keys = {}, .values = {}, .statuses = {}, .transaction = nullptr};
	return 0;
}

void close_session(session *s) { delete s; }

int collection(database *db, const char *name, uint32_t *handle) {
	std::lock_guard<std::mutex> guard(db->lock);
	auto found = db->handles.find(name);
	if (found == db->handles.end()) return result(Status::NotFound(name));
	*handle = found->second;
	return 0;
}

int add_value(const Status &status, const Slice &value, struct values *values) {
	if (status.IsNotFound()) {
		values_add_missing(values);
		return 0;
	}
	if (status.ok()) values_add(values, value.data(), value.size());
	return result(status);
}

int get(session *s, uint32_t collection, const struct item *keys, uint32_t count, struct values *values) {
	ColumnFamilyHandle *handle = s->db->collections[collection];
	if (s->values.size() < count) {
		s->values = std::vector<rocksdb::PinnableSlice>(count);
		s->statuses.resize(count);
		s->keys.resize(count);
	}
	if (count == 1) {
		s->statuses[0] = s->db->db->Get(s->read, handle, slice(item_key(keys)), s->values.data());
	} else {
		for (uint32_t i = 0; i < count; i++) s->keys[i] = slice(item_key(&keys[i]));
		s->db->db->MultiGet(s->read, handle, count, s->keys.data(), s->values.data(), s->statuses.data());
	}
	int code = 0;
	for (uint32_t i = 0; i < count; i++) {
		if (code == 0) code = add_value(s->statuses[i], s->values[i], values);
		s->values[i].Reset();
	}
	return code;
}

int put(session *s, uint32_t collection, const struct item *entries, uint32_t count) {
	ColumnFamilyHandle *handle = s->db->collections[collection];
	if (count == 1) return result(s->db->db->Put(s->db->write, handle, slice(item_key(entries)), slice(item_value(entries))));
	rocksdb::WriteBatch batch;
	Status status;
	for (uint32_t i = 0; i < count; i++) status.UpdateIfOk(batch.Put(handle, slice(item_key(&entries[i])), slice(item_value(&entries[i]))));
	return result(status.ok() ? s->db->db->Write(s->db->write, &batch) : status);
}

int remove(session *s, const struct item *keys, uint32_t count) {
	if (count == 1) return result(s->db->db->Delete(s->db->write, slice(item_key(keys))));
	rocksdb::WriteBatch batch;
	Status status;
	for (uint32_t i = 0; i < count; i++) status.UpdateIfOk(batch.Delete(slice(item_key(&keys[i]))));
	return result(status.ok() ? s->db->db->Write(s->db->write, &batch) : status);
}

int transaction(session *s, const struct item *keys, uint32_t key_count, const struct item *entries, uint32_t entry_count, struct values *values) {
	const struct values before = *values;
	rocksdb::PinnableSlice value;
	Status status;
	do {
		values->size = before.size;
		values->count = before.count;
		s->transaction.reset(s->db->transactions->BeginTransaction(s->db->write, {}, s->transaction.release()));
		for (uint32_t i = 0; i < key_count; i++) {
			// Another transaction must not change a key between this read and the commit.
			status = s->transaction->GetForUpdate(s->read, slice(item_key(&keys[i])), &value);
			if (add_value(status, value, values) != 0) return 1;
			value.Reset();
		}
		status = Status::OK();
		for (uint32_t i = 0; i < entry_count; i++) status.UpdateIfOk(s->transaction->Put(slice(item_key(&entries[i])), slice(item_value(&entries[i]))));
		if (status.ok()) status = s->transaction->Commit();
		// Do the work again after a conflict.
	} while (status.IsBusy() || status.IsTryAgain());
	return result(status);
}

int scan(session *s, const struct scan *scan) {
	const Slice start = slice(scan->start), end = slice(scan->end);
	rocksdb::ReadOptions read = s->read;
	if (scan->end.data && !scan->prefix) read.iterate_upper_bound = &end;
	std::unique_ptr<rocksdb::Iterator> iterator(s->db->db->NewIterator(read));
	if (scan->reverse) iterator->SeekToLast();
	else if (start.empty()) iterator->SeekToFirst();
	else iterator->Seek(start);
	for (uint32_t visited = 0; iterator->Valid() && (scan->limit == 0 || visited < scan->limit); visited++) {
		if (scan->prefix && !iterator->key().starts_with(start)) break;
		if (scan->reverse && iterator->key().compare(start) < 0) break;
		const int code = scan->visit(scan->context, to_bytes(iterator->key()), to_bytes(iterator->value()));
		if (code != 0) return code;
		if (scan->reverse) iterator->Prev();
		else iterator->Next();
	}
	return result(iterator->status());
}

int sync(database *db) { return result(db->db->FlushWAL(true)); }

int create_collection(session *s, const char *name, const struct item *entries, uint32_t count) {
	database *db = s->db;
	uint32_t collection;
	{
		std::lock_guard<std::mutex> guard(db->lock);
		ColumnFamilyHandle *handle;
		const Status status = db->db->CreateColumnFamily(db->collection_options, name, &handle);
		if (!status.ok()) return result(status);
		collection = static_cast<uint32_t>(db->collections.size());
		db->collections.push_back(handle);
		db->handles[name] = collection;
	}
	return count > 0 ? put(s, collection, entries, count) : 0;
}

int delete_collection(session *s, const char *name) {
	database *db = s->db;
	std::lock_guard<std::mutex> guard(db->lock);
	auto found = db->handles.find(name);
	if (found == db->handles.end()) return result(Status::NotFound(name));
	ColumnFamilyHandle *handle = db->collections[found->second];
	Status status = db->db->DropColumnFamily(handle);
	status.UpdateIfOk(db->db->DestroyColumnFamilyHandle(handle));
	db->collections[found->second] = nullptr;
	db->handles.erase(found);
	return result(status);
}

int collection_exists(session *s, const char *name, bool *exists) {
	std::lock_guard<std::mutex> guard(s->db->lock);
	*exists = s->db->handles.contains(name);
	return 0;
}

int sizes(const char *dir, struct sizes *sizes) {
	std::error_code code;
	const std::string path = std::string(dir) + "/rocksdb.db";
	for (const auto &entry : std::filesystem::directory_iterator(path, code)) {
		const bool is_log = entry.path().extension() == ".log";
		// A compaction can delete a file at any time. Then its size is 0.
		if (file_sizes(path.c_str(), entry.path().filename().c_str(), is_log ? &sizes->log : &sizes->primary, &sizes->allocated) != 0)
			return result(Status::IOError("read the file sizes"));
	}
	return code ? result(Status::IOError(code.message())) : 0;
}

const struct engine rocksdb_engine = {
	.name = "rocksdb",
	.version = version,
	.max_key_bytes = 0,
	.error = error,
	.open = open,
	.close = close,
	.open_session = open_session,
	.close_session = close_session,
	.collection = collection,
	.get = get,
	.put = put,
	.remove = remove,
	.transaction = transaction,
	.scan = scan,
	.sync = sync,
	.create_collection = create_collection,
	.delete_collection = delete_collection,
	.collection_exists = collection_exists,
	.sizes = sizes,
};

} // namespace

const struct engine *const engines[] = {&rocksdb_engine};
const size_t engine_count = 1;
