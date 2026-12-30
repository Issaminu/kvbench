//! The KVBench driver for engines with a Rust API.
//!
//! It replays a plan file on one engine and writes raw measurements. docs/driver-protocol.md defines the protocol.

mod client;
mod engine;
mod fjall;
mod plan;
mod record;
mod redb;
mod replay;
mod system;

use std::path::Path;
use std::process::ExitCode;

use crate::engine::{Engine, Settings};
use crate::fjall::Fjall;
use crate::plan::Plan;
use crate::record::Recorder;
use crate::redb::Redb;

type Error = Box<dyn std::error::Error + Send + Sync>;
type Result<T> = std::result::Result<T, Error>;

/// The functions that depend on the type of the engine.
struct Entry {
    name: &'static str,
    max_key_bytes: Option<usize>,
    run: fn(&Options) -> Result<()>,
}

const fn entry<E: Engine>() -> Entry {
    Entry { name: E::NAME, max_key_bytes: E::MAX_KEY_BYTES, run: run::<E> }
}

/// The engines in the order of driver.json.
const ENGINES: [Entry; 2] = [entry::<Redb>(), entry::<Fjall>()];

/// The operations that all engines of the trait support.
const OPERATIONS: &str = r#"["get", "put", "delete", "get-batch", "put-batch", "delete-batch", "transaction", "scan-prefix", "scan-range", "sync", "collection-create", "collection-put-batch", "collection-get", "bucket-create", "bucket-delete", "bucket-exists"]"#;

#[derive(Default)]
struct Options {
    engine: String,
    plan: String,
    data: String,
    result: String,
    latencies: String,
    page_bytes: String,
    cache_bytes: String,
    log_bytes: String,
}

fn parse_options(arguments: &[String]) -> Result<Options> {
    let mut options = Options::default();
    let mut names = [
        ("--engine", &mut options.engine),
        ("--plan", &mut options.plan),
        ("--data", &mut options.data),
        ("--result", &mut options.result),
        ("--latencies", &mut options.latencies),
        ("--page-bytes", &mut options.page_bytes),
        ("--cache-bytes", &mut options.cache_bytes),
        ("--log-bytes", &mut options.log_bytes),
    ];
    for argument in arguments.chunks(2) {
        let option = names.iter_mut().find(|(name, _)| *name == argument[0]);
        let ((_, option), value) = option.zip(argument.get(1)).ok_or_else(|| format!("unknown option or missing value: {}", argument[0]))?;
        value.clone_into(option);
    }
    if let Some((name, _)) = names.iter().find(|(_, value)| value.is_empty()) {
        return Err(format!("{name} is required").into());
    }
    Ok(options)
}

/// Finds the version of a crate in Cargo.lock.
fn version_of(name: &str) -> &'static str {
    let package = format!("name = \"{name}\"\nversion = \"");
    let (_, rest) = include_str!("../Cargo.lock").split_once(&package).expect("the crate is in Cargo.lock");
    rest.split('"').next().unwrap_or_default()
}

fn describe() {
    let engine = |entry: &Entry| {
        let limit = entry.max_key_bytes.map_or(String::new(), |limit| format!(r#", "max_key_bytes": {limit}"#));
        format!(r#"{{"name": "{}", "version": "{}"{limit}, "operations": {OPERATIONS}}}"#, entry.name, version_of(entry.name))
    };
    let engines: Vec<_> = ENGINES.iter().map(engine).collect();
    println!(r#"{{"runtime": "{}", "profiles": false, "engines": [{}]}}"#, env!("RUNTIME"), engines.join(", "));
}

fn run<E: Engine>(options: &Options) -> Result<()> {
    let words = plan::read(Path::new(&options.plan))?;
    let plan = Plan::new(&words)?;
    let settings = Settings { page_bytes: options.page_bytes.parse()?, cache_bytes: options.cache_bytes.parse()?, log_bytes: options.log_bytes.parse()? };
    let mut recorder = Recorder::new(Path::new(&options.data), E::sizes);
    if let Some(latencies) = replay::replay::<E>(&plan, Path::new(&options.data), &settings, &mut recorder)? {
        let bytes: Vec<u8> = latencies.into_iter().flat_map(u64::to_le_bytes).collect();
        std::fs::write(&options.latencies, bytes)?;
    }
    recorder.write(Path::new(&options.result))
}

fn start() -> Result<()> {
    let arguments: Vec<String> = std::env::args().skip(1).collect();
    if arguments == ["--describe"] {
        describe();
        return Ok(());
    }
    let options = parse_options(&arguments)?;
    let entry = ENGINES.iter().find(|entry| entry.name == options.engine).ok_or_else(|| format!("unknown engine {}", options.engine))?;
    (entry.run)(&options)
}

fn main() -> ExitCode {
    match start() {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            eprintln!("{error}");
            ExitCode::FAILURE
        }
    }
}
