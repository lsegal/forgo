//! Generates the 50,000 words the trie workload inserts, as forgo's
//! `//fgo:comptime` `makeVocab` does, so they are static data in the binary
//! and the timed run allocates none of them. Also emits the generator
//! state after making them (forgo's `vocabRng`).

use std::fmt::Write as _;
use std::{env, fs, path::Path};

const SYLLABLES: [&str; 12] = ["ka", "lo", "mi", "ne", "ru", "sa", "ti", "vo", "ze", "pa", "qu", "do"];
const N: usize = 50_000;

fn xorshift(mut s: u64) -> u64 {
    s ^= s << 13;
    s ^= s >> 7;
    s ^= s << 17;
    s
}

fn main() {
    let mut s: u64 = 5;
    let mut out = String::new();
    writeln!(out, "pub static TRIE_VOCAB: [&str; {N}] = [").unwrap();
    for i in 0..N {
        s = xorshift(s);
        let mut w = String::new();
        for _ in 0..2 + s % 4 {
            s = xorshift(s);
            w.push_str(SYLLABLES[(s % SYLLABLES.len() as u64) as usize]);
        }
        writeln!(out, "    \"{w}{}\",", i % 7).unwrap();
    }
    writeln!(out, "];").unwrap();
    writeln!(out, "pub const TRIE_RNG: u64 = {s};").unwrap();
    let dest = Path::new(&env::var("OUT_DIR").unwrap()).join("trie_vocab.rs");
    fs::write(dest, out).unwrap();
    println!("cargo::rerun-if-changed=build.rs");
}
