//! The plan format of docs/driver-protocol.md.

use std::fs::File;
use std::io::Read;
use std::path::Path;

use crate::Result;

const NO_VALUE: u32 = u32::MAX;

pub mod step {
    pub const OPEN: u32 = 1;
    pub const CLOSE: u32 = 2;
    pub const RUN: u32 = 3;
    pub const VERIFY: u32 = 4;
    pub const SNAPSHOT: u32 = 5;
    pub const CRASH: u32 = 6;

    /// The mode of an open step.
    pub const DURABLE: u32 = 1;

    pub const TIMED: u32 = 1;
    pub const LATENCY: u32 = 2;
    pub const CHECKSUM: u32 = 4;
}

pub mod op {
    pub const GET: u32 = 1;
    pub const PUT: u32 = 2;
    pub const DELETE: u32 = 3;
    pub const GET_BATCH: u32 = 4;
    pub const PUT_BATCH: u32 = 5;
    pub const DELETE_BATCH: u32 = 6;
    pub const TRANSACTION: u32 = 7;
    pub const SCAN_PREFIX: u32 = 8;
    pub const SCAN_RANGE: u32 = 9;
    pub const SYNC: u32 = 10;
    pub const COLLECTION_CREATE: u32 = 11;
    pub const COLLECTION_PUT_BATCH: u32 = 12;
    pub const COLLECTION_GET: u32 = 13;
    pub const BUCKET_CREATE: u32 = 14;
    pub const BUCKET_DELETE: u32 = 15;
    pub const BUCKET_EXISTS: u32 = 16;

    pub const REVERSE: u32 = 1;
}

#[repr(C)]
pub struct Step {
    pub kind: u32,
    pub mode: u32,
    pub clients: u32,
    pub flags: u32,
    pub first: u32,
    pub count: u32,
    pub entries: u64,
    pub checksum: u64,
}

#[repr(C)]
pub struct Op {
    pub kind: u32,
    pub first_item: u32,
    pub path_items: u32,
    pub read_items: u32,
    pub write_items: u32,
    pub limit: u32,
    pub flags: u32,
    reserved: u32,
}

#[repr(C)]
pub struct Item {
    key_offset: u64,
    value_offset: u64,
    key_length: u32,
    value_length: u32,
}

/// A row of a plan section.
///
/// # Safety
/// The type has only integer fields and no padding, so all bytes are valid.
unsafe trait Table: Sized {}
unsafe impl Table for Step {}
unsafe impl Table for Op {}
unsafe impl Table for Item {}
unsafe impl Table for u8 {}

const _: () = assert!(size_of::<Step>() == 40 && size_of::<Op>() == 32 && size_of::<Item>() == 24);
const _: () = assert!(cfg!(target_endian = "little"), "plans need a little-endian processor");

pub struct Plan<'a> {
    pub steps: &'a [Step],
    pub ops: &'a [Op],
    pub items: &'a [Item],
    blob: &'a [u8],
}

impl<'a> Plan<'a> {
    pub fn new(words: &'a [u64]) -> Result<Self> {
        // SAFETY: all bytes are valid in both types.
        let (_, file, _) = unsafe { words.align_to::<u8>() };
        if file.len() < 72 || &file[..8] != b"KVBPLAN\x01" {
            return Err("the file is not a plan of this version".into());
        }
        Ok(Plan { steps: section(file, 0)?, ops: section(file, 1)?, items: section(file, 2)?, blob: section(file, 3)? })
    }

    /// Returns the path, read, and write items of a call.
    pub fn items_of(&self, op: &Op) -> (&'a [Item], &'a [Item], &'a [Item]) {
        let items = &self.items[op.first_item as usize..];
        let (path, items) = items.split_at(op.path_items as usize);
        let (reads, items) = items.split_at(op.read_items as usize);
        (path, reads, &items[..op.write_items as usize])
    }

    #[inline]
    pub fn key(&self, item: &Item) -> &'a [u8] {
        &self.blob[item.key_offset as usize..][..item.key_length as usize]
    }

    #[inline]
    pub fn value(&self, item: &Item) -> Option<&'a [u8]> {
        (item.value_length != NO_VALUE).then(|| &self.blob[item.value_offset as usize..][..item.value_length as usize])
    }

    pub fn keys<'p>(&'p self, items: &'p [Item]) -> impl ExactSizeIterator<Item = &'a [u8]> + 'p {
        items.iter().map(|item| self.key(item))
    }

    pub fn entries<'p>(&'p self, items: &'p [Item]) -> impl ExactSizeIterator<Item = (&'a [u8], &'a [u8])> + 'p {
        items.iter().map(|item| (self.key(item), self.value(item).unwrap_or_default()))
    }
}

/// Reads a plan file to memory with the alignment of the tables.
pub fn read(path: &Path) -> Result<Vec<u64>> {
    let mut file = File::open(path)?;
    let size = file.metadata()?.len() as usize;
    let mut words = vec![0; size.div_ceil(8)];
    // SAFETY: all bytes are valid in both types.
    let (_, bytes, _) = unsafe { words.align_to_mut::<u8>() };
    file.read_exact(&mut bytes[..size])?;
    Ok(words)
}

/// Returns one table of the file without a copy.
fn section<T: Table>(file: &[u8], number: usize) -> Result<&[T]> {
    let header = |index: usize| {
        let bytes = file[8 + index * 8..][..8].try_into().expect("8 bytes");
        u64::from_le_bytes(bytes) as usize
    };
    let (offset, count) = (header(number * 2), header(number * 2 + 1));
    let bytes = count.checked_mul(size_of::<T>()).and_then(|size| file.get(offset..offset.checked_add(size)?)).ok_or("a plan section is outside the file")?;
    // SAFETY: a Table accepts all bytes, and align_to gives only aligned values.
    let (before, table, after) = unsafe { bytes.align_to::<T>() };
    if !before.is_empty() || !after.is_empty() {
        return Err("a plan section is not aligned".into());
    }
    Ok(table)
}
