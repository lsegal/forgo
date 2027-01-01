// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import "math"

// Scalar is the set of element types GPU code computes with. Go's int
// and uint are 32 bits wide in GPU code.
type Scalar interface {
	~int32 | ~uint32 | ~float32 | ~int | ~uint
}

// Float is the set of floating-point element types.
type Float interface{ ~float32 }

// Buffer is a GPU storage buffer of T: a parameter of a kernel or shader
// that indexes device memory. It is its own type, not a host []T, so a
// host slice must be converted to it explicitly (gpu.Buffer[float32](s))
// before it is passed to a GPU function. Its elements must have the same
// memory layout on the host and the GPU; the compiler reports element
// types whose layouts differ (Vec3 elements, for one).
//
// On the host, a Buffer's elements live in Go memory. Launching a kernel
// copies each buffer to the device and copies the results back.
type Buffer[T any] []T

// NewBuffer returns a new, zeroed buffer of n elements.
func NewBuffer[T any](n int) Buffer[T] { return make(Buffer[T], n) }

// Shared is a value of type T in workgroup-shared memory: every
// invocation of a workgroup sees the same V, which makes it the place to
// exchange data between invocations around a Barrier (reductions,
// tiling). It can only be the type of a variable declared with var, and
// no initializer, in the top-level block of a //fgo:kernel function, and
// that variable can only be used through V:
//
//	//fgo:kernel workgroup(256)
//	func sum(out, in gpu.Buffer[float32]) {
//		var tile gpu.Shared[[256]float32]
//		lid := gpu.LocalInvocationID.X
//		tile.V[lid] = in[gpu.GlobalInvocationID.X]
//		gpu.Barrier()
//		...
//	}
//
// T can be any type a GPU variable can hold. The compiler lowers the
// variable to the Workgroup storage class in SPIR-V, threadgroup memory
// in MSL, a shared variable in GLSL and var<workgroup> in WGSL, and
// limits a kernel's shared variables to 16384 bytes in total, the
// smallest limit the backends guarantee. Unlike a Go variable, V starts
// out undefined on most devices: write it before reading it. The CPU
// device refuses kernels that use shared memory.
type Shared[T any] struct{ V T }

//go:generate go run mkswizzle.go

// Vec2 is a two-component vector.
//
// In ForGo code, vectors have operators as well as methods: + - * / work
// on two vectors of the same type component by component, and on a
// vector and a number of its element type in either order (v*2 is
// v.Scale(2)); % & | ^ &^ << >> work the same way on vectors of an
// integer element type, whose shift counts can also be any integer; and
// unary - negates a vector and unary ^ complements an integer one.
// Operands of different vector sizes or element types are a compile
// error. Swizzle methods such as v.YX() read components as a new vector,
// Convert2, Convert3 and Convert4 convert the element type, and Splat2,
// Splat3 and Splat4 make a vector from one number. GPU code lowers all of
// them to the shading languages' own vector operations; elsewhere they
// work part by part, with Go's usual arithmetic.
type Vec2[T Scalar] struct{ X, Y T }

// Vec3 is a three-component vector.
type Vec3[T Scalar] struct{ X, Y, Z T }

// Vec4 is a four-component vector.
type Vec4[T Scalar] struct{ X, Y, Z, W T }

// Mat4 is a 4x4 float32 matrix, stored by columns. In ForGo code, m * v
// is m.MulVec(v) for a Vec4[float32] v, and m * n is m.Mul(n); v * m is a
// compile error.
type Mat4 struct{ Cols [4]Vec4[float32] }

// Texture2D is a two-dimensional texture of RGBA texels, sampled with
// Sample, which reads them as float32 components. It can only be a
// parameter of a GPU function. Host code makes one with NewTexture2D;
// the zero Texture2D holds no texture.
type Texture2D struct {
	_   [0]func()
	tex *texture
}

// Sampler holds the filtering and addressing state used by Sample. It can
// only be a parameter of a GPU function. The zero Sampler reads the
// nearest texel and clamps coordinates to the texture's edges.
type Sampler struct {
	_ [0]func()
	// Filter is how texels are filtered, both when the texture is
	// magnified and when it is minified.
	Filter Filter
	// Address is what is read outside [0, 1], along both axes.
	Address AddressMode
}

// Built-in inputs of GPU functions. They hold the current invocation's
// values while a GPU function runs, and are read-only in GPU code.
var (
	// GlobalInvocationID is a compute kernel invocation's index in the
	// whole launch.
	GlobalInvocationID Vec3[uint32]
	// LocalInvocationID is its index within its workgroup.
	LocalInvocationID Vec3[uint32]
	// WorkgroupID is the index of its workgroup in the launch.
	WorkgroupID Vec3[uint32]
	// VertexIndex is the index of the vertex a vertex shader is
	// processing.
	VertexIndex uint32
	// FragCoord is the window-space position of the fragment a fragment
	// shader is shading.
	FragCoord Vec4[float32]
)

