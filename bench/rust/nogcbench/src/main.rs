//! Runs the Rust counterparts of forgo's nogc benchmarks, with the same
//! flags as `examples/nogcbench` (`-scale N`, `-w workload`) and an output
//! line in the same shape:
//!
//!     rust  binarytrees   12.3 ms   12.3 ms cpu   3.1 MB peak RSS  checksum 3222190

use std::process::ExitCode;
use std::time::Instant;

fn usage() -> ExitCode {
    eprintln!("usage: nogcbench [-scale N] [-w workload]");
    ExitCode::from(2)
}

fn main() -> ExitCode {
    let mut scale = 1usize;
    let mut only: Option<String> = None;
    let mut args = std::env::args().skip(1);
    while let Some(a) = args.next() {
        let (flag, inline) = match a.trim_start_matches('-').split_once('=') {
            Some((f, v)) => (f.to_string(), Some(v.to_string())),
            None => (a.trim_start_matches('-').to_string(), None),
        };
        let Some(value) = inline.or_else(|| args.next()) else {
            return usage();
        };
        match flag.as_str() {
            "scale" => match value.parse() {
                Ok(s) if s >= 1 => scale = s,
                _ => return usage(),
            },
            "w" => only = Some(value),
            _ => return usage(),
        }
    }
    if let Some(w) = &only
        && !nogcbench::WORKLOADS.contains(&w.as_str())
    {
        eprintln!("unknown workload {w}");
        return ExitCode::from(2);
    }
    for w in nogcbench::WORKLOADS {
        if only.as_deref().is_none_or(|o| o == w) {
            measure(w, scale);
        }
    }
    ExitCode::SUCCESS
}

fn measure(w: &str, scale: usize) {
    let cpu0 = usage::cpu_time_ns();
    let start = Instant::now();
    let sum = std::hint::black_box(nogcbench::run(std::hint::black_box(w), scale).unwrap());
    let elapsed = start.elapsed().as_nanos() as f64;
    let cpu = usage::cpu_time_ns().saturating_sub(cpu0) as f64;
    println!(
        "rust  {w:<12} {:8.1} ms {:8.1} ms cpu {:7.1} MB peak RSS  checksum {sum}",
        elapsed / 1e6,
        cpu / 1e6,
        usage::peak_rss_bytes() as f64 / (1 << 20) as f64
    );
}

#[cfg(unix)]
mod usage {
    fn rusage() -> Option<libc::rusage> {
        let mut u = std::mem::MaybeUninit::<libc::rusage>::zeroed();
        // SAFETY: getrusage writes a complete rusage into the pointer it is
        // given; this is the only way to read the process's CPU time and
        // peak RSS, and libc has no safe wrapper for it.
        let ok = unsafe { libc::getrusage(libc::RUSAGE_SELF, u.as_mut_ptr()) } == 0;
        // SAFETY: zero-initialized, and fully written when getrusage succeeds.
        ok.then(|| unsafe { u.assume_init() })
    }

    /// User plus system CPU time across all threads, in nanoseconds.
    pub fn cpu_time_ns() -> u64 {
        let ns = |t: libc::timeval| t.tv_sec as u64 * 1_000_000_000 + t.tv_usec as u64 * 1_000;
        rusage().map_or(0, |u| ns(u.ru_utime) + ns(u.ru_stime))
    }

    /// Peak resident set size in bytes.
    pub fn peak_rss_bytes() -> u64 {
        let max = rusage().map_or(0, |u| u.ru_maxrss as u64);
        if cfg!(target_os = "macos") { max } else { max << 10 } // bytes on macOS, KiB elsewhere
    }
}

#[cfg(not(unix))]
mod usage {
    pub fn cpu_time_ns() -> u64 {
        0
    }
    pub fn peak_rss_bytes() -> u64 {
        0
    }
}
