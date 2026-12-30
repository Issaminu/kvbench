use std::process::Command;

/// Gives the compiler version to the driver, because the report shows it.
fn main() {
    let rustc = std::env::var_os("RUSTC").expect("cargo sets RUSTC");
    let output = Command::new(rustc).arg("--version").output().expect("run rustc");
    let version = String::from_utf8_lossy(&output.stdout);
    println!("cargo:rustc-env=RUNTIME={}", version.trim());
    println!("cargo:rerun-if-changed=build.rs");
}
