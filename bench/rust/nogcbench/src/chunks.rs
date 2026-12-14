//! A sorted multiset of keys kept as a binary tree of chunks: leaves hold
//! up to 64 sorted keys, inner nodes split the key range. Between inserts
//! it counts keys in random ranges, and now and then shifts every key in
//! place, like a time series index or a column store.
//!
//! forgo rebuilds each insert's path and leaf persistently. Nothing keeps
//! old versions, so Rust owns the tree and edits it in place: an insert
//! walks `&mut` references to its leaf and shifts the leaf's `Vec` with
//! `Vec::insert`, and a full leaf splits by moving its upper half into a
//! new `Vec`. Leaves allocate their final capacity up front so they never
//! reallocate. The range count over a leaf is a branch-free filter over a
//! contiguous `i32` slice, which LLVM vectorizes.

use crate::Rng;

const CHUNK_CAP: usize = 64;

enum Chunk {
    Leaf(Vec<i32>),
    Inner {
        max: i32,
        left: Box<Chunk>,
        right: Box<Chunk>,
    },
}

fn leaf(keys: &[i32]) -> Chunk {
    let mut v = Vec::with_capacity(CHUNK_CAP + 1);
    v.extend_from_slice(keys);
    Chunk::Leaf(v)
}

impl Chunk {
    /// The largest key in this subtree.
    fn max(&self) -> i32 {
        match self {
            Chunk::Leaf(keys) => *keys.last().unwrap(),
            Chunk::Inner { max, .. } => *max,
        }
    }

    fn insert(&mut self, k: i32) {
        let mut t = self;
        loop {
            match t {
                Chunk::Inner { max, left, right } => {
                    *max = (*max).max(k);
                    t = if k <= left.max() { left } else { right };
                }
                Chunk::Leaf(keys) => {
                    let i = keys.partition_point(|&x| x < k);
                    keys.insert(i, k);
                    if keys.len() > CHUNK_CAP {
                        let hi = leaf(&keys[keys.len() / 2..]);
                        keys.truncate(keys.len() / 2);
                        let lo = Chunk::Leaf(std::mem::take(keys));
                        *t = Chunk::Inner {
                            max: hi.max(),
                            left: Box::new(lo),
                            right: Box::new(hi),
                        };
                    }
                    return;
                }
            }
        }
    }

    /// Counts the keys in [lo, hi).
    fn count_range(&self, lo: i32, hi: i32) -> u64 {
        let mut n = 0;
        let mut t = self;
        loop {
            match t {
                Chunk::Leaf(keys) => {
                    return n + keys.iter().map(|&k| (k >= lo && k < hi) as u64).sum::<u64>();
                }
                Chunk::Inner { left, right, .. } => {
                    let left_max = left.max();
                    if lo <= left_max {
                        n += left.count_range(lo, hi);
                    }
                    if hi <= left_max {
                        return n; // the right keys are all at least left_max
                    }
                    t = right;
                }
            }
        }
    }

    /// Adds d to every key, in place.
    fn shift(&mut self, d: i32) {
        match self {
            Chunk::Leaf(keys) => keys.iter_mut().for_each(|k| *k += d),
            Chunk::Inner { max, left, right } => {
                *max += d;
                left.shift(d);
                right.shift(d);
            }
        }
    }

    /// forgo's `sumKeys`: a fold whose shape follows the tree's.
    fn sum_keys(&self) -> u64 {
        let mut s = 0u64;
        let mut t = self;
        loop {
            match t {
                Chunk::Leaf(keys) => {
                    return keys
                        .iter()
                        .fold(s, |s, &k| s.wrapping_mul(31).wrapping_add(k as u32 as u64));
                }
                Chunk::Inner { left, right, .. } => {
                    s = s.wrapping_add(left.sum_keys());
                    t = right;
                }
            }
        }
    }
}

pub fn chunks(scale: usize) -> u64 {
    let mut r = Rng(11);
    let mut t: Option<Chunk> = None;
    let mut found = 0u64;
    for i in 0..250_000 * scale {
        let k = (r.next_u64() % (1 << 30)) as i32;
        match &mut t {
            None => t = Some(leaf(&[k])),
            Some(c) => c.insert(k),
        }
        let c = t.as_ref().unwrap();
        if i % 8 == 0 {
            let lo = (r.next_u64() % (1 << 30)) as i32;
            found += c.count_range(lo, lo + (1 << 18));
        }
        if i % 40_000 == 39_999 {
            t.as_mut().unwrap().shift(3);
        }
    }
    found.wrapping_add(t.map_or(0, |c| c.sum_keys()))
}
