use std::ops::Bound;
use std::path::Path;

use redb::{Database, Durability, ReadableDatabase, ReadableTable, TableDefinition, TableError, WriteTransaction};

use crate::Result;
use crate::engine::{CopiedValues, Engine, Entry, Mode, Scan, ScanRange, Settings, Sizes};
use crate::system::add_file_sizes;

const FILE: &str = "redb.db";
const MAIN: &str = "kvbench";

pub struct Redb {
    db: Database,
    durability: Durability,
    main: String,
}

fn table(name: &str) -> TableDefinition<'_, &'static [u8], &'static [u8]> {
    TableDefinition::new(name)
}

impl Redb {
    /// Runs work in one write transaction.
    fn write(&self, work: impl FnOnce(&WriteTransaction) -> Result<()>) -> Result<()> {
        let mut transaction = self.db.begin_write()?;
        transaction.set_durability(self.durability)?;
        work(&transaction)?;
        Ok(transaction.commit()?)
    }
}

fn read_all<'a>(table: &impl ReadableTable<&'static [u8], &'static [u8]>, keys: impl Iterator<Item = &'a [u8]>, values: &mut CopiedValues) -> Result<()> {
    for key in keys {
        values.push(table.get(key)?.as_ref().map(redb::AccessGuard::value));
    }
    Ok(())
}

fn write_all<'a>(transaction: &WriteTransaction, name: &str, entries: impl Iterator<Item = Entry<'a>>) -> Result<()> {
    let mut table = transaction.open_table(table(name))?;
    for (key, value) in entries {
        table.insert(key, value)?;
    }
    Ok(())
}

impl Engine for Redb {
    const NAME: &str = "redb";
    const MAX_KEY_BYTES: Option<usize> = None;

    type Values = CopiedValues;
    type Collection = String;

    fn open(dir: &Path, mode: Mode, settings: &Settings) -> Result<Self> {
        // The page size of redb is fixed. redb has no log.
        if settings.page_bytes != 4096 {
            return Err("redb has only pages of 4096 bytes".into());
        }
        let durability = match mode {
            Mode::Durable => Durability::Immediate,
            Mode::NoCommitSync => Durability::None,
        };
        let engine = Redb { db: Database::builder().set_cache_size(settings.cache_bytes as usize).create(dir.join(FILE))?, durability, main: MAIN.to_owned() };
        if engine.collection(MAIN)?.is_none() {
            engine.create_collection(MAIN, std::iter::empty())?;
        }
        Ok(engine)
    }

    fn close(self) -> Result<()> {
        Ok(self.db.close()?)
    }

    fn sizes(dir: &Path) -> Result<Sizes> {
        let mut sizes = Sizes::default();
        add_file_sizes(&dir.join(FILE), &mut sizes.primary, &mut sizes.allocated)?;
        Ok(sizes)
    }

    fn main(&self) -> &String {
        &self.main
    }

    fn collection(&self, name: &str) -> Result<Option<String>> {
        match self.db.begin_read()?.open_table(table(name)) {
            Ok(_) => Ok(Some(name.to_owned())),
            Err(TableError::TableDoesNotExist(_)) => Ok(None),
            Err(error) => Err(error.into()),
        }
    }

    fn get<'a>(&self, collection: &String, keys: impl Iterator<Item = &'a [u8]>, values: &mut CopiedValues) -> Result<()> {
        read_all(&self.db.begin_read()?.open_table(table(collection))?, keys, values)
    }

    fn put<'a>(&self, collection: &String, entries: impl ExactSizeIterator<Item = Entry<'a>>) -> Result<()> {
        self.write(|transaction| write_all(transaction, collection, entries))
    }

    fn delete<'a>(&self, keys: impl ExactSizeIterator<Item = &'a [u8]>) -> Result<()> {
        self.write(|transaction| {
            let mut table = transaction.open_table(table(MAIN))?;
            for key in keys {
                table.remove(key)?;
            }
            Ok(())
        })
    }

    fn transaction<'a>(&self, keys: impl Iterator<Item = &'a [u8]>, entries: impl Iterator<Item = Entry<'a>>, values: &mut CopiedValues) -> Result<()> {
        self.write(|transaction| {
            let mut table = transaction.open_table(table(MAIN))?;
            read_all(&table, keys, values)?;
            for (key, value) in entries {
                table.insert(key, value)?;
            }
            Ok(())
        })
    }

    fn scan(&self, scan: &Scan, mut visit: impl FnMut(&[u8], &[u8]) -> Result<()>) -> Result<()> {
        let table = self.db.begin_read()?.open_table(table(MAIN))?;
        let (start, end, prefix) = match scan.range {
            ScanRange::Prefix(prefix) => (prefix, None, prefix),
            ScanRange::From(start, end) => (start, end, &[][..]),
        };
        let mut range = table.range((Bound::Included(start), end.map_or(Bound::Unbounded, Bound::Excluded)))?;
        let mut visited = 0;
        while let Some(entry) = if scan.reverse { range.next_back() } else { range.next() } {
            let (key, value) = entry?;
            if !key.value().starts_with(prefix) {
                break;
            }
            visit(key.value(), value.value())?;
            visited += 1;
            if visited == scan.limit {
                break;
            }
        }
        Ok(())
    }

    /// Commits nothing in durable mode. This also makes all earlier commits durable.
    fn sync(&self) -> Result<()> {
        let mut transaction = self.db.begin_write()?;
        transaction.set_durability(Durability::Immediate)?;
        Ok(transaction.commit()?)
    }

    fn create_collection<'a>(&self, name: &str, entries: impl ExactSizeIterator<Item = Entry<'a>>) -> Result<()> {
        self.write(|transaction| write_all(transaction, name, entries))
    }

    fn delete_collection(&self, name: &str) -> Result<()> {
        self.write(|transaction| {
            transaction.delete_table(table(name))?;
            Ok(())
        })
    }
}
