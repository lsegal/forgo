//! The Perceus paper's red-black tree benchmark: insert keys into a
//! red-black tree map, then overwrite every key, and sum the values.
//!
//! forgo builds a persistent tree and rebuilds each insert's path. Once an
//! insert returns, nothing refers to the old version, so Rust owns the tree
//! outright and rebalances it in place: Okasaki's insert and balance over
//! `Box`ed nodes taken by value, which moves the same boxes into their new
//! positions instead of allocating a path. The only allocation is the new
//! leaf, so the same tree is built with far fewer allocations.

type Link = Option<Box<Node>>;

struct Node {
    red: bool,
    key: i64,
    val: i64,
    left: Link,
    right: Link,
}

fn is_red(l: &Link) -> bool {
    l.as_ref().is_some_and(|n| n.red)
}

fn ins(t: Link, key: i64, val: i64) -> Box<Node> {
    let Some(mut t) = t else {
        return Box::new(Node {
            red: true,
            key,
            val,
            left: None,
            right: None,
        });
    };
    if key < t.key {
        t.left = Some(ins(t.left.take(), key, val));
        balance(t)
    } else if key > t.key {
        t.right = Some(ins(t.right.take(), key, val));
        balance(t)
    } else {
        t.val = val;
        t
    }
}

/// Fixes a black node with a red child and red grandchild, reusing the
/// three boxes involved: the result is a red node with two black children.
fn balance(mut t: Box<Node>) -> Box<Node> {
    if t.red {
        return t;
    }
    if is_red(&t.left) {
        let mut l = t.left.take().unwrap();
        if is_red(&l.left) {
            // ((a x b) y c) z d  =>  (a x b) y (c z d)
            let mut x = l.left.take().unwrap();
            x.red = false;
            t.left = l.right.take();
            l.red = true;
            l.left = Some(x);
            l.right = Some(t);
            return l;
        }
        if is_red(&l.right) {
            // (a x (b y c)) z d  =>  (a x b) y (c z d)
            let mut y = l.right.take().unwrap();
            l.red = false;
            l.right = y.left.take();
            t.left = y.right.take();
            y.left = Some(l);
            y.right = Some(t);
            return y;
        }
        t.left = Some(l);
    }
    if is_red(&t.right) {
        let mut r = t.right.take().unwrap();
        if is_red(&r.left) {
            // a x ((b y c) z d)  =>  (a x b) y (c z d)
            let mut y = r.left.take().unwrap();
            r.red = false;
            t.right = y.left.take();
            r.left = y.right.take();
            y.left = Some(t);
            y.right = Some(r);
            return y;
        }
        if is_red(&r.right) {
            // a x (b y (c z d))  =>  (a x b) y (c z d)
            r.right.as_mut().unwrap().red = false;
            t.right = r.left.take();
            r.left = Some(t);
            return r;
        }
        t.right = Some(r);
    }
    t
}

fn insert(t: Link, key: i64, val: i64) -> Link {
    let mut root = ins(t, key, val);
    root.red = false;
    Some(root)
}

fn sum(t: &Link) -> i64 {
    t.as_ref().map_or(0, |n| n.val + sum(&n.left) + sum(&n.right))
}

pub fn rb_tree(scale: usize) -> u64 {
    let n = 100_000 * scale as i64;
    let mut t = None;
    for i in 0..n {
        t = insert(t, i * 7919 % n, i);
    }
    for i in 0..n {
        t = insert(t, i, 2 * i);
    }
    sum(&t) as u64
}
