// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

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

// Mat2 is a 2x2 float32 matrix, stored by columns.
//
// In ForGo code, m * v is m.MulVec(v) for a matrix and a float32 vector
// of its size, and m * n is m.Mul(n) for two matrices of the same size;
// v * m is a compile error. The same holds for Mat3 and Mat4.
type Mat2 struct{ Cols [2]Vec2[float32] }

// Mat3 is a 3x3 float32 matrix, stored by columns. On the GPU each column
// starts at a multiple of 16 bytes, so a Mat3 takes 48 bytes there but 36
// in Go. Uniform blocks and kernel parameters are copied column by
// column, which hides the difference; a gpu.Buffer of Mat3, or of a
// struct holding one, is a compile error.
type Mat3 struct{ Cols [3]Vec3[float32] }

// Mat4 is a 4x4 float32 matrix, stored by columns.
type Mat4 struct{ Cols [4]Vec4[float32] }

// Mat is the set of matrix types.
type Mat interface{ Mat2 | Mat3 | Mat4 }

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

// MulVec returns the product of m and the column vector v.
func (m Mat2) MulVec(v Vec2[float32]) Vec2[float32] {
	return m.Cols[0].Scale(v.X).Add(m.Cols[1].Scale(v.Y))
}

// Mul returns the matrix product m*n.
func (m Mat2) Mul(n Mat2) Mat2 {
	var r Mat2
	for i := range 2 {
		r.Cols[i] = m.MulVec(n.Cols[i])
	}
	return r
}

// MulVec returns the product of m and the column vector v.
func (m Mat3) MulVec(v Vec3[float32]) Vec3[float32] {
	return m.Cols[0].Scale(v.X).Add(m.Cols[1].Scale(v.Y)).Add(m.Cols[2].Scale(v.Z))
}

// Mul returns the matrix product m*n.
func (m Mat3) Mul(n Mat3) Mat3 {
	var r Mat3
	for i := range 3 {
		r.Cols[i] = m.MulVec(n.Cols[i])
	}
	return r
}

// matrix is a matrix of any size as a slice of columns: a[c][r] is the
// element in column c and row r.
type matrix [][]float32

func toMatrix[M Mat](m M) matrix {
	switch m := any(m).(type) {
	case Mat2:
		return matrix{{m.Cols[0].X, m.Cols[0].Y}, {m.Cols[1].X, m.Cols[1].Y}}
	case Mat3:
		var a matrix
		for _, c := range m.Cols {
			a = append(a, []float32{c.X, c.Y, c.Z})
		}
		return a
	case Mat4:
		var a matrix
		for _, c := range m.Cols {
			a = append(a, []float32{c.X, c.Y, c.Z, c.W})
		}
		return a
	}
	return nil
}

func fromMatrix[M Mat](a matrix) M {
	var m M
	switch p := any(&m).(type) {
	case *Mat2:
		for i := range p.Cols {
			p.Cols[i] = Vec2[float32]{a[i][0], a[i][1]}
		}
	case *Mat3:
		for i := range p.Cols {
			p.Cols[i] = Vec3[float32]{a[i][0], a[i][1], a[i][2]}
		}
	case *Mat4:
		for i := range p.Cols {
			p.Cols[i] = Vec4[float32]{a[i][0], a[i][1], a[i][2], a[i][3]}
		}
	}
	return m
}

// Transpose returns the transpose of m.
func Transpose[M Mat](m M) M {
	a := toMatrix(m)
	t := make(matrix, len(a))
	for c := range a {
		t[c] = make([]float32, len(a))
		for r := range a {
			t[c][r] = a[r][c]
		}
	}
	return fromMatrix[M](t)
}

// minor returns the determinant of a with the rows and columns in the
// bit sets rows and cols left out, expanding along its first remaining
// column.
func (a matrix) minor(rows, cols uint) float32 {
	c := 0
	for cols&(1<<c) != 0 {
		c++
	}
	if c == len(a) {
		return 1
	}
	var det float32
	sign := float32(1)
	for r := range a {
		if rows&(1<<r) != 0 {
			continue
		}
		det += sign * a[c][r] * a.minor(rows|1<<r, cols|1<<c)
		sign = -sign
	}
	return det
}

