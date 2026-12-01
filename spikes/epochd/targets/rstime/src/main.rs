//! J1 spike target: a tiny Rust binary that prints the wall clock and a
//! monotonic reading in a loop.
//!
//! Output: "<pid> rust <wall unix ms> <monotonic ms since start>".
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

fn main() {
    let start = Instant::now();
    loop {
        let wall = SystemTime::now().duration_since(UNIX_EPOCH).unwrap();
        println!(
            "{} rust {} {}",
            std::process::id(),
            wall.as_millis(),
            start.elapsed().as_millis()
        );
        std::thread::sleep(Duration::from_millis(100));
    }
}
