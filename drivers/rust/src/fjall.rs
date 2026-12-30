use std::ops::Bound;
use std::path::Path;

use fjall::config::{BlockSizePolicy, BloomConstructionPolicy, FilterPolicy, FilterPolicyEntry};
use fjall::{KeyspaceCreateOptions, PersistMode, Readable, SingleWriterTxDatabase, SingleWriterTxKeyspace, UserValue};

use crate::Result;
use crate::engine::{Engine, Entry, Mode, Scan, ScanRange, Settings, Sizes};
use crate::system::add_file_sizes;

const DIRECTORY: &str = "fjall.db";

// The Bloom filters of every LSM engine have this size.
const FILTER_BITS_PER_KEY: f32 = 10.0;
const MAIN: &str = "kvbench";

/// Only this database type has transactions, and each of its writes is a transaction.
/// Thus the other calls use the plain database in it, as a program without transactions does.
/// The crate does not document the inner functions. No case has other writes at the same time as a transaction.
pub struct Fjall {
    // The keyspace must close before the database.
    main: SingleWriterTxKeyspace,
    db: SingleWriterTxDatabase,
    persist: PersistMode,
    settings: Settings,
}

fn keyspace_options(settings: &Settings) -> KeyspaceCreateOptions {
    let filter = FilterPolicyEntry::Bloom(BloomConstructionPolicy::BitsPerKey(FILTER_BITS_PER_KEY));
    KeyspaceCreateOptions::default()
        .data_block_size_policy(BlockSizePolicy::all(settings.page_bytes as u32))
        .filter_policy(FilterPolicy::all(filter))
        .max_memtable_size(settings.log_bytes)
}

impl Fjall {
    fn keyspace(&self, name: &str) -> Result<SingleWriterTxKeyspace> {
        Ok(self.db.keyspace(name, || keyspace_options(&self.settings))?)
    }

    /// A write is in the memory of the operating system when it returns. The durable mode needs one more sync.
    fn acknowledge(&self) -> Result<()> {
        if self.persist != PersistMode::Buffer {
            self.db.persist(self.persist)?;
        }
        Ok(())
    }
}

impl Engine for Fjall {
    const NAME: &str = "fjall";
    const MAX_KEY_BYTES: Option<usize> = Some(u16::MAX as usize);

    type Values = Vec<Option<UserValue>>;
    type Collection = SingleWriterTxKeyspace;

    fn open(dir: &Path, mode: Mode, settings: &Settings) -> Result<Self> {
        let db = SingleWriterTxDatabase::builder(dir.join(DIRECTORY))
            .cache_size(settings.cache_bytes)
            // The memory table starts each flush of the log. This limit for all log files has a minimum of 64 MiB.
            .max_journaling_size(settings.log_bytes.max(64 << 20))
            .open()?;
        let settings = *settings;
        let main = db.keyspace(MAIN, || keyspace_options(&settings))?;
        let persist = match mode {
            Mode::Durable => PersistMode::SyncData,
            Mode::NoCommitSync => PersistMode::Buffer,
        };
        Ok(Fjall { main, db, persist, settings })
    }

    fn close(self) -> Result<()> {
        // The database has no close function. A drop stops its threads.
        Ok(())
    }

    fn sizes(dir: &Path) -> Result<Sizes> {
        let mut sizes = Sizes::default();
        let mut directories = vec![dir.join(DIRECTORY)];
        while let Some(directory) = directories.pop() {
            // Compaction can delete a file or a directory at any time.
            let Ok(entries) = std::fs::read_dir(directory) else { continue };
            for entry in entries.flatten() {
                let path = entry.path();
                if path.is_dir() {
                    directories.push(path);
                } else if path.extension().is_some_and(|extension| extension == "jnl") {
                    add_file_sizes(&path, &mut sizes.log, &mut sizes.allocated)?;
                } else {
                    add_file_sizes(&path, &mut sizes.primary, &mut sizes.allocated)?;
                }
            }
        }
        Ok(sizes)
    }

    fn main(&self) -> &SingleWriterTxKeyspace {
        &self.main
    }

    fn collection(&self, name: &str) -> Result<Option<SingleWriterTxKeyspace>> {
        if !self.db.keyspace_exists(name) {
            return Ok(None);
        }
        Ok(Some(self.keyspace(name)?))
    }

    fn get<'a>(&self, collection: &SingleWriterTxKeyspace, mut keys: impl Iterator<Item = &'a [u8]>, values: &mut Self::Values) -> Result<()> {
        let (Some(first), second) = (keys.next(), keys.next()) else { return Ok(()) };
        let Some(second) = second else {
            values.push(collection.inner().get(first)?);
            return Ok(());
        };
        let snapshot = self.db.read_tx();
        for key in [first, second].into_iter().chain(keys) {
            values.push(snapshot.get(collection, key)?);
        }
        Ok(())
    }

    fn put<'a>(&self, collection: &SingleWriterTxKeyspace, mut entries: impl ExactSizeIterator<Item = Entry<'a>>) -> Result<()> {
        if entries.len() == 1 {
            let (key, value) = entries.next().expect("one entry");
            collection.inner().insert(key, value)?;
            return self.acknowledge();
        }
        let mut batch = self.db.inner().batch().durability(Some(self.persist));
        for (key, value) in entries {
            batch.insert(collection.inner(), key, value);
        }
        Ok(batch.commit()?)
    }

    fn delete<'a>(&self, mut keys: impl ExactSizeIterator<Item = &'a [u8]>) -> Result<()> {
        if keys.len() == 1 {
            self.main.inner().remove(keys.next().expect("one key"))?;
            return self.acknowledge();
        }
        let mut batch = self.db.inner().batch().durability(Some(self.persist));
        for key in keys {
            batch.remove(self.main.inner(), key);
        }
        Ok(batch.commit()?)
    }

    fn transaction<'a>(&self, keys: impl Iterator<Item = &'a [u8]>, entries: impl Iterator<Item = Entry<'a>>, values: &mut Self::Values) -> Result<()> {
        let mut transaction = self.db.write_tx().durability(Some(self.persist));
        for key in keys {
            values.push(transaction.get(&self.main, key)?);
        }
        for (key, value) in entries {
            transaction.insert(&self.main, key, value);
        }
        Ok(transaction.commit()?)
    }

    fn scan(&self, scan: &Scan, mut visit: impl FnMut(&[u8], &[u8]) -> Result<()>) -> Result<()> {
        let mut entries = match scan.range {
            ScanRange::Prefix(prefix) => self.main.inner().prefix(prefix),
            ScanRange::From(start, end) => self.main.inner().range::<&[u8], _>((Bound::Included(start), end.map_or(Bound::Unbounded, Bound::Excluded))),
        };
        let mut visited = 0;
        while let Some(entry) = if scan.reverse { entries.next_back() } else { entries.next() } {
            let (key, value) = entry.into_inner()?;
            visit(&key, &value)?;
            visited += 1;
            if visited == scan.limit {
                break;
            }
        }
        Ok(())
    }

    fn sync(&self) -> Result<()> {
        Ok(self.db.persist(PersistMode::SyncData)?)
    }

    fn create_collection<'a>(&self, name: &str, entries: impl ExactSizeIterator<Item = Entry<'a>>) -> Result<()> {
        let keyspace = self.keyspace(name)?;
        if entries.len() == 0 {
            return Ok(());
        }
        self.put(&keyspace, entries)
    }

    fn delete_collection(&self, name: &str) -> Result<()> {
        Ok(self.db.inner().delete_keyspace(self.keyspace(name)?.inner().clone())?)
    }
}
