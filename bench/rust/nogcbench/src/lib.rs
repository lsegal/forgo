//! Idiomatic Rust counterparts of forgo's `examples/nogcbench` workloads.
//!
//! Each module solves the same problem as its `.fgo` file, with the same
//! inputs, sizes and iteration counts, and returns the same checksum, but
//! is written the way Rust is usually written: values are owned and
//! mutated in place where nothing else can see them, shared structure uses
//! `Rc`, and short-lived trees live in arenas. See ../../README.md.

pub mod binarytrees;
pub mod chunks;
pub mod deriv;
pub mod mandeltree;
pub mod rbtree;
pub mod trie;
pub mod wordfreq;

/// The workloads, in the order forgo's `main.fgo` runs them.
pub const WORKLOADS: [&str; 7] = [
    "binarytrees",
    "rbtree",
    "deriv",
    "wordfreq",
    "mandeltree",
    "chunks",
    "trie",
];

/// Runs one workload at the given scale and returns its checksum.
pub fn run(name: &str, scale: usize) -> Option<u64> {
    Some(match name {
        "binarytrees" => binarytrees::binary_trees(scale),
        "rbtree" => rbtree::rb_tree(scale),
        "deriv" => deriv::derivs(scale),
        "wordfreq" => wordfreq::word_freq(scale),
        "mandeltree" => mandeltree::mandel_tree(scale),
        "chunks" => chunks::chunks(scale),
        "trie" => trie::trie_words(scale),
        _ => return None,
    })
}

/// The deterministic xorshift generator of `main.fgo`'s `rng`, so both
/// sides see the same inputs.
#[derive(Clone, Debug)]
pub struct Rng(pub u64);

impl Rng {
    #[inline]
    pub fn next_u64(&mut self) -> u64 {
        self.0 = xorshift(self.0);
        self.0
    }
}

/// One step of the xorshift generator.
#[inline]
pub const fn xorshift(mut s: u64) -> u64 {
    s ^= s << 13;
    s ^= s >> 7;
    s ^= s << 17;
    s
}

/// How many doublings `scale` asks for (`main.fgo`'s `scaleBits`).
pub fn scale_bits(mut scale: usize) -> u32 {
    let mut n = 0;
    while scale > 1 {
        scale /= 2;
        n += 1;
    }
    n
}

#[cfg(test)]
mod tests {
    /// The forgo checksums at scale 1, from `forgo run ./examples/nogcbench`.
    /// The harness checks them against a live forgo build too.
    const SCALE1: [(&str, u64); 7] = [
        ("binarytrees", 3222190),
        ("rbtree", 9999900000),
        ("deriv", 4666070076477683140),
        ("wordfreq", 27079),
        ("mandeltree", 994210729),
        ("chunks", 9130757310302657027),
        ("trie", 11588886311241483876),
    ];

    #[test]
    fn checksums_match_forgo_at_scale_1() {
        for (name, want) in SCALE1 {
            assert_eq!(super::run(name, 1), Some(want), "{name}");
        }
    }
}