// Add returns the component-wise sum v+w.
func (v Vec2[T]) Add(w Vec2[T]) Vec2[T] { return Vec2[T]{v.X + w.X, v.Y + w.Y} }

// Sub returns the component-wise difference v-w.
func (v Vec2[T]) Sub(w Vec2[T]) Vec2[T] { return Vec2[T]{v.X - w.X, v.Y - w.Y} }

// Mul returns the component-wise product v*w.
func (v Vec2[T]) Mul(w Vec2[T]) Vec2[T] { return Vec2[T]{v.X * w.X, v.Y * w.Y} }

// Div returns the component-wise quotient v/w.
func (v Vec2[T]) Div(w Vec2[T]) Vec2[T] { return Vec2[T]{v.X / w.X, v.Y / w.Y} }

// Scale returns v with every component multiplied by s.
func (v Vec2[T]) Scale(s T) Vec2[T] { return Vec2[T]{v.X * s, v.Y * s} }

// Dot returns the dot product of v and w.
func (v Vec2[T]) Dot(w Vec2[T]) T { return v.X*w.X + v.Y*w.Y }

// Add returns the component-wise sum v+w.
func (v Vec3[T]) Add(w Vec3[T]) Vec3[T] { return Vec3[T]{v.X + w.X, v.Y + w.Y, v.Z + w.Z} }

// Sub returns the component-wise difference v-w.
func (v Vec3[T]) Sub(w Vec3[T]) Vec3[T] { return Vec3[T]{v.X - w.X, v.Y - w.Y, v.Z - w.Z} }

// Mul returns the component-wise product v*w.
func (v Vec3[T]) Mul(w Vec3[T]) Vec3[T] { return Vec3[T]{v.X * w.X, v.Y * w.Y, v.Z * w.Z} }

// Div returns the component-wise quotient v/w.
func (v Vec3[T]) Div(w Vec3[T]) Vec3[T] { return Vec3[T]{v.X / w.X, v.Y / w.Y, v.Z / w.Z} }

// Scale returns v with every component multiplied by s.
func (v Vec3[T]) Scale(s T) Vec3[T] { return Vec3[T]{v.X * s, v.Y * s, v.Z * s} }

// Dot returns the dot product of v and w.
func (v Vec3[T]) Dot(w Vec3[T]) T { return v.X*w.X + v.Y*w.Y + v.Z*w.Z }

// Add returns the component-wise sum v+w.
func (v Vec4[T]) Add(w Vec4[T]) Vec4[T] { return Vec4[T]{v.X + w.X, v.Y + w.Y, v.Z + w.Z, v.W + w.W} }

// Sub returns the component-wise difference v-w.
func (v Vec4[T]) Sub(w Vec4[T]) Vec4[T] { return Vec4[T]{v.X - w.X, v.Y - w.Y, v.Z - w.Z, v.W - w.W} }

// Mul returns the component-wise product v*w.
func (v Vec4[T]) Mul(w Vec4[T]) Vec4[T] { return Vec4[T]{v.X * w.X, v.Y * w.Y, v.Z * w.Z, v.W * w.W} }

// Div returns the component-wise quotient v/w.
func (v Vec4[T]) Div(w Vec4[T]) Vec4[T] { return Vec4[T]{v.X / w.X, v.Y / w.Y, v.Z / w.Z, v.W / w.W} }

// Scale returns v with every component multiplied by s.
func (v Vec4[T]) Scale(s T) Vec4[T] { return Vec4[T]{v.X * s, v.Y * s, v.Z * s, v.W * s} }

// Dot returns the dot product of v and w.
func (v Vec4[T]) Dot(w Vec4[T]) T { return v.X*w.X + v.Y*w.Y + v.Z*w.Z + v.W*w.W }

// Convert2 converts each component of v to T, as the Go conversion
// T(x) does: gpu.Convert2[float32](v) turns a Vec2[uint32] into a
// Vec2[float32].
func Convert2[T, U Scalar](v Vec2[U]) Vec2[T] { return Vec2[T]{T(v.X), T(v.Y)} }

// Convert3 converts each component of v to T, as the Go conversion
// T(x) does.
func Convert3[T, U Scalar](v Vec3[U]) Vec3[T] { return Vec3[T]{T(v.X), T(v.Y), T(v.Z)} }

// Convert4 converts each component of v to T, as the Go conversion
// T(x) does.
func Convert4[T, U Scalar](v Vec4[U]) Vec4[T] { return Vec4[T]{T(v.X), T(v.Y), T(v.Z), T(v.W)} }

