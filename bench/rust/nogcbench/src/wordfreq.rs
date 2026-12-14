//! Word frequencies: count the words of a generated text with a skewed
//! word distribution, then list the ten most frequent.
//!
//! forgo counts in a binary search tree keyed by the words. In Rust the
//! idiomatic counter is a hash map, here `FxHashMap` from `rustc-hash`
//! (rustc's own fast hasher; the keys are not attacker controlled), keyed
//! by `&str` borrowed from the vocabulary, so counting allocates nothing
//! after the map grows. The top ten come from one partial selection
//! (`select_nth_unstable_by`) and a sort of those ten, ordered by count
//! and then by word, which is the order forgo's in-order scan keeps.

use crate::Rng;
use rustc_hash::FxHashMap;
use std::cmp::Reverse;
use std::fmt::Write;

const SYLLABLES: [&str; 12] = ["ka", "lo", "mi", "ne", "ru", "sa", "ti", "vo", "ze", "pa", "qu", "do"];

pub fn word_freq(scale: usize) -> u64 {
    let mut r = Rng(7);
    let vocab: Vec<String> = (0..20_000)
        .map(|i| {
            let mut w = String::with_capacity(16);
            for _ in 0..2 + r.next_u64() % 3 {
                w.push_str(SYLLABLES[(r.next_u64() % SYLLABLES.len() as u64) as usize]);
            }
            write!(w, "{}", i % 97).unwrap();
            w
        })
        .collect();

    let mut counts: FxHashMap<&str, u64> = FxHashMap::default();
    counts.reserve(vocab.len());
    for _ in 0..300_000 * scale {
        let x = r.next_u64() % 1_000_000;
        let w = &vocab[(x * x / 1_000_000 * vocab.len() as u64 / 1_000_000) as usize]; // skewed toward the front
        *counts.entry(w).or_insert(0) += 1;
    }

    let mut all: Vec<(&str, u64)> = counts.into_iter().collect();
    let order = |a: &(&str, u64), b: &(&str, u64)| (Reverse(a.1), a.0).cmp(&(Reverse(b.1), b.0));
    if all.len() > 10 {
        all.select_nth_unstable_by(9, order);
        all.truncate(10);
    }
    all.sort_unstable_by(order);
    all.iter()
        .enumerate()
        .map(|(i, (w, c))| (i as u64 + 1) * c + w.len() as u64)
        .sum()
}
