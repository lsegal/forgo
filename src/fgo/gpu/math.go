// Copyright 2027 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"internal/abi"
	"math"
	"unsafe"
)

// The math functions below are the GPU's built-in functions. In GPU code
// the compiler lowers each call to the backend's own instruction or
// function; on the CPU they compute the same values in Go, so helpers
// that call them can be tested there. Those that take a FloatOrVec work
// on float32 and, component by component, on float32 vectors. An untyped
// constant argument whose default type does not fit, as in Sqrt(2),
// becomes a float32.

// FloatOrVec is float32 and the float32 vectors, which the math
// functions work on component by component.
type FloatOrVec interface {
	float32 | Vec2[float32] | Vec3[float32] | Vec4[float32]
}

// FloatVec is the float32 vectors.
type FloatVec interface {
	Vec2[float32] | Vec3[float32] | Vec4[float32]
}

// ScalarOrVec is the scalar types and the vectors of int32, uint32,
// float32, int and uint, which Abs, Min, Max and Clamp work on component
// by component.
type ScalarOrVec interface {
	Scalar |
		Vec2[int32] | Vec2[uint32] | Vec2[float32] | Vec2[int] | Vec2[uint] |
		Vec3[int32] | Vec3[uint32] | Vec3[float32] | Vec3[int] | Vec3[uint] |
		Vec4[int32] | Vec4[uint32] | Vec4[float32] | Vec4[int] | Vec4[uint]
}

// lanes returns the components of the scalar or vector *p, of type E.
func lanes[E, V any](p *V) []E {
	var e E
	return unsafe.Slice((*E)(unsafe.Pointer(p)), unsafe.Sizeof(*p)/unsafe.Sizeof(e))
}

// map1 applies f to each component of x.
func map1[V FloatOrVec](x V, f func(float32) float32) V {
	for i, c := range lanes[float32](&x) {
		lanes[float32](&x)[i] = f(c)
	}
	return x
}

// map2 applies f to the components of x and y pairwise.
func map2[V FloatOrVec](x, y V, f func(a, b float32) float32) V {
	ys := lanes[float32](&y)
	for i, c := range lanes[float32](&x) {
		lanes[float32](&x)[i] = f(c, ys[i])
	}
	return x
}

// map3 applies f to the components of x, y and z.
func map3[V FloatOrVec](x, y, z V, f func(a, b, c float32) float32) V {
	ys, zs := lanes[float32](&y), lanes[float32](&z)
	for i, c := range lanes[float32](&x) {
		lanes[float32](&x)[i] = f(c, ys[i], zs[i])
	}
	return x
}

func f32(f func(float64) float64) func(float32) float32 {
	return func(x float32) float32 { return float32(f(float64(x))) }
}

// Sqrt returns the square root of x.
func Sqrt[V FloatOrVec](x V) V { return map1(x, f32(math.Sqrt)) }

// InverseSqrt returns 1/Sqrt(x).
func InverseSqrt[V FloatOrVec](x V) V {
	return map1(x, func(x float32) float32 { return float32(1 / math.Sqrt(float64(x))) })
}

// Floor returns the greatest integer value not greater than x.
func Floor[V FloatOrVec](x V) V { return map1(x, f32(math.Floor)) }

// Ceil returns the least integer value not less than x.
func Ceil[V FloatOrVec](x V) V { return map1(x, f32(math.Ceil)) }

// Trunc returns the integer value of x, rounded towards zero.
func Trunc[V FloatOrVec](x V) V { return map1(x, f32(math.Trunc)) }

// Round returns x rounded to the nearest integer value, halves to even.
func Round[V FloatOrVec](x V) V { return map1(x, f32(math.RoundToEven)) }

// Fract returns x - Floor(x), which is in [0, 1) also for negative x.
func Fract[V FloatOrVec](x V) V {
	return map1(x, func(x float32) float32 { return x - float32(math.Floor(float64(x))) })
}

// Mod returns x - y*Floor(x/y), which has the sign of y, unlike Go's %
// and math.Mod.
func Mod[V FloatOrVec](x, y V) V {
	return map2(x, y, func(x, y float32) float32 { return x - y*float32(math.Floor(float64(x/y))) })
}

// Sign returns 1 for positive x, -1 for negative x and 0 for 0.
func Sign[V FloatOrVec](x V) V {
	return map1(x, func(x float32) float32 {
		switch {
		case x > 0:
			return 1
		case x < 0:
			return -1
		}
		return x
	})
}

// Step returns 0 where x is less than edge, else 1.
func Step[V FloatOrVec](edge, x V) V {
	return map2(edge, x, func(edge, x float32) float32 {
		if x < edge {
			return 0
		}
		return 1
	})
}

// Smoothstep returns t*t*(3-2*t) with t = Clamp((x-a)/(b-a), 0, 1): a
// smooth step from 0 at a to 1 at b. Unlike the GPU languages' own
// smoothstep, it is defined for a > b too, where it falls from 1 to 0.
func Smoothstep[V FloatOrVec](a, b, x V) V {
	return map3(a, b, x, func(a, b, x float32) float32 {
		t := min(max((x-a)/(b-a), 0), 1)
		return t * t * (3 - 2*t)
	})
}

// Sin returns the sine of x radians.
func Sin[V FloatOrVec](x V) V { return map1(x, f32(math.Sin)) }

// Cos returns the cosine of x radians.
func Cos[V FloatOrVec](x V) V { return map1(x, f32(math.Cos)) }

// Tan returns the tangent of x radians.
func Tan[V FloatOrVec](x V) V { return map1(x, f32(math.Tan)) }

// Asin returns the arcsine of x, in radians.
func Asin[V FloatOrVec](x V) V { return map1(x, f32(math.Asin)) }

