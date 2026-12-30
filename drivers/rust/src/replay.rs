//! Replays the steps of one plan on one engine.

use std::path::Path;
use std::sync::Barrier;

use crate::Result;
use crate::client::{Client, Total, prepare_targets};
use crate::engine::{Engine, Mode, Scan, ScanRange, Settings};
use crate::plan::{Plan, Step, step};
use crate::record::Recorder;
use crate::system::kill_this_process;

/// Does all steps of the plan and checks their results. Returns the time of each call if the plan asks for it.
pub fn replay<E: Engine>(plan: &Plan, dir: &Path, settings: &Settings, recorder: &mut Recorder) -> Result<Option<Vec<u64>>> {
    let mut engine: Option<E> = None;
    let mut latencies = None;
    for number in 0..plan.steps.len() {
        let new = run_step(plan, dir, settings, number, &mut engine, recorder).map_err(|error| format!("step {number}: {error}"))?;
        latencies = new.or(latencies);
    }
    if let Some(engine) = engine {
        engine.close()?;
    }
    Ok(latencies)
}

fn run_step<E: Engine>(
    plan: &Plan,
    dir: &Path,
    settings: &Settings,
    number: usize,
    engine: &mut Option<E>,
    recorder: &mut Recorder,
) -> Result<Option<Vec<u64>>> {
    const CLOSED: &str = "the database is not open";
    let step = &plan.steps[number];
    match step.kind {
        step::OPEN => {
            let mode = if step.mode == step::DURABLE { Mode::Durable } else { Mode::NoCommitSync };
            let timer = recorder.start(step, false)?;
            *engine = Some(E::open(dir, mode, settings)?);
            recorder.stop(number, timer, true)?;
        }
        step::CLOSE => {
            let timer = recorder.start(step, true)?;
            engine.take().ok_or(CLOSED)?.close()?;
            recorder.stop(number, timer, false)?;
        }
        step::RUN => return run_calls(plan, number, engine.as_ref().ok_or(CLOSED)?, recorder),
        step::VERIFY => verify(plan, step, engine.as_ref().ok_or(CLOSED)?)?,
        step::SNAPSHOT => recorder.snapshot(number)?,
        step::CRASH => kill_this_process(),
        kind => return Err(format!("unknown step kind {kind}").into()),
    }
    Ok(None)
}

fn run_calls<E: Engine>(plan: &Plan, number: usize, engine: &E, recorder: &mut Recorder) -> Result<Option<Vec<u64>>> {
    let step = &plan.steps[number];
    let ops = &plan.ops[step.first as usize..][..step.count as usize];
    let targets = prepare_targets(plan, engine, ops)?;
    // The first write to each page is slow, so do it before the timer starts.
    let mut latencies = (step.flags & step::LATENCY != 0).then(|| vec![1; ops.len()]);

    let count = step.clients as usize;
    let mut rest = latencies.as_deref_mut();
    let mut clients: Vec<_> = (0..count)
        .map(|client| {
            let calls = ops.len() * client / count..ops.len() * (client + 1) / count;
            let latencies = rest.as_mut().and_then(|rest| rest.split_off_mut(..calls.len()));
            Client { plan, engine, targets: targets.get(calls.clone()), ops: &ops[calls], latencies }
        })
        .collect();

    let mut total = Total::default();
    if count == 1 {
        let client = clients.remove(0);
        let timer = recorder.start(step, true)?;
        total = client.run()?;
        recorder.stop(number, timer, true)?;
    } else {
        for result in run_threads(clients, number, step, recorder)? {
            total.merge(&result?);
        }
    }

    if total.entries != step.entries {
        return Err(format!("the calls returned {} entries, want {}", total.entries, step.entries).into());
    }
    if step.flags & step::CHECKSUM != 0 && total.checksum != step.checksum {
        return Err(format!("the checksum of the returned entries is {:#x}, want {:#x}", total.checksum, step.checksum).into());
    }
    Ok(latencies)
}

/// Runs each client in its own thread.
/// The barrier opens when all threads exist, when the timer runs, and when all calls are complete.
fn run_threads<E: Engine>(clients: Vec<Client<E>>, number: usize, step: &Step, recorder: &mut Recorder) -> Result<Vec<Result<Total>>> {
    let barrier = &Barrier::new(clients.len() + 1);
    std::thread::scope(|scope| {
        let run = |client: Client<'_, E>| {
            barrier.wait();
            barrier.wait();
            let total = client.run();
            barrier.wait();
            total
        };
        let threads: Vec<_> = clients.into_iter().map(|client| scope.spawn(move || run(client))).collect();
        barrier.wait();
        // Do not return before the last wait, because the threads wait too.
        let timer = recorder.start(step, true);
        barrier.wait();
        barrier.wait();
        recorder.stop(number, timer?, true)?;
        Ok(threads.into_iter().map(|thread| thread.join().expect("a panic stops the process")).collect())
    })
}

/// Compares every stored entry with the expected content, in key order.
fn verify<E: Engine>(plan: &Plan, step: &Step, engine: &E) -> Result<()> {
    let mut expected = plan.entries(&plan.items[step.first as usize..][..step.count as usize]);
    let all = Scan { range: ScanRange::From(&[], None), reverse: false, limit: 0 };
    engine.scan(&all, |key, value| match expected.next() {
        Some(entry) if entry == (key, value) => Ok(()),
        Some(_) => Err("the database has a wrong entry".into()),
        None => Err("the database has more entries than expected".into()),
    })?;
    match expected.len() {
        0 => Ok(()),
        missing => Err(format!("the database has {missing} entries fewer than expected").into()),
    }
}
