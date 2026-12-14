//! An adaptive zoom into the Mandelbrot set: each frame builds a quadtree
//! over the view, subdividing only where the escape count varies, then
//! measures it and drops it.
//!
//! A quadtree node is an enum, and a split node owns its four children in
//! one `Box<[Quad; 4]>`: one allocation per split instead of one per
//! child, and siblings sit next to each other in memory.

pub enum Quad {
    Leaf(i32),
    Split(i32, Box<[Quad; 4]>),
}

#[inline]
fn escape_at(cx: f64, cy: f64, max: i32) -> i32 {
    let (mut zx, mut zy) = (0.0f64, 0.0f64);
    let mut i = 0;
    while i < max && zx * zx + zy * zy <= 4.0 {
        (zx, zy) = (zx * zx - zy * zy + cx, 2.0 * zx * zy + cy);
        i += 1;
    }
    i
}

fn build(x: f64, y: f64, size: f64, depth: u32, max: i32) -> Quad {
    let c = escape_at(x + size / 2.0, y + size / 2.0, max);
    if depth == 0 {
        return Quad::Leaf(c);
    }
    let corners = [(x, y), (x + size, y), (x, y + size), (x + size, y + size)];
    if corners.iter().all(|&(px, py)| escape_at(px, py, max) == c) {
        return Quad::Leaf(c);
    }
    let h = size / 2.0;
    Quad::Split(
        c,
        Box::new([
            build(x, y, h, depth - 1, max),
            build(x + h, y, h, depth - 1, max),
            build(x, y + h, h, depth - 1, max),
            build(x + h, y + h, h, depth - 1, max),
        ]),
    )
}

/// The number of leaves and the escape count summed over the leaves, each
/// weighted by its area in units of the smallest cell.
fn stats(q: &Quad, area: u64) -> (u64, u64) {
    match q {
        Quad::Leaf(it) => (1, *it as u64 * area),
        Quad::Split(_, kids) => kids
            .iter()
            .map(|k| stats(k, area / 4))
            .fold((0, 0), |(l, w), (l2, w2)| (l + l2, w + w2)),
    }
}

pub fn mandel_tree(scale: usize) -> u64 {
    const CX: f64 = -0.743643887037151;
    const CY: f64 = 0.131825904205330;
    const DEPTH: u32 = 9;
    let mut size = 3.0;
    let mut sum = 0;
    for _ in 0..12 * scale {
        let q = build(CX - size / 2.0, CY - size / 2.0, size, DEPTH, 512);
        let (leaves, weighted) = stats(&q, 1 << (2 * DEPTH));
        sum += leaves + weighted;
        size *= 0.7;
    }
    sum
}
