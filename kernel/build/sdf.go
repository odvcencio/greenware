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
	Resolution int        // voxel cells along the longest axis (8..128, default 32)
	BoundsMin  *mesh.Vec3 // optional explicit domain min; auto-derived when nil
	BoundsMax  *mesh.Vec3 // optional explicit domain max; auto-derived when nil
}

// Eval evaluates the signed distance at world point p deterministically.
func (n *SDFNode) Eval(p mesh.Vec3) float64 {
	switch n.Kind {
	case SDFUnion:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(p)
		for i := 1; i < len(n.Children); i++ {
			v := n.Children[i].Eval(p)
			if v < d {
				d = v
			}
		}
		return d

	case SDFSubtract:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(p)
		for i := 1; i < len(n.Children); i++ {
			v := -n.Children[i].Eval(p)
			if v > d {
				d = v
			}
		}
		return d

	case SDFIntersect:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(p)
		for i := 1; i < len(n.Children); i++ {
			v := n.Children[i].Eval(p)
			if v > d {
				d = v
			}
		}
		return d

	case SDFSmoothUnion:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(p)
		for i := 1; i < len(n.Children); i++ {
			d = sminPoly(d, n.Children[i].Eval(p), n.Smooth)
		}
		return d

	case SDFSmoothSubtract:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(p)
		for i := 1; i < len(n.Children); i++ {
			d = smaxPoly(d, -n.Children[i].Eval(p), n.Smooth)
		}
		return d

	case SDFSmoothIntersect:
		if len(n.Children) == 0 {
			return 1e9
		}
		d := n.Children[0].Eval(p)
		for i := 1; i < len(n.Children); i++ {
			d = smaxPoly(d, n.Children[i].Eval(p), n.Smooth)
		}
		return d

	case SDFShell:
		if len(n.Children) == 0 {
			return 1e9
		}
		return math.Abs(n.Children[0].Eval(p)) - n.Thickness/2.0

	case SDFRound:
		if len(n.Children) == 0 {
			return 1e9
		}
		return n.Children[0].Eval(p) - n.Round
	}

	// Transform p into primitive's local +Y frame: q = frame^T * (p - Centre).
	rel := mesh.Sub(p, n.Centre)
	q := invAxisFrame(n.Axis, rel)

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

// EstimateBounds computes a conservative AABB covering the SDF solid.
func (n *SDFNode) EstimateBounds() (lo, hi mesh.Vec3, ok bool) {
	switch n.Kind {
	case SDFUnion, SDFSmoothUnion:
		pad := max(0, n.Smooth)
		for i := range n.Children {
			clo, chi, cok := n.Children[i].EstimateBounds()
			if !cok {
				continue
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
// using deterministic Surface Nets with exact bisection zero-crossings and
// central-difference gradient normals.
func BuildSDF(p SDFParams) (*mesh.Mesh, error) {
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

	return extractSurfaceNets(func(pt mesh.Vec3) float64 {
		return p.Root.Eval(pt)
	}, lo, hi, res, p.Centre)
}

// extractSurfaceNets runs deterministic 3D Surface Nets over a padded regular
// grid around [lo, hi], guaranteeing a closed watertight 2-manifold surface
// whenever the solid lies strictly inside the padded grid.
func extractSurfaceNets(eval func(mesh.Vec3) float64, lo, hi mesh.Vec3, res int, offset mesh.Vec3) (*mesh.Mesh, error) {
	span := mesh.Sub(hi, lo)
	maxSpan := max(span[0], max(span[1], span[2]))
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

	nx := int(math.Ceil((maxP[0]-minP[0])/h)) + 1
	ny := int(math.Ceil((maxP[1]-minP[1])/h)) + 1
	nz := int(math.Ceil((maxP[2]-minP[2])/h)) + 1
	if nx < 4 {
		nx = 4
	}
	if ny < 4 {
		ny = 4
	}
	if nz < 4 {
		nz = 4
	}
	if nx*ny*nz > 2500000 {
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
		for y := 0; y < ny; y++ {
			for x := 0; x < nx; x++ {
				vals[gIdx(x, y, z)] = eval(gPos(x, y, z))
			}
		}
	}

	// 12 edges of a unit cube in corner order (cx,cy,cz in {0,1}).
	cubeCorners := [8][3]int{
		{0, 0, 0}, {1, 0, 0}, {0, 1, 0}, {1, 1, 0},
		{0, 0, 1}, {1, 0, 1}, {0, 1, 1}, {1, 1, 1},
	}
	cubeEdges := [12][2]int{
		{0, 1}, {2, 3}, {4, 5}, {6, 7}, // X edges
		{0, 2}, {1, 3}, {4, 6}, {5, 7}, // Y edges
		{0, 4}, {1, 5}, {2, 6}, {3, 7}, // Z edges
	}

	// Cell grid has (nx-1) x (ny-1) x (nz-1) cells.
	cxN, cyN, czN := nx-1, ny-1, nz-1
	cIdx := func(x, y, z int) int { return (z*cyN+y)*cxN + x }
	cellVert := make([]int32, cxN*cyN*czN)
	for i := range cellVert {
		cellVert[i] = -1
	}

	m := &mesh.Mesh{}

	// Step 1: Place one surface vertex per sign-changing cell at the averaged
	// bisected zero-crossing of its sign-changing edges.
	for z := 0; z < czN; z++ {
		for y := 0; y < cyN; y++ {
			for x := 0; x < cxN; x++ {
				var cv [8]float64
				var mask uint8
				for c := 0; c < 8; c++ {
					v := vals[gIdx(x+cubeCorners[c][0], y+cubeCorners[c][1], z+cubeCorners[c][2])]
					cv[c] = v
					if v < 0 {
						mask |= 1 << c
					}
				}
				if mask == 0 || mask == 255 {
					continue
				}
				var sum mesh.Vec3
				crossings := 0
				for _, e := range cubeEdges {
					a, b := e[0], e[1]
					va, vb := cv[a], cv[b]
					if (va < 0) == (vb < 0) {
						continue
					}
					pa := gPos(x+cubeCorners[a][0], y+cubeCorners[a][1], z+cubeCorners[a][2])
					pb := gPos(x+cubeCorners[b][0], y+cubeCorners[b][1], z+cubeCorners[b][2])
					// 8-step deterministic bisection gives sub-percent cell accuracy.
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
					sum = mesh.Add(sum, zeroP)
					crossings++
				}
				if crossings == 0 {
					continue
				}
				pt := mesh.Scale(sum, 1.0/float64(crossings))
				// Clamp strictly inside the cell interior so distinct cells can
				// never collapse onto a shared face/corner and weld non-manifold.
				cellLo := gPos(x, y, z)
				margin := float64(0.02 * h)
				for a := 0; a < 3; a++ {
					loC := cellLo[a] + margin
					hiC := cellLo[a] + h - margin
					if pt[a] < loC {
						pt[a] = loC
					} else if pt[a] > hiC {
						pt[a] = hiC
					}
				}
				// Analytical central-difference gradient normal at pt.
				eps := float64(0.25 * h)
				gx := eval(mesh.Vec3{pt[0] + eps, pt[1], pt[2]}) - eval(mesh.Vec3{pt[0] - eps, pt[1], pt[2]})
				gy := eval(mesh.Vec3{pt[0], pt[1] + eps, pt[2]}) - eval(mesh.Vec3{pt[0], pt[1] - eps, pt[2]})
				gz := eval(mesh.Vec3{pt[0], pt[1], pt[2] + eps}) - eval(mesh.Vec3{pt[0], pt[1], pt[2] - eps})
				gl := det.Sqrt(float64(gx*gx) + float64(gy*gy) + float64(gz*gz))
				nrm := mesh.Vec3{0, 1, 0}
				if gl > 1e-14 {
					nrm = mesh.Vec3{gx / gl, gy / gl, gz / gl}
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
