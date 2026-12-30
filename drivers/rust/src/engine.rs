//! The interface between the driver and one database.

use std::path::Path;

use crate::Result;

#[derive(Clone, Copy, PartialEq)]
pub enum Mode {
    Durable,
    NoCommitSync,
}

/// The limits that every engine must use.
#[derive(Clone, Copy, Default)]
pub struct Settings {
    pub page_bytes: u64,
    pub cache_bytes: u64,
    pub log_bytes: u64,
}

/// The values that one call returned. Each value stays valid after the transaction ends.
/// The next call uses the same object again.
pub trait Values: Default + Send {
    fn clear(&mut self);
    /// Returns the values in the order of the keys, and None for each missing key.
    fn iter(&self) -> impl Iterator<Item = Option<&[u8]>>;
}

/// Values for an engine that returns borrowed memory. It copies all values of one call to one buffer.
#[derive(Default)]
pub struct CopiedValues {
    data: Vec<u8>,
    ends: Vec<Option<usize>>,
}

impl CopiedValues {
    pub fn push(&mut self, value: Option<&[u8]>) {
        self.ends.push(value.map(|value| {
            self.data.extend_from_slice(value);
            self.data.len()
        }));
    }
}

impl Values for CopiedValues {
    fn clear(&mut self) {
        self.data.clear();
        self.ends.clear();
    }

    fn iter(&self) -> impl Iterator<Item = Option<&[u8]>> {
        let mut start = 0;
        self.ends.iter().map(move |end| {
            end.map(|end| {
                let value = &self.data[start..end];
                start = end;
                value
            })
        })
    }
}

/// Values for an engine that returns values with their own memory.
impl<V: AsRef<[u8]> + Send> Values for Vec<Option<V>> {
    fn clear(&mut self) {
        Vec::clear(self);
    }

    fn iter(&self) -> impl Iterator<Item = Option<&[u8]>> {
        self.as_slice().iter().map(|value| value.as_ref().map(AsRef::as_ref))
    }
}

pub struct Scan<'a> {
    pub range: ScanRange<'a>,
    pub reverse: bool,
    /// The largest number of entries. 0 is no limit.
    pub limit: usize,
}

pub enum ScanRange<'a> {
    Prefix(&'a [u8]),
    From(&'a [u8], Option<&'a [u8]>),
}

pub type Entry<'a> = (&'a [u8], &'a [u8]);

/// Sizes of the database files.
#[derive(Default)]
pub struct Sizes {
    pub primary: u64,
    pub log: u64,
    pub allocated: u64,
}

/// One open database.
pub trait Engine: Sync + Sized {
    const NAME: &str;
    /// The length of the largest key, if the database has a limit.
    const MAX_KEY_BYTES: Option<usize>;

    type Values: Values;
    /// A handle that a program keeps for many calls.
    type Collection: Sync;

    fn open(dir: &Path, mode: Mode, settings: &Settings) -> Result<Self>;
    fn close(self) -> Result<()>;
    fn sizes(dir: &Path) -> Result<Sizes>;

    fn main(&self) -> &Self::Collection;
    /// Returns None if the collection does not exist.
    fn collection(&self, name: &str) -> Result<Option<Self::Collection>>;

    fn get<'a>(&self, collection: &Self::Collection, keys: impl Iterator<Item = &'a [u8]>, values: &mut Self::Values) -> Result<()>;
    fn put<'a>(&self, collection: &Self::Collection, entries: impl ExactSizeIterator<Item = Entry<'a>>) -> Result<()>;
    fn delete<'a>(&self, keys: impl ExactSizeIterator<Item = &'a [u8]>) -> Result<()>;
    fn transaction<'a>(&self, keys: impl Iterator<Item = &'a [u8]>, entries: impl Iterator<Item = Entry<'a>>, values: &mut Self::Values) -> Result<()>;
    /// Gives borrowed entries to visit. An error of visit stops the scan.
    fn scan(&self, scan: &Scan, visit: impl FnMut(&[u8], &[u8]) -> Result<()>) -> Result<()>;
    fn sync(&self) -> Result<()>;
    fn create_collection<'a>(&self, name: &str, entries: impl ExactSizeIterator<Item = Entry<'a>>) -> Result<()>;
    fn delete_collection(&self, name: &str) -> Result<()>;
}
