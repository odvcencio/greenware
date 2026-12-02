package build

import (
	"errors"
	"fmt"
	"math"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// SDFKind names an implicit solid primitive or CSG combinator.
type SDFKind int

const (
	SDFBox SDFKind = iota
	SDFSphere
	SDFCylinder
	SDFCapsule
	SDFTorus
	SDFCone
	SDFEllipsoid
	SDFPlane
	SDFUnion
	SDFSubtract
	SDFIntersect
	SDFSmoothUnion
	SDFSmoothSubtract
	SDFSmoothIntersect
	SDFShell
	SDFRound
)

// SDFNode is one node in a composable deterministic signed distance field tree.
// Negative values are inside the solid; zero is the surface; positive is outside.
type SDFNode struct {
	Kind SDFKind

	// Transform for primitive nodes: local = InvRot * (p - Centre).
	Centre mesh.Vec3
	Axis   Axis

	// Primitive dimensions.
	Size        mesh.Vec3 // SDFBox (full extent) or SDFEllipsoid (radii)
	Radius      float64   // SDFSphere, SDFCylinder, SDFCapsule, SDFCone (bottom)
	TopRadius   float64   // SDFCone (optional top radius)
	Height      float64   // SDFCylinder, SDFCapsule (total height), SDFCone
	MajorRadius float64   // SDFTorus
	MinorRadius float64   // SDFTorus
	Normal      mesh.Vec3 // SDFPlane unit normal
	Offset      float64   // SDFPlane offset along normal

	// Operation parameters.
	Smooth    float64   // smooth blend radius k (for smooth_* ops)
	Thickness float64   // shell wall thickness (for SDFShell)
	Round     float64   // rounding radius (for SDFRound or rounded SDFBox)
	Children  []SDFNode // operands for combinators & modifiers
}

// SDFParams configures deterministic Surface Nets extraction of an SDF tree.
type SDFParams struct {
	Root       SDFNode
	Centre     mesh.Vec3
	Resolution int         // voxel cells along the longest axis (8..128, default 32)
	BoundsMin  *mesh.Vec3  // optional explicit domain min; auto-derived when nil
	BoundsMax  *mesh.Vec3  // optional explicit domain max; auto-derived when nil
	Cancel     func() bool // optional cancellation hook checked per Z-slice
}

// Eval evaluates the signed distance at world point p deterministically.
func (n *SDFNode) Eval(p mesh.Vec3) float64 {
	// Transform p into node's local frame when Centre or Axis is set.
	// This applies uniformly to both combinators (nested sdf blocks with `at`)
	// and primitives.
	q := p
	if n.Centre != (mesh.Vec3{}) {
		q = mesh.Sub(q, n.Centre)
	}
	if n.Axis != AxisY {
		q = invAxisFrame(n.Axis, q)
	}

	switch n.Kind {
	case SDFUnion:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(q)
		for i := 1; i < len(n.Children); i++ {
			v := n.Children[i].Eval(q)
			if v < d {
				d = v
			}
		}
		return d

	case SDFSubtract:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(q)
		for i := 1; i < len(n.Children); i++ {
			v := -n.Children[i].Eval(q)
			if v > d {
				d = v
			}
		}
		return d

	case SDFIntersect:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(q)
		for i := 1; i < len(n.Children); i++ {
			v := n.Children[i].Eval(q)
			if v > d {
				d = v
			}
		}
		return d

	case SDFSmoothUnion:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(q)
		for i := 1; i < len(n.Children); i++ {
			d = sminPoly(d, n.Children[i].Eval(q), n.Smooth)
		}
		return d

	case SDFSmoothSubtract:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(q)
		for i := 1; i < len(n.Children); i++ {
			d = smaxPoly(d, -n.Children[i].Eval(q), n.Smooth)
		}
		return d

	case SDFSmoothIntersect:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(q)
		for i := 1; i < len(n.Children); i++ {
			d = smaxPoly(d, n.Children[i].Eval(q), n.Smooth)
		}
		return d

	case SDFShell:
		if len(n.Children) == 0 {
			return 1e9
		}
		return math.Abs(n.Children[0].Eval(q)) - n.Thickness/2.0

	case SDFRound:
		if len(n.Children) == 0 {
			return 1e9
		}
		return n.Children[0].Eval(q) - n.Round
	}

	switch n.Kind {
	case SDFSphere:
		return vecLen(q) - n.Radius

	case SDFBox:
		hx := n.Size[0]/2.0 - n.Round
		hy := n.Size[1]/2.0 - n.Round
		hz := n.Size[2]/2.0 - n.Round
		if hx < 0 {
			hx = 0
		}
		if hy < 0 {
			hy = 0
		}
		if hz < 0 {
			hz = 0
		}
		dx := math.Abs(q[0]) - hx
		dy := math.Abs(q[1]) - hy
		dz := math.Abs(q[2]) - hz
		ox, oy, oz := max(dx, 0), max(dy, 0), max(dz, 0)
		outside := det.Sqrt(float64(ox*ox) + float64(oy*oy) + float64(oz*oz))
		inside := min(max(dx, max(dy, dz)), 0)
		return outside + inside - n.Round

	case SDFCylinder:
		r := det.Sqrt(float64(q[0]*q[0]) + float64(q[2]*q[2]))
		dr := r - n.Radius
		dy := math.Abs(q[1]) - n.Height/2.0
		ox, oy := max(dr, 0), max(dy, 0)
		return det.Sqrt(float64(ox*ox)+float64(oy*oy)) + min(max(dr, dy), 0)

	case SDFCapsule:
		straight := n.Height - float64(2*n.Radius)
		if straight < 0 {
			straight = 0
		}
		halfS := straight / 2.0
		cy := q[1]
		if cy < -halfS {
			cy = -halfS
		} else if cy > halfS {
			cy = halfS
		}
		dy := q[1] - cy
		return det.Sqrt(float64(q[0]*q[0])+float64(dy*dy)+float64(q[2]*q[2])) - n.Radius

	case SDFTorus:
		rXZ := det.Sqrt(float64(q[0]*q[0]) + float64(q[2]*q[2]))
		dr := rXZ - n.MajorRadius
		return det.Sqrt(float64(dr*dr)+float64(q[1]*q[1])) - n.MinorRadius

	case SDFCone:
		// Exact capped cone/frustum SDF (IQ).
		h := n.Height / 2.0
		r1 := n.Radius
		r2 := n.TopRadius
		rxz := det.Sqrt(float64(q[0]*q[0]) + float64(q[2]*q[2]))
		k1x, k1y := r2, h
		k2x, k2y := r2-r1, float64(2*h)
		caX := rxz - min(rxz, selectF(q[1] < 0, r1, r2))
		caY := math.Abs(q[1]) - h
		k2Dot := float64(k2x*k2x) + float64(k2y*k2y)
		t := 0.0
		if k2Dot > 1e-18 {
			t = (float64((k1x-rxz)*k2x) + float64((k1y-q[1])*k2y)) / k2Dot
			if t < 0 {
				t = 0
			} else if t > 1 {
				t = 1
			}
		}
		cbX := rxz - k1x + float64(k2x*t)
		cbY := q[1] - k1y + float64(k2y*t)
		s := 1.0
		if cbX < 0 && caY < 0 {
			s = -1.0
		}
		da := float64(caX*caX) + float64(caY*caY)
		db := float64(cbX*cbX) + float64(cbY*cbY)
		return float64(s * det.Sqrt(min(da, db)))

	case SDFEllipsoid:
		rx, ry, rz := max(n.Size[0], 1e-6), max(n.Size[1], 1e-6), max(n.Size[2], 1e-6)
		p0x, p0y, p0z := q[0]/rx, q[1]/ry, q[2]/rz
		k0 := det.Sqrt(float64(p0x*p0x) + float64(p0y*p0y) + float64(p0z*p0z))
		if k0 < 1e-12 {
			return -min(rx, min(ry, rz))
		}
		p1x, p1y, p1z := q[0]/float64(rx*rx), q[1]/float64(ry*ry), q[2]/float64(rz*rz)
		k1 := det.Sqrt(float64(p1x*p1x) + float64(p1y*p1y) + float64(p1z*p1z))
		return float64(k0*(k0-1.0)) / k1

	case SDFPlane:
		nm := n.Normal
		if vecLen(nm) < 1e-12 {
			nm = mesh.Vec3{0, 1, 0}
		} else {
			nm = mesh.Normalize(nm)
		}
		return mesh.Dot(q, nm) - n.Offset
	}
	return 1e9
}

func selectF(cond bool, a, b float64) float64 {
	if cond {
		return a
	}
	return b
}

func vecLen(v mesh.Vec3) float64 {
	return det.Sqrt(float64(v[0]*v[0]) + float64(v[1]*v[1]) + float64(v[2]*v[2]))
}

func invAxisFrame(a Axis, v mesh.Vec3) mesh.Vec3 {
	// Transpose of Axis.frame():
	// AxisX frame = {{0,1,0},{-1,0,0},{0,0,1}} -> T = {{0,-1,0},{1,0,0},{0,0,1}}
	// AxisZ frame = {{1,0,0},{0,0,-1},{0,1,0}} -> T = {{1,0,0},{0,0,1},{0,-1,0}}
	switch a {
	case AxisX:
		return mesh.Vec3{-v[1], v[0], v[2]}
	case AxisZ:
		return mesh.Vec3{v[0], v[2], -v[1]}
	}
	return v
}

// sminPoly is polynomial smooth minimum (C1 continuous, exact outside radius k).
func sminPoly(a, b, k float64) float64 {
	if k <= 0 {
		return min(a, b)
	}
	h := max(k-math.Abs(a-b), 0.0) / k
	return min(a, b) - float64(float64(h*h)*float64(k*0.25))
}

func smaxPoly(a, b, k float64) float64 {
	return -sminPoly(-a, -b, k)
}

// Validate checks arity and geometric parameter constraints across an SDF tree.
func (n *SDFNode) Validate() error {
	switch n.Kind {
	case SDFUnion, SDFSubtract, SDFIntersect, SDFSmoothUnion, SDFSmoothSubtract, SDFSmoothIntersect:
		if len(n.Children) == 0 {
			return errors.New("build: SDF combinator requires at least one child")
		}
		if (n.Kind == SDFSmoothUnion || n.Kind == SDFSmoothSubtract || n.Kind == SDFSmoothIntersect) && n.Smooth < 0 {
			return fmt.Errorf("build: SDF smooth radius %g must be non-negative", n.Smooth)
		}
		for i := range n.Children {
			if err := n.Children[i].Validate(); err != nil {
				return err
			}
		}
		return nil
	case SDFShell:
		if len(n.Children) != 1 {
			return fmt.Errorf("build: SDF shell requires exactly 1 child, got %d", len(n.Children))
		}
		if !(n.Thickness > 0) {
			return fmt.Errorf("build: SDF shell thickness %g must be positive", n.Thickness)
		}
		return n.Children[0].Validate()
	case SDFRound:
		if len(n.Children) != 1 {
			return fmt.Errorf("build: SDF round requires exactly 1 child, got %d", len(n.Children))
		}
		if n.Round < 0 {
			return fmt.Errorf("build: SDF round radius %g must be non-negative", n.Round)
		}
		return n.Children[0].Validate()
	case SDFSphere:
		if !(n.Radius > 0) {
			return fmt.Errorf("build: SDF sphere radius %g must be positive", n.Radius)
		}
	case SDFBox:
		if !(n.Size[0] > 0 && n.Size[1] > 0 && n.Size[2] > 0) {
			return errors.New("build: SDF box size components must be positive")
		}
	case SDFCylinder:
		if !(n.Radius > 0 && n.Height > 0) {
			return errors.New("build: SDF cylinder radius and height must be positive")
		}
	case SDFCapsule:
		if !(n.Radius > 0) || !(n.Height >= float64(2*n.Radius)-1e-9) {
			return fmt.Errorf("build: SDF capsule height %g must be >= 2*radius (%g)", n.Height, float64(2*n.Radius))
		}
	case SDFTorus:
		if !(n.MajorRadius > 0 && n.MinorRadius > 0) {
			return errors.New("build: SDF torus radii must be positive")
		}
	case SDFCone:
		if !(n.Radius > 0 && n.Height > 0) || n.TopRadius < 0 {
			return errors.New("build: SDF cone requires positive radius/height and non-negative top_radius")
		}
	case SDFEllipsoid:
		if !(n.Size[0] > 0 && n.Size[1] > 0 && n.Size[2] > 0) {
			return errors.New("build: SDF ellipsoid radii must be positive")
		}
	case SDFPlane:
		return nil
	default:
		return fmt.Errorf("build: unknown SDF node kind %d", n.Kind)
	}
	return nil
}

func transformBounds(lo, hi mesh.Vec3, axis Axis, centre mesh.Vec3) (mesh.Vec3, mesh.Vec3) {
	if axis == AxisY {
		return mesh.Add(lo, centre), mesh.Add(hi, centre)
	}
	f := axis.frame()
	var nlo, nhi mesh.Vec3
	for i := 0; i < 8; i++ {
		c := mesh.Vec3{
			selectF(i&1 != 0, hi[0], lo[0]),
			selectF(i&2 != 0, hi[1], lo[1]),
			selectF(i&4 != 0, hi[2], lo[2]),
		}
		p := mesh.Add(f.MulVec(c), centre)
		if i == 0 {
			nlo, nhi = p, p
		} else {
			for a := 0; a < 3; a++ {
				if p[a] < nlo[a] {
					nlo[a] = p[a]
				}
				if p[a] > nhi[a] {
					nhi[a] = p[a]
				}
			}
		}
	}
	return nlo, nhi
}

// EstimateBounds computes a conservative AABB covering the SDF solid.
func (n *SDFNode) EstimateBounds() (lo, hi mesh.Vec3, ok bool) {
	switch n.Kind {
	case SDFUnion, SDFSmoothUnion:
		if len(n.Children) == 0 {
			return lo, hi, false
		}
		pad := max(0, n.Smooth)
		for i := range n.Children {
			clo, chi, cok := n.Children[i].EstimateBounds()
			// Union with any unbounded child (e.g. half-space plane) is unbounded.
			if !cok {
				return mesh.Vec3{}, mesh.Vec3{}, false
			}
			if !ok {
				lo, hi, ok = clo, chi, true
			} else {
				for a := 0; a < 3; a++ {
					lo[a] = min(lo[a], clo[a])
					hi[a] = max(hi[a], chi[a])
				}
			}
		}
		if ok && pad > 0 {
			for a := 0; a < 3; a++ {
				lo[a] -= pad
				hi[a] += pad
			}
		}
		if ok {
			lo, hi = transformBounds(lo, hi, n.Axis, n.Centre)
		}
		return lo, hi, ok

	case SDFSubtract, SDFSmoothSubtract:
		if len(n.Children) == 0 {
			return lo, hi, false
		}
		lo, hi, ok = n.Children[0].EstimateBounds()
		if ok && n.Smooth > 0 {
			for a := 0; a < 3; a++ {
				lo[a] -= n.Smooth
				hi[a] += n.Smooth
			}
		}
		if ok {
			lo, hi = transformBounds(lo, hi, n.Axis, n.Centre)
		}
		return lo, hi, ok

	case SDFIntersect, SDFSmoothIntersect:
		if len(n.Children) == 0 {
			return lo, hi, false
		}
		lo, hi, ok = n.Children[0].EstimateBounds()
		for i := 1; i < len(n.Children); i++ {
			clo, chi, cok := n.Children[i].EstimateBounds()
			if !cok {
				continue
			}
			if !ok {
				lo, hi, ok = clo, chi, true
			} else {
				for a := 0; a < 3; a++ {
					lo[a] = max(lo[a], clo[a])
					hi[a] = min(hi[a], chi[a])
				}
			}
		}
		if ok {
			lo, hi = transformBounds(lo, hi, n.Axis, n.Centre)
		}
		return lo, hi, ok

	case SDFShell:
		if len(n.Children) == 0 {
			return lo, hi, false
		}
		lo, hi, ok = n.Children[0].EstimateBounds()
		if ok {
			pad := n.Thickness / 2.0
			for a := 0; a < 3; a++ {
				lo[a] -= pad
				hi[a] += pad
			}
			lo, hi = transformBounds(lo, hi, n.Axis, n.Centre)
		}
		return lo, hi, ok

	case SDFRound:
		if len(n.Children) == 0 {
			return lo, hi, false
		}
		lo, hi, ok = n.Children[0].EstimateBounds()
		if ok {
			for a := 0; a < 3; a++ {
				lo[a] -= n.Round
				hi[a] += n.Round
			}
			lo, hi = transformBounds(lo, hi, n.Axis, n.Centre)
		}
		return lo, hi, ok

	case SDFPlane:
		return lo, hi, false
	}

	var ext mesh.Vec3
	switch n.Kind {
	case SDFSphere:
		ext = mesh.Vec3{n.Radius, n.Radius, n.Radius}
	case SDFBox:
		ext = mesh.Vec3{n.Size[0] / 2.0, n.Size[1] / 2.0, n.Size[2] / 2.0}
	case SDFCylinder, SDFCapsule:
		ext = mesh.Vec3{n.Radius, n.Height / 2.0, n.Radius}
	case SDFTorus:
		r := n.MajorRadius + n.MinorRadius
		ext = mesh.Vec3{r, n.MinorRadius, r}
	case SDFCone:
		r := max(n.Radius, n.TopRadius)
		ext = mesh.Vec3{r, n.Height / 2.0, r}
	case SDFEllipsoid:
		ext = n.Size
	default:
		return lo, hi, false
	}
	// Permute extents according to Axis.
	switch n.Axis {
	case AxisX:
		ext = mesh.Vec3{ext[1], ext[0], ext[2]}
	case AxisZ:
		ext = mesh.Vec3{ext[0], ext[2], ext[1]}
	}
	return mesh.Sub(n.Centre, ext), mesh.Add(n.Centre, ext), true
}

// BuildSDF polygonizes an SDFNode tree into a watertight, manifold *mesh.Mesh
// using deterministic cached-edge Hermite + Tikhonov-regularized 3x3 QEF Dual
// Contouring to preserve sharp CAD features while guaranteeing closure.
func BuildSDF(p SDFParams) (*mesh.Mesh, error) {
	if err := p.Root.Validate(); err != nil {
		return nil, err
	}
	res := p.Resolution
	if res == 0 {
		res = 32
	}
	if res < 6 || res > 160 {
		return nil, fmt.Errorf("build: SDF resolution %d must be in 6..160", res)
	}
	var lo, hi mesh.Vec3
	if p.BoundsMin != nil && p.BoundsMax != nil {
		lo, hi = *p.BoundsMin, *p.BoundsMax
	} else {
		var ok bool
		lo, hi, ok = p.Root.EstimateBounds()
		if !ok {
			return nil, errors.New("build: SDF has unbounded root; provide explicit bounds")
		}
	}
	span := mesh.Sub(hi, lo)
	maxSpan := max(span[0], max(span[1], span[2]))
	if !(maxSpan > 1e-9) {
		return nil, errors.New("build: SDF bounds have zero extent")
	}

	if p.BoundsMin != nil && p.BoundsMax != nil {
		// Clip explicitly bounded SDFs cleanly against the bounding box so
		// half-spaces and clipped solids always yield closed watertight manifolds.
		mid := mesh.Scale(mesh.Add(lo, hi), 0.5)
		half := mesh.Scale(mesh.Sub(hi, lo), 0.5)
		return extractSurfaceNetsCancel(func(pt mesh.Vec3) float64 {
			d := p.Root.Eval(pt)
			dx := math.Abs(pt[0]-mid[0]) - half[0]
			dy := math.Abs(pt[1]-mid[1]) - half[1]
			dz := math.Abs(pt[2]-mid[2]) - half[2]
			ox, oy, oz := max(dx, 0), max(dy, 0), max(dz, 0)
			boxD := det.Sqrt(float64(ox*ox)+float64(oy*oy)+float64(oz*oz)) + min(max(dx, max(dy, dz)), 0)
			if boxD > d {
				return boxD
			}
			return d
		}, lo, hi, res, p.Centre, p.Cancel)
	}
	return extractSurfaceNetsCancel(func(pt mesh.Vec3) float64 {
		return p.Root.Eval(pt)
	}, lo, hi, res, p.Centre, p.Cancel)
}

// solveSym3x3 solves A*x = b for a 3x3 symmetric positive-definite matrix A
// using deterministic Cholesky decomposition (no FMA fusion, cross-arch exact).
func solveSym3x3(a [3][3]float64, b [3]float64) ([3]float64, bool) {
	if !(a[0][0] > 1e-18) {
		return [3]float64{}, false
	}
	l00 := det.Sqrt(a[0][0])
	l10 := a[1][0] / l00
	l20 := a[2][0] / l00
	d1 := a[1][1] - float64(l10*l10)
	if !(d1 > 1e-18) {
		return [3]float64{}, false
	}
	l11 := det.Sqrt(d1)
	l21 := (a[2][1] - float64(l20*l10)) / l11
	d2 := a[2][2] - float64(l20*l20) - float64(l21*l21)
	if !(d2 > 1e-18) {
		return [3]float64{}, false
	}
	l22 := det.Sqrt(d2)

	// Forward substitution L * y = b.
	y0 := b[0] / l00
	y1 := (b[1] - float64(l10*y0)) / l11
	y2 := (b[2] - float64(l20*y0) - float64(l21*y1)) / l22

	// Backward substitution L^T * x = y.
	x2 := y2 / l22
	x1 := (y1 - float64(l21*x2)) / l11
	x0 := (y0 - float64(l10*x1) - float64(l20*x2)) / l00
	return [3]float64{x0, x1, x2}, true
}

// extractSurfaceNets runs deterministic 3D Dual Contouring (cached Hermite edge
// crossings + Tikhonov-regularized 3x3 QEF clamped inside each cell) over a
// padded regular grid around [lo, hi], guaranteeing a closed watertight
// 2-manifold surface while preserving crisp CAD creases and corners.
func extractSurfaceNets(eval func(mesh.Vec3) float64, lo, hi mesh.Vec3, res int, offset mesh.Vec3) (*mesh.Mesh, error) {
	return extractSurfaceNetsCancel(eval, lo, hi, res, offset, nil)
}

func extractSurfaceNetsCancel(eval func(mesh.Vec3) float64, lo, hi mesh.Vec3, res int, offset mesh.Vec3, cancel func() bool) (*mesh.Mesh, error) {
	span := mesh.Sub(hi, lo)
	maxSpan := max(span[0], max(span[1], span[2]))
	if !(maxSpan > 1e-9) || math.IsInf(maxSpan, 0) || math.IsNaN(maxSpan) {
		return nil, errors.New("build: SDF bounds are invalid")
	}
	h := maxSpan / float64(res)

	// Pad by 2.5 voxels on all sides with a deterministic sub-voxel irrational
	// phase shift so axis-aligned CAD faces never coincide with grid nodes.
	pad := float64(2.5 * h)
	minP := mesh.Vec3{
		lo[0] - pad - float64(0.1371*h),
		lo[1] - pad - float64(0.2193*h),
		lo[2] - pad - float64(0.3117*h),
	}
	maxP := mesh.Vec3{hi[0] + pad, hi[1] + pad, hi[2] + pad}

	fx := math.Ceil((maxP[0]-minP[0])/h) + 1
	fy := math.Ceil((maxP[1]-minP[1])/h) + 1
	fz := math.Ceil((maxP[2]-minP[2])/h) + 1
	const maxVoxels = int64(2500000)
	if fx > 4096 || fy > 4096 || fz > 4096 || math.IsNaN(fx) || math.IsNaN(fy) || math.IsNaN(fz) {
		return nil, errors.New("build: SDF grid dimensions overflow voxel limit")
	}
	nx, ny, nz := int(fx), int(fy), int(fz)
	if nx < 4 {
		nx = 4
	}
	if ny < 4 {
		ny = 4
	}
	if nz < 4 {
		nz = 4
	}
	if int64(nx)*int64(ny) > maxVoxels || int64(nx)*int64(ny)*int64(nz) > maxVoxels {
		return nil, fmt.Errorf("build: SDF grid %dx%dx%d exceeds voxel limit", nx, ny, nz)
	}

	gIdx := func(x, y, z int) int { return (z*ny+y)*nx + x }
	gPos := func(x, y, z int) mesh.Vec3 {
		return mesh.Vec3{
			minP[0] + float64(float64(x)*h),
			minP[1] + float64(float64(y)*h),
			minP[2] + float64(float64(z)*h),
		}
	}

	// Sample scalar field on grid vertices.
	vals := make([]float64, nx*ny*nz)
	for z := 0; z < nz; z++ {
		if cancel != nil && cancel() {
			return nil, errors.New("build: SDF evaluation cancelled")
		}
		for y := 0; y < ny; y++ {
			for x := 0; x < nx; x++ {
				vals[gIdx(x, y, z)] = eval(gPos(x, y, z))
			}
		}
	}

	// Sparse cache of Hermite zero-crossings (position + unit surface normal)
	// computed ONCE per sign-changing grid edge (O(surface) instead of O(volume)
	// memory — lookup-only map, never iterated so output is 100% deterministic).
	type hermiteCrossing struct {
		pos mesh.Vec3
		nrm mesh.Vec3
	}
	type edgeKey struct {
		axis    uint8
		x, y, z int32
	}
	gradEps := float64(0.05 * h)
	computeCrossing := func(pa, pb mesh.Vec3, va float64) hermiteCrossing {
		loP, hiP := pa, pb
		loV := va
		for it := 0; it < 8; it++ {
			mid := mesh.Scale(mesh.Add(loP, hiP), 0.5)
			mv := eval(mid)
			if (mv < 0) == (loV < 0) {
				loP, loV = mid, mv
			} else {
				hiP = mid
			}
		}
		zeroP := mesh.Scale(mesh.Add(loP, hiP), 0.5)
		gx := eval(mesh.Vec3{zeroP[0] + gradEps, zeroP[1], zeroP[2]}) - eval(mesh.Vec3{zeroP[0] - gradEps, zeroP[1], zeroP[2]})
		gy := eval(mesh.Vec3{zeroP[0], zeroP[1] + gradEps, zeroP[2]}) - eval(mesh.Vec3{zeroP[0], zeroP[1] - gradEps, zeroP[2]})
		gz := eval(mesh.Vec3{zeroP[0], zeroP[1], zeroP[2] + gradEps}) - eval(mesh.Vec3{zeroP[0], zeroP[1], zeroP[2] - gradEps})
		gl := det.Sqrt(float64(gx*gx) + float64(gy*gy) + float64(gz*gz))
		nrm := mesh.Vec3{0, 1, 0}
		if gl > 1e-14 {
			nrm = mesh.Vec3{gx / gl, gy / gl, gz / gl}
		}
		return hermiteCrossing{pos: zeroP, nrm: nrm}
	}

	cxN, cyN, czN := nx-1, ny-1, nz-1
	edgeCache := make(map[edgeKey]hermiteCrossing, 4096)
	getCrossing := func(axis uint8, x, y, z int) (hermiteCrossing, bool) {
		var va, vb float64
		var x2, y2, z2 int
		switch axis {
		case 0:
			x2, y2, z2 = x+1, y, z
		case 1:
			x2, y2, z2 = x, y+1, z
		default:
			x2, y2, z2 = x, y, z+1
		}
		va = vals[gIdx(x, y, z)]
		vb = vals[gIdx(x2, y2, z2)]
		if (va < 0) == (vb < 0) {
			return hermiteCrossing{}, false
		}
		ek := edgeKey{axis: axis, x: int32(x), y: int32(y), z: int32(z)}
		if c, ok := edgeCache[ek]; ok {
			return c, true
		}
		c := computeCrossing(gPos(x, y, z), gPos(x2, y2, z2), va)
		edgeCache[ek] = c
		return c, true
	}

	// Cell grid has (nx-1) x (ny-1) x (nz-1) cells.
	cIdx := func(x, y, z int) int { return (z*cyN+y)*cxN + x }
	cellVert := make([]int32, cxN*cyN*czN)
	for i := range cellVert {
		cellVert[i] = -1
	}

	m := &mesh.Mesh{}
	const qefLambda = 1e-3

	// Step 1: Place one surface vertex per sign-changing cell by solving the
	// Tikhonov-regularized 3x3 QEF over cached Hermite crossings on its 12 edges.
	for z := 0; z < czN; z++ {
		if cancel != nil && cancel() {
			return nil, errors.New("build: SDF evaluation cancelled")
		}
		for y := 0; y < cyN; y++ {
			for x := 0; x < cxN; x++ {
				var cs [12]hermiteCrossing
				nC := 0
				addEdge := func(axis uint8, ex, ey, ez int) {
					if c, ok := getCrossing(axis, ex, ey, ez); ok {
						cs[nC] = c
						nC++
					}
				}
				// 4 X-directed edges
				addEdge(0, x, y, z)
				addEdge(0, x, y+1, z)
				addEdge(0, x, y, z+1)
				addEdge(0, x, y+1, z+1)
				// 4 Y-directed edges
				addEdge(1, x, y, z)
				addEdge(1, x+1, y, z)
				addEdge(1, x, y, z+1)
				addEdge(1, x+1, y, z+1)
				// 4 Z-directed edges
				addEdge(2, x, y, z)
				addEdge(2, x+1, y, z)
				addEdge(2, x, y+1, z)
				addEdge(2, x+1, y+1, z)

				if nC == 0 {
					continue
				}

				var sumPos, sumNrm mesh.Vec3
				for i := 0; i < nC; i++ {
					sumPos = mesh.Add(sumPos, cs[i].pos)
					sumNrm = mesh.Add(sumNrm, cs[i].nrm)
				}
				invN := 1.0 / float64(nC)
				massPt := mesh.Scale(sumPos, invN)

				// Build QEF normal equations centered at massPt:
				//   A = sum(n_i * n_i^T) + lambda * I
				//   b = sum((n_i . (p_i - massPt)) * n_i)
				var matA [3][3]float64
				var vecB [3]float64
				matA[0][0], matA[1][1], matA[2][2] = qefLambda, qefLambda, qefLambda
				for i := 0; i < nC; i++ {
					nk := cs[i].nrm
					qk := mesh.Sub(cs[i].pos, massPt)
					rhs := mesh.Dot(nk, qk)
					matA[0][0] += float64(nk[0] * nk[0])
					matA[0][1] += float64(nk[0] * nk[1])
					matA[0][2] += float64(nk[0] * nk[2])
					matA[1][1] += float64(nk[1] * nk[1])
					matA[1][2] += float64(nk[1] * nk[2])
					matA[2][2] += float64(nk[2] * nk[2])
					vecB[0] += float64(rhs * nk[0])
					vecB[1] += float64(rhs * nk[1])
					vecB[2] += float64(rhs * nk[2])
				}
				matA[1][0] = matA[0][1]
				matA[2][0] = matA[0][2]
				matA[2][1] = matA[1][2]

				pt := massPt
				if dx, ok := solveSym3x3(matA, vecB); ok {
					stepLen := det.Sqrt(float64(dx[0]*dx[0]) + float64(dx[1]*dx[1]) + float64(dx[2]*dx[2]))
					// Reject unstable extrapolations far outside the cell.
					if stepLen <= float64(1.25*h) {
						pt = mesh.Add(massPt, mesh.Vec3{dx[0], dx[1], dx[2]})
					}
				}

				// Clamp strictly inside the cell interior so distinct cells can
				// never collapse onto a shared face/corner and weld non-manifold.
				cellLo := gPos(x, y, z)
				margin := float64(0.01 * h)
				for a := 0; a < 3; a++ {
					loC := cellLo[a] + margin
					hiC := cellLo[a] + h - margin
					if pt[a] < loC {
						pt[a] = loC
					} else if pt[a] > hiC {
						pt[a] = hiC
					}
				}

				// Analytical central-difference gradient normal at pt, falling
				// back to averaged Hermite normal on sharp singularities.
				eps := float64(0.2 * h)
				gx := eval(mesh.Vec3{pt[0] + eps, pt[1], pt[2]}) - eval(mesh.Vec3{pt[0] - eps, pt[1], pt[2]})
				gy := eval(mesh.Vec3{pt[0], pt[1] + eps, pt[2]}) - eval(mesh.Vec3{pt[0], pt[1] - eps, pt[2]})
				gz := eval(mesh.Vec3{pt[0], pt[1], pt[2] + eps}) - eval(mesh.Vec3{pt[0], pt[1], pt[2] - eps})
				gl := det.Sqrt(float64(gx*gx) + float64(gy*gy) + float64(gz*gz))
				nrm := mesh.Vec3{0, 1, 0}
				if gl > 1e-14 {
					nrm = mesh.Vec3{gx / gl, gy / gl, gz / gl}
				} else if nl := vecLen(sumNrm); nl > 1e-14 {
					nrm = mesh.Vec3{sumNrm[0] / nl, sumNrm[1] / nl, sumNrm[2] / nl}
				}
				vi := int32(len(m.Positions))
				m.Positions = append(m.Positions, mesh.Add(pt, offset))
				m.Corners = append(m.Corners, mesh.Corner{Pos: vi, Normal: nrm})
				cellVert[cIdx(x, y, z)] = vi
			}
		}
	}

	if len(m.Positions) == 0 {
		return nil, errors.New("build: SDF produced an empty surface (is the solid empty?)")
	}

	// Helper to emit a quad oriented outward along the edge sign change (v0 -> v1).
	emitQuad := func(a, b, c, d int32, flip bool) {
		if a < 0 || b < 0 || c < 0 || d < 0 {
			return
		}
		if flip {
			b, d = d, b
		}
		// Split along shorter diagonal for cleaner triangles.
		ac := mesh.Sub(m.Positions[c], m.Positions[a])
		bd := mesh.Sub(m.Positions[d], m.Positions[b])
		dac := float64(ac[0]*ac[0]) + float64(ac[1]*ac[1]) + float64(ac[2]*ac[2])
		dbd := float64(bd[0]*bd[0]) + float64(bd[1]*bd[1]) + float64(bd[2]*bd[2])
		if dac <= dbd {
			m.Tris = append(m.Tris, mesh.Tri{a, b, c}, mesh.Tri{a, c, d})
		} else {
			m.Tris = append(m.Tris, mesh.Tri{a, b, d}, mesh.Tri{b, c, d})
		}
		m.Shell = append(m.Shell, 0, 0)
	}

	// Step 2: Emit one quad for every interior grid edge that changes sign.
	// - X-directed edge (x,y,z) -> (x+1,y,z), shared by 4 cells around y-1..y, z-1..z.
	//   Outward normal is +X when v0 < 0 and v1 >= 0.
	//   In YZ plane, CCW looking from +X goes (y-1,z-1) -> (y,z-1) -> (y,z) -> (y-1,z).
	for z := 1; z < czN; z++ {
		for y := 1; y < cyN; y++ {
			for x := 0; x < cxN; x++ {
				v0 := vals[gIdx(x, y, z)] < 0
				v1 := vals[gIdx(x+1, y, z)] < 0
				if v0 == v1 {
					continue
				}
				emitQuad(
					cellVert[cIdx(x, y-1, z-1)],
					cellVert[cIdx(x, y, z-1)],
					cellVert[cIdx(x, y, z)],
					cellVert[cIdx(x, y-1, z)],
					!v0, // flip if outward is -X
				)
			}
		}
	}
	// - Y-directed edge (x,y,z) -> (x,y+1,z), shared by 4 cells around x-1..x, z-1..z.
	//   Outward normal is +Y when v0 < 0 and v1 >= 0.
	//   Looking from +Y, CCW goes (x-1,z-1) -> (x-1,z) -> (x,z) -> (x,z-1).
	for z := 1; z < czN; z++ {
		for y := 0; y < cyN; y++ {
			for x := 1; x < cxN; x++ {
				v0 := vals[gIdx(x, y, z)] < 0
				v1 := vals[gIdx(x, y+1, z)] < 0
				if v0 == v1 {
					continue
				}
				emitQuad(
					cellVert[cIdx(x-1, y, z-1)],
					cellVert[cIdx(x-1, y, z)],
					cellVert[cIdx(x, y, z)],
					cellVert[cIdx(x, y, z-1)],
					!v0,
				)
			}
		}
	}
	// - Z-directed edge (x,y,z) -> (x,y,z+1), shared by 4 cells around x-1..x, y-1..y.
	//   Outward normal is +Z when v0 < 0 and v1 >= 0.
	//   Looking from +Z, CCW goes (x-1,y-1) -> (x,y-1) -> (x,y) -> (x-1,y).
	for z := 0; z < czN; z++ {
		for y := 1; y < cyN; y++ {
			for x := 1; x < cxN; x++ {
				v0 := vals[gIdx(x, y, z)] < 0
				v1 := vals[gIdx(x, y, z+1)] < 0
				if v0 == v1 {
					continue
				}
				emitQuad(
					cellVert[cIdx(x-1, y-1, z)],
					cellVert[cIdx(x, y-1, z)],
					cellVert[cIdx(x, y, z)],
					cellVert[cIdx(x-1, y, z)],
					!v0,
				)
			}
		}
	}

	if len(m.Tris) == 0 {
		return nil, errors.New("build: SDF extraction produced zero triangles")
	}
	// Project clean box UVs while preserving smooth analytical gradient normals.
	u, err := m.ProjectUV(mesh.ProjBox, mesh.ProjectOptions{Axis: 1})
	if err != nil {
		return m, nil
	}
	return u, nil
}