// Acos returns the arccosine of x, in radians.
func Acos[V FloatOrVec](x V) V { return map1(x, f32(math.Acos)) }

// Atan returns the arctangent of x, in radians.
func Atan[V FloatOrVec](x V) V { return map1(x, f32(math.Atan)) }

// Atan2 returns the arctangent of y/x, using the signs of both to
// determine the quadrant, as math.Atan2 does.
func Atan2[V FloatOrVec](y, x V) V {
	return map2(y, x, func(y, x float32) float32 { return float32(math.Atan2(float64(y), float64(x))) })
}

// Sinh returns the hyperbolic sine of x.
func Sinh[V FloatOrVec](x V) V { return map1(x, f32(math.Sinh)) }

// Cosh returns the hyperbolic cosine of x.
func Cosh[V FloatOrVec](x V) V { return map1(x, f32(math.Cosh)) }

// Tanh returns the hyperbolic tangent of x.
func Tanh[V FloatOrVec](x V) V { return map1(x, f32(math.Tanh)) }

// Exp returns e**x.
func Exp[V FloatOrVec](x V) V { return map1(x, f32(math.Exp)) }

// Exp2 returns 2**x.
func Exp2[V FloatOrVec](x V) V { return map1(x, f32(math.Exp2)) }

// Log returns the natural logarithm of x.
func Log[V FloatOrVec](x V) V { return map1(x, f32(math.Log)) }

// Log2 returns the binary logarithm of x.
func Log2[V FloatOrVec](x V) V { return map1(x, f32(math.Log2)) }

// Pow returns x**y.
func Pow[V FloatOrVec](x, y V) V {
	return map2(x, y, func(x, y float32) float32 { return float32(math.Pow(float64(x), float64(y))) })
}

// Mix returns the linear blend of x and y: x*(1-t) + y*t.
func Mix[V FloatOrVec](x, y V, t float32) V {
	return map2(x, y, func(x, y float32) float32 { return x*(1-t) + y*t })
}

// Float32bits returns the IEEE 754 binary representation of x, as
// math.Float32bits does.
func Float32bits(x float32) uint32 { return math.Float32bits(x) }

// Float32frombits returns the float32 whose IEEE 754 binary
// representation is b, as math.Float32frombits does.
func Float32frombits(b uint32) float32 { return math.Float32frombits(b) }

func dot[V FloatVec](v, w V) float32 {
	var s float32
	ws := lanes[float32](&w)
	for i, c := range lanes[float32](&v) {
		s += c * ws[i]
	}
	return s
}

// Length returns the Euclidean length of v.
func Length[V FloatVec](v V) float32 { return Sqrt(dot(v, v)) }

// Distance returns the Euclidean distance between a and b, the length of
// a-b.
func Distance[V FloatVec](a, b V) float32 {
	return Length(map2(a, b, func(a, b float32) float32 { return a - b }))
}

// Normalize returns v scaled to length 1.
func Normalize[V FloatVec](v V) V {
	l := Length(v)
	return map1(v, func(c float32) float32 { return c * (1 / l) })
}

// Reflect returns the direction v reflects to from a surface with the
// normal n, v - 2*Dot(n, v)*n. n should have length 1.
func Reflect[V FloatVec](v, n V) V {
	d := 2 * dot(n, v)
	return map2(v, n, func(v, n float32) float32 { return v - d*n })
}

// Cross returns the cross product of v and w.
func Cross(v, w Vec3[float32]) Vec3[float32] {
	return Vec3[float32]{v.Y*w.Z - v.Z*w.Y, v.Z*w.X - v.X*w.Z, v.X*w.Y - v.Y*w.X}
}

// elemKind returns the kind of the components of a scalar or vector of
// type V.
func elemKind[V any]() abi.Kind {
	t := abi.TypeFor[V]()
	if st := t.StructType(); st != nil {
		return st.Fields[0].Typ.Kind()
	}
	return t.Kind()
}

// numOp applies op to the components of x, y and z (y and z may be nil),
// instantiated for the component type of V.
func numOp[V ScalarOrVec](op byte, x, y, z *V) {
	switch elemKind[V]() {
	case abi.Int32:
		laneOp[int32](op, x, y, z)
	case abi.Uint32:
		laneOp[uint32](op, x, y, z)
	case abi.Float32:
		laneOp[float32](op, x, y, z)
	case abi.Int:
		laneOp[int](op, x, y, z)
	case abi.Uint:
		laneOp[uint](op, x, y, z)
	}
}

func laneOp[E int32 | uint32 | float32 | int | uint, V any](op byte, x, y, z *V) {
	xs := lanes[E](x)
	var ys, zs []E
	if y != nil {
		ys = lanes[E](y)
	}
	if z != nil {
		zs = lanes[E](z)
	}
	for i, c := range xs {
		switch op {
		case 'a':
			if c < 0 {
				xs[i] = -c
			}
		case '<':
			xs[i] = min(c, ys[i])
		case '>':
			xs[i] = max(c, ys[i])
		case 'c':
			xs[i] = min(max(c, ys[i]), zs[i])
		}
	}
}

// Abs returns the absolute value of x.
func Abs[V ScalarOrVec](x V) V {
	numOp('a', &x, nil, nil)
	return x
}

// Min returns the smaller of x and y.
func Min[V ScalarOrVec](x, y V) V {
	numOp('<', &x, &y, nil)
	return x
}

// Max returns the larger of x and y.
func Max[V ScalarOrVec](x, y V) V {
	numOp('>', &x, &y, nil)
	return x
}

// Clamp returns x limited to the range [lo, hi].
func Clamp[V ScalarOrVec](x, lo, hi V) V {
	numOp('c', &x, &lo, &hi)
	return x
}
