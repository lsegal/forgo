//! Symbolic differentiation: differentiate a large random expression four
//! times, folding constants and identities as it goes, and measure and
//! evaluate each result.
//!
//! The product rule puts the original operands into the derivative, so the
//! result shares subtrees with its input: Rust models that with an enum of
//! `Rc` children, the standard way to share immutable trees. Cloning an
//! operand is a reference count increment, and each tree is freed as soon
//! as its last owner drops it, as in forgo's nogc build. Integers wrap,
//! like Go's `int`.

use crate::Rng;
use std::rc::Rc;

enum Expr {
    Const(i64),
    Var,
    Add(Rc<Expr>, Rc<Expr>),
    Mul(Rc<Expr>, Rc<Expr>),
}
use Expr::*;

fn num(v: i64) -> Rc<Expr> {
    Rc::new(Const(v))
}

fn add(a: Rc<Expr>, b: Rc<Expr>) -> Rc<Expr> {
    match (&*a, &*b) {
        (Const(x), Const(y)) => num(x.wrapping_add(*y)),
        (Const(0), _) => b,
        (_, Const(0)) => a,
        _ => Rc::new(Add(a, b)),
    }
}

fn mul(a: Rc<Expr>, b: Rc<Expr>) -> Rc<Expr> {
    match (&*a, &*b) {
        (Const(x), Const(y)) => num(x.wrapping_mul(*y)),
        (Const(0), _) | (_, Const(0)) => num(0),
        (Const(1), _) => b,
        (_, Const(1)) => a,
        _ => Rc::new(Mul(a, b)),
    }
}

fn deriv(e: &Expr) -> Rc<Expr> {
    match e {
        Const(_) => num(0),
        Var => num(1),
        Add(l, r) => add(deriv(l), deriv(r)),
        Mul(l, r) => add(mul(deriv(l), r.clone()), mul(l.clone(), deriv(r))),
    }
}

fn eval(e: &Expr, x: i64) -> i64 {
    match e {
        Const(v) => *v,
        Var => x,
        Add(l, r) => eval(l, x).wrapping_add(eval(r, x)),
        Mul(l, r) => eval(l, x).wrapping_mul(eval(r, x)),
    }
}

fn size(e: &Expr) -> u64 {
    match e {
        Const(_) | Var => 1,
        Add(l, r) | Mul(l, r) => 1 + size(l) + size(r),
    }
}

/// A random expression in x of the given depth, drawing from `r` in the
/// same order as forgo's `gen`.
fn gen_expr(r: &mut Rng, depth: u32) -> Rc<Expr> {
    if depth == 0 {
        return if r.next_u64().is_multiple_of(3) {
            num((r.next_u64() % 9) as i64 + 1)
        } else {
            Rc::new(Var)
        };
    }
    let is_add = !r.next_u64().is_multiple_of(2);
    let l = gen_expr(r, depth - 1);
    let rt = gen_expr(r, depth - 1);
    Rc::new(if is_add { Add(l, rt) } else { Mul(l, rt) })
}

pub fn derivs(scale: usize) -> u64 {
    let mut r = Rng(42);
    let mut sum = 0u64;
    for _ in 0..4 * scale {
        let mut e = gen_expr(&mut r, 12);
        for _ in 0..4 {
            e = deriv(&e);
            sum = sum.wrapping_add(size(&e)).wrapping_add(eval(&e, 3) as u64);
        }
    }
    sum
}
