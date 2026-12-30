//! Records the raw measurements of a plan and writes the result file.

use std::fmt::Write;
use std::path::Path;
use std::time::Instant;

use crate::Result;
use crate::engine::Sizes;
use crate::plan::{Step, step};
use crate::system::{ProcessIo, peak_memory_bytes, process_io};

/// The counters and sizes at one moment. Sizes are None if the database is closed.
struct Snapshot {
    io: Option<ProcessIo>,
    sizes: Option<Sizes>,
}

/// The result of one timed step or of one snapshot step.
struct Measurement {
    step: usize,
    nanoseconds: u128,
    before: Option<Snapshot>,
    after: Snapshot,
}

pub struct Timer {
    before: Snapshot,
    start: Instant,
}

pub struct Recorder<'a> {
    dir: &'a Path,
    sizes: fn(&Path) -> Result<Sizes>,
    measurements: Vec<Measurement>,
    peak_memory: u64,
}

impl<'a> Recorder<'a> {
    pub fn new(dir: &'a Path, sizes: fn(&Path) -> Result<Sizes>) -> Self {
        Recorder { dir, sizes, measurements: Vec::new(), peak_memory: 0 }
    }

    fn take_snapshot(&self, is_open: bool) -> Result<Snapshot> {
        let sizes = is_open.then(|| (self.sizes)(self.dir)).transpose()?;
        Ok(Snapshot { io: process_io(), sizes })
    }

    /// Records the current sizes of the open database.
    pub fn snapshot(&mut self, step: usize) -> Result<()> {
        let after = self.take_snapshot(true)?;
        self.measurements.push(Measurement { step, nanoseconds: 0, before: None, after });
        Ok(())
    }

    /// Returns None if the step is not timed.
    pub fn start(&self, step: &Step, is_open: bool) -> Result<Option<Timer>> {
        if step.flags & step::TIMED == 0 {
            return Ok(None);
        }
        let before = self.take_snapshot(is_open)?;
        Ok(Some(Timer { before, start: Instant::now() }))
    }

    pub fn stop(&mut self, step: usize, timer: Option<Timer>, is_open: bool) -> Result<()> {
        let Some(Timer { before, start }) = timer else { return Ok(()) };
        let nanoseconds = start.elapsed().as_nanos();
        // Read the peak before the checks, because they read the complete database.
        self.peak_memory = peak_memory_bytes();
        let after = self.take_snapshot(is_open)?;
        self.measurements.push(Measurement { step, nanoseconds, before: Some(before), after });
        Ok(())
    }

    /// Writes the result file of docs/driver-protocol.md.
    pub fn write(&self, path: &Path) -> Result<()> {
        let mut json = String::new();
        write!(json, r#"{{"peak_memory_bytes": {}, "steps": ["#, self.peak_memory)?;
        for (index, measurement) in self.measurements.iter().enumerate() {
            let separator = if index > 0 { ", " } else { "" };
            write!(json, r#"{separator}{{"step": {}, "nanoseconds": {}"#, measurement.step, measurement.nanoseconds)?;
            if let Some(before) = &measurement.before {
                write_snapshot(&mut json, "before", before)?;
            }
            write_snapshot(&mut json, "after", &measurement.after)?;
            json.push('}');
        }
        json.push_str("]}\n");
        Ok(std::fs::write(path, json)?)
    }
}

fn write_snapshot(json: &mut String, name: &str, snapshot: &Snapshot) -> Result<()> {
    write!(json, r#", "{name}": {{"counters": {{"#)?;
    if let Some(ProcessIo { write_calls, storage_written_bytes }) = snapshot.io {
        write!(json, r#""write-calls": {write_calls}, "storage-written-B": {storage_written_bytes}"#)?;
    }
    json.push_str(r#"}, "gauges": {"#);
    if let Some(Sizes { primary, log, allocated }) = snapshot.sizes {
        write!(json, r#""primary-B": {primary}, "log-B": {log}, "os-allocated-B": {allocated}"#)?;
    }
    json.push_str("}}");
    Ok(())
}
