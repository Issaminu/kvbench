//! Makes the calls of a run step.

use std::time::Instant;

use crate::Result;
use crate::engine::{Engine, Scan, ScanRange, Values};
use crate::plan::{Item, Op, Plan, op};

/// The number and the digests of the entries that some calls returned.
#[derive(Default)]
pub struct Total {
    pub entries: u64,
    pub checksum: u64,
}

impl Total {
    #[inline]
    fn add(&mut self, key: &[u8], value: Option<&[u8]>) {
        self.entries += u64::from(value.is_some());
        self.checksum = self.checksum.wrapping_add(digest(key, value));
    }

    #[inline]
    fn add_values(&mut self, plan: &Plan, keys: &[Item], values: &impl Values) {
        // The compiler must not know which bytes the digest reads, so that it keeps the complete copy.
        let values = std::hint::black_box(values);
        for (key, value) in plan.keys(keys).zip(values.iter()) {
            self.add(key, value);
        }
    }

    pub fn merge(&mut self, other: &Total) {
        self.entries += other.entries;
        self.checksum = self.checksum.wrapping_add(other.checksum);
    }
}

/// The function that docs/driver-protocol.md defines.
#[inline]
fn digest(key: &[u8], value: Option<&[u8]>) -> u64 {
    const PRIME: u64 = 1_099_511_628_211;
    let mix = |digest: u64, number: u64| (digest ^ number).wrapping_mul(PRIME);
    let mix_ends = |digest: u64, bytes: &[u8]| match (bytes.first(), bytes.last()) {
        (Some(&first), Some(&last)) => mix(mix(digest, first.into()), last.into()),
        _ => digest,
    };
    let digest = mix_ends((key.len() as u64).wrapping_mul(PRIME), key);
    value.map_or(digest, |value| mix_ends(mix(digest, value.len() as u64 + 1), value))
}

/// The prepared collection of one call. The default is the main collection.
pub struct Target<C> {
    name: String,
    collection: Option<C>,
}

/// Finds the collections before the timer starts. A program keeps such handles too.
/// Returns an empty list if no call has a path.
pub fn prepare_targets<E: Engine>(plan: &Plan, engine: &E, ops: &[Op]) -> Result<Vec<Target<E::Collection>>> {
    if ops.iter().all(|op| op.path_items == 0) {
        return Ok(Vec::new());
    }
    let target = |op: &Op| {
        let (path, _, _) = plan.items_of(op);
        // The databases of this driver have flat collections, so the name has the complete path.
        let mut name = "collection".to_owned();
        for part in plan.keys(path) {
            name.push('/');
            name.push_str(std::str::from_utf8(part)?);
        }
        let collection = match op.kind {
            op::COLLECTION_GET | op::COLLECTION_PUT_BATCH => Some(engine.collection(&name)?.ok_or("a collection does not exist")?),
            _ => None,
        };
        Ok(Target { name, collection })
    };
    ops.iter().map(target).collect()
}

/// The part of the calls that one thread makes.
pub struct Client<'a, E: Engine> {
    pub plan: &'a Plan<'a>,
    pub engine: &'a E,
    pub ops: &'a [Op],
    /// None if no call has a path.
    pub targets: Option<&'a [Target<E::Collection>]>,
    /// None if the step does not measure each call.
    pub latencies: Option<&'a mut [u64]>,
}

impl<E: Engine> Client<'_, E> {
    pub fn run(mut self) -> Result<Total> {
        let mut total = Total::default();
        let mut values = E::Values::default();
        for (index, op) in self.ops.iter().enumerate() {
            let start = self.latencies.is_some().then(Instant::now);
            self.call(op, self.targets.map(|targets| &targets[index]), &mut values, &mut total)?;
            if let (Some(start), Some(latencies)) = (start, &mut self.latencies) {
                latencies[index] = start.elapsed().as_nanos() as u64;
            }
        }
        Ok(total)
    }

    /// Makes one database call and adds the entries that it returns to total.
    #[inline]
    fn call(&self, op: &Op, target: Option<&Target<E::Collection>>, values: &mut E::Values, total: &mut Total) -> Result<()> {
        let (plan, engine) = (self.plan, self.engine);
        let (_, reads, writes) = plan.items_of(op);
        let collection = target.and_then(|target| target.collection.as_ref()).unwrap_or(engine.main());
        let name = target.map_or("", |target| &target.name);
        match op.kind {
            op::GET | op::GET_BATCH | op::COLLECTION_GET => {
                values.clear();
                engine.get(collection, plan.keys(reads), values)?;
                total.add_values(plan, reads, values);
                Ok(())
            }
            op::PUT | op::PUT_BATCH | op::COLLECTION_PUT_BATCH => engine.put(collection, plan.entries(writes)),
            op::DELETE | op::DELETE_BATCH => engine.delete(plan.keys(reads)),
            op::TRANSACTION => {
                values.clear();
                engine.transaction(plan.keys(reads), plan.entries(writes), values)?;
                total.add_values(plan, reads, values);
                Ok(())
            }
            op::SCAN_PREFIX | op::SCAN_RANGE => {
                let start = plan.key(&reads[0]);
                let range = if op.kind == op::SCAN_PREFIX { ScanRange::Prefix(start) } else { ScanRange::From(start, plan.value(&reads[0])) };
                let scan = Scan { range, reverse: op.flags & op::REVERSE != 0, limit: op.limit as usize };
                engine.scan(&scan, |key, value| {
                    total.add(key, Some(value));
                    Ok(())
                })
            }
            op::SYNC => engine.sync(),
            op::COLLECTION_CREATE | op::BUCKET_CREATE => engine.create_collection(name, plan.entries(writes)),
            op::BUCKET_DELETE => engine.delete_collection(name),
            op::BUCKET_EXISTS => {
                total.entries += u64::from(engine.collection(name)?.is_some());
                Ok(())
            }
            kind => Err(format!("unknown operation kind {kind}").into()),
        }
    }
}
