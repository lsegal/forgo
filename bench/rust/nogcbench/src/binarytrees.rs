//! The Benchmarks Game's binary-trees: a long-lived tree stays alive while
//! many short-lived trees of increasing depth are built, walked and dropped.
//!
//! Rust programs for this benchmark allocate each tree in a bump arena
//! (here `bumpalo`) instead of boxing every node: a node is a pointer
//! bump, and dropping a whole tree is one `reset`, which keeps the arena's
//! memory for the next tree. Nodes borrow their children from the arena.

use bumpalo::Bump;

struct Node<'a> {
    kids: Option<(&'a Node<'a>, &'a Node<'a>)>,
}

fn bottom_up(arena: &Bump, depth: u32) -> &Node<'_> {
    let kids = (depth > 0).then(|| (bottom_up(arena, depth - 1), bottom_up(arena, depth - 1)));
    arena.alloc(Node { kids })
}

fn check(n: &Node) -> u64 {
    match n.kids {
        None => 1,
        Some((l, r)) => 1 + check(l) + check(r),
    }
}

pub fn binary_trees(scale: usize) -> u64 {
    let max_depth = 14 + crate::scale_bits(scale);
    let mut arena = Bump::new();
    let mut sum = check(bottom_up(&arena, max_depth + 1));
    arena.reset();

    let long_lived_arena = Bump::new();
    let long_lived = bottom_up(&long_lived_arena, max_depth);
    for d in (4..=max_depth).step_by(2) {
        for _ in 0..1u64 << (max_depth - d + 4) {
            sum += check(bottom_up(&arena, d));
            arena.reset();
        }
    }
    sum + check(long_lived)
}
