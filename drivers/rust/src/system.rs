//! Measurements of the process and of its files.

use std::io::ErrorKind;
use std::os::unix::fs::MetadataExt;
use std::path::Path;

use crate::Result;

#[derive(Clone, Copy)]
pub struct ProcessIo {
    pub write_calls: u64,
    pub storage_written_bytes: u64,
}

/// Finds "name: number" in a file of /proc. Only Linux has these files.
fn read_field(path: &str, name: &str) -> Option<u64> {
    let text = std::fs::read_to_string(path).ok()?;
    let value = text.lines().find_map(|line| line.strip_prefix(name)?.strip_prefix(':'))?;
    value.split_whitespace().next()?.parse().ok()
}

pub fn process_io() -> Option<ProcessIo> {
    Some(ProcessIo { write_calls: read_field("/proc/self/io", "syscw")?, storage_written_bytes: read_field("/proc/self/io", "write_bytes")? })
}

/// Returns the largest resident memory of this process, or 0 if it is not known.
pub fn peak_memory_bytes() -> u64 {
    read_field("/proc/self/status", "VmHWM").unwrap_or(0) * 1024
}

/// Adds the sizes of one file. A file that does not exist has the size 0.
pub fn add_file_sizes(path: &Path, bytes: &mut u64, allocated: &mut u64) -> Result<()> {
    match std::fs::metadata(path) {
        Ok(info) => {
            *bytes += info.len();
            *allocated += info.blocks() * 512;
            Ok(())
        }
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(()),
        Err(error) => Err(error.into()),
    }
}

/// Ends the process without a clean close of the database.
pub fn kill_this_process() -> ! {
    // SAFETY: the calls have no memory arguments.
    unsafe {
        libc::kill(libc::getpid(), libc::SIGKILL);
        loop {
            libc::pause();
        }
    }
}