// Splat2 returns the vector whose components are all s:
// gpu.Splat2[float32](1) is Vec2[float32]{1, 1}.
func Splat2[T Scalar](s T) Vec2[T] { return Vec2[T]{s, s} }

// Splat3 returns the vector whose components are all s.
func Splat3[T Scalar](s T) Vec3[T] { return Vec3[T]{s, s, s} }

// Splat4 returns the vector whose components are all s.
func Splat4[T Scalar](s T) Vec4[T] { return Vec4[T]{s, s, s, s} }

// MulVec returns the product of m and the column vector v.
func (m Mat4) MulVec(v Vec4[float32]) Vec4[float32] {
	return m.Cols[0].Scale(v.X).Add(m.Cols[1].Scale(v.Y)).Add(m.Cols[2].Scale(v.Z)).Add(m.Cols[3].Scale(v.W))
}

// Mul returns the matrix product m*n.
func (m Mat4) Mul(n Mat4) Mat4 {
	var r Mat4
	for i := range 4 {
		r.Cols[i] = m.MulVec(n.Cols[i])
	}
	return r
}

// Length returns the Euclidean length of v.
func Length[V Vec2[float32] | Vec3[float32] | Vec4[float32]](v V) float32 {
	switch v := any(v).(type) {
	case Vec2[float32]:
		return Sqrt(v.Dot(v))
	case Vec3[float32]:
		return Sqrt(v.Dot(v))
	case Vec4[float32]:
		return Sqrt(v.Dot(v))
	}
	return 0
}

// Normalize returns v scaled to length 1.
func Normalize[V Vec2[float32] | Vec3[float32] | Vec4[float32]](v V) V {
	l := Length(v)
	switch w := any(v).(type) {
	case Vec2[float32]:
		return any(w.Scale(1 / l)).(V)
	case Vec3[float32]:
		return any(w.Scale(1 / l)).(V)
	case Vec4[float32]:
		return any(w.Scale(1 / l)).(V)
	}
	return v
}

// Cross returns the cross product of v and w.
func Cross(v, w Vec3[float32]) Vec3[float32] {
	return Vec3[float32]{v.Y*w.Z - v.Z*w.Y, v.Z*w.X - v.X*w.Z, v.X*w.Y - v.Y*w.X}
}

// Sqrt returns the square root of x.
func Sqrt(x float32) float32 { return float32(math.Sqrt(float64(x))) }

// Abs returns the absolute value of x.
func Abs[T Scalar](x T) T {
	if x < 0 {
		return -x
	}
	return x
}

// Min returns the smaller of x and y.
func Min[T Scalar](x, y T) T { return min(x, y) }

// Max returns the larger of x and y.
func Max[T Scalar](x, y T) T { return max(x, y) }

// Clamp returns x limited to the range [lo, hi].
func Clamp[T Scalar](x, lo, hi T) T { return min(max(x, lo), hi) }

// Floor returns the greatest integer value not greater than x.
func Floor(x float32) float32 { return float32(math.Floor(float64(x))) }

// Ceil returns the least integer value not less than x.
func Ceil(x float32) float32 { return float32(math.Ceil(float64(x))) }

// Sin returns the sine of x radians.
func Sin(x float32) float32 { return float32(math.Sin(float64(x))) }

// Cos returns the cosine of x radians.
func Cos(x float32) float32 { return float32(math.Cos(float64(x))) }

// Exp returns e**x.
func Exp(x float32) float32 { return float32(math.Exp(float64(x))) }

// Log returns the natural logarithm of x.
func Log(x float32) float32 { return float32(math.Log(float64(x))) }

// Pow returns x**y.
func Pow(x, y float32) float32 { return float32(math.Pow(float64(x), float64(y))) }

// Mix returns the linear blend of x and y: x*(1-t) + y*t.
func Mix(x, y, t float32) float32 { return x*(1-t) + y*t }

// AtomicAdd adds v to b[i] atomically and returns the old value.
func AtomicAdd[T ~int32 | ~uint32](b Buffer[T], i uint32, v T) T {
	old := b[i]
	b[i] += v
	return old
}

// Barrier waits until every invocation of the workgroup reaches it, and
// makes their earlier memory writes, to buffers and to Shared variables,
// visible to each other. Every invocation of the workgroup must reach the
// same Barrier, so call it only where control flow is uniform: not after
// a return, or inside an if or a loop, that depends on the invocation's
// ID or on data it reads. The compiler reports a Barrier, called
// directly or through helpers, that is not in uniform control flow,
// following WGSL's uniformity rules. The CPU device runs
// invocations one at a time and refuses kernels that call it.
func Barrier() {}

// Sample returns the texel of t at the normalized coordinates uv,
// filtered as s says. Only fragment shaders can call it.
func Sample(t Texture2D, s Sampler, uv Vec2[float32]) Vec4[float32] { return Vec4[float32]{} }