// Determinant returns the determinant of m.
func Determinant[M Mat](m M) float32 { return toMatrix(m).minor(0, 0) }

// Inverse returns the inverse of m. The result for a matrix without an
// inverse, whose determinant is 0, is not defined.
func Inverse[M Mat](m M) M {
	a := toMatrix(m)
	inv := 1 / a.minor(0, 0)
	r := make(matrix, len(a))
	for c := range a {
		r[c] = make([]float32, len(a))
		for row := range a {
			// The adjugate is the transpose of the cofactor matrix.
			cof := a.minor(1<<c, 1<<row)
			if (row+c)%2 != 0 {
				cof = -cof
			}
			r[c][row] = cof * inv
		}
	}
	return fromMatrix[M](r)
}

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
// filtered as s says. Only fragment shaders can call it. It picks the
// mip level from how uv changes between neighboring fragments, so call
// it only where control flow is uniform: not after a return, or inside
// an if or a loop, that depends on the varyings, FragCoord, or data read
// from a Buffer or with Sample. Uniform structs and constants are
// uniform. The compiler reports a Sample, called directly or through
// helpers, that is not in uniform control flow, following WGSL's
// uniformity rules; sample before the condition and use the result in
// it instead.
func Sample(t Texture2D, s Sampler, uv Vec2[float32]) Vec4[float32] { return Vec4[float32]{} }

// Discarded is the value Discard panics with when GPU code runs as plain
// Go, on the CPU or in a test, so that a test can see that a fragment
// shader dropped its fragment:
//
//	defer func() {
//		if _, ok := recover().(gpu.Discarded); ok { ... }
//	}()
type Discarded struct{}

func (Discarded) Error() string { return "gpu: fragment discarded" }

// Discard drops the fragment a fragment shader is shading: it writes no
// color and no depth. Only fragment shaders, and the functions they call,
// can call it.
//
// Discard is not a return. Whether code after it runs depends on the
// backend: on WebGPU and Metal the invocation goes on as a helper
// invocation, so derivatives its neighbors take stay defined, and on
// Vulkan and OpenGL it stops. Either way, nothing it writes after Discard
// takes effect, so write no buffers after it and do not rely on the code
// after it running. The function still needs its return statements.
//
// On the Vulkan and OpenGL backends the invocations that discard stop, so
// a Discard in non-uniform control flow makes the control flow after it
// non-uniform for the compiler's check of derivatives (see Dpdx) and of
// Sample.
//
// In Go code, on the CPU, Discard panics with a Discarded value.
func Discard() { panic(Discarded{}) }

// Dpdx returns the partial derivative of x with respect to the window's
// x coordinate: how much x changes from this fragment to the next one to
// the right, computed from neighboring invocations of the fragment
// shader. Dpdy is the same along y, and Fwidth returns
// Abs(Dpdx(x)) + Abs(Dpdy(x)), component-wise for vectors.
//
// They can only be called from fragment shaders, and the functions they
// call, and only in uniform control flow: not inside an if or a for
// loop, or after a return or a Discard, whose condition depends on the
// varyings, FragCoord, data read from a Buffer, a Sample, or anything
// computed from them. The compiler checks this, through helper functions
// too, with WGSL's uniformity rules, which WebGPU enforces and which on
// other backends keep the neighbors' values defined.
//
// The window's y axis points down, as in FragCoord, on every backend: the
// GLSL and GLSL ES backends negate OpenGL's dFdy, whose y axis points
// up.
//
// In Go code, on the CPU, they return 0.
func Dpdx[T FloatOrVec](x T) T {
	var zero T
	return zero
}

// Dpdy returns the partial derivative of x with respect to the window's
// y coordinate, which points down. See Dpdx.
func Dpdy[T FloatOrVec](x T) T {
	var zero T
	return zero
}

// Fwidth returns Abs(Dpdx(x)) + Abs(Dpdy(x)), component-wise: roughly how
// much x changes from one pixel to the next. See Dpdx.
func Fwidth[T FloatOrVec](x T) T {
	var zero T
	return zero
}
