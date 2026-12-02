package build

import (
	"errors"
	"fmt"
	"math"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
)

// BooleanOp selects a CSG solid operation.
type BooleanOp int

const (
	BoolUnion BooleanOp = iota
	BoolSubtract
	BoolIntersect
)

// BooleanOptions configures deterministic CSG boolean evaluation.
type BooleanOptions struct {
	// Resolution == 0 runs exact deterministic ordered BSP polyhedral CSG
	// (crisp CAD edges, upgraded from Kiln's csg/bsp.go).
	// Resolution > 0 (e.g. 32..96) runs BVH-accelerated SDF Surface Nets CSG,
	// guaranteeing a watertight 2-manifold solid even on complex organic inputs.
	Resolution int
}

// Boolean combines two closed solids a and b using op (Union, Subtract, or
// Intersect) deterministically.
func Boolean(op BooleanOp, a, b *mesh.Mesh, opts BooleanOptions) (*mesh.Mesh, error) {
	if a == nil || len(a.Tris) == 0 {
		if op == BoolUnion && b != nil && len(b.Tris) > 0 {
			return b.Clone(), nil
		}
		return nil, errors.New("build: boolean left operand is empty")
	}
	if b == nil || len(b.Tris) == 0 {
		if (op == BoolUnion || op == BoolSubtract) && len(a.Tris) > 0 {
			return a.Clone(), nil
		}
		return nil, errors.New("build: boolean right operand is empty")
	}
	if opts.Resolution > 0 {
		return booleanVolumetric(op, a, b, opts.Resolution)
	}
	return booleanBSP(op, a, b)
}

// ---- Exact deterministic ordered BSP polyhedral CSG --------------------------

const bspEps = 1e-6

type bspPlane struct {
	n mesh.Vec3
	w float64
}

func makeBSPPlane(a, b, c mesh.Vec3) (bspPlane, bool) {
	n := mesh.Cross(mesh.Sub(b, a), mesh.Sub(c, a))
	l := det.Sqrt(float64(n[0]*n[0]) + float64(n[1]*n[1]) + float64(n[2]*n[2]))
	if l < 1e-12 {
		return bspPlane{}, false
	}
	un := mesh.Vec3{n[0] / l, n[1] / l, n[2] / l}
	return bspPlane{n: un, w: mesh.Dot(un, a)}, true
}

func (p *bspPlane) flip() {
	p.n = mesh.Scale(p.n, -1)
	p.w = -p.w
}

type bspPoly struct {
	verts []mesh.Vec3
	plane bspPlane
}

func (p bspPoly) clone() bspPoly {
	vs := make([]mesh.Vec3, len(p.verts))
	copy(vs, p.verts)
	return bspPoly{verts: vs, plane: p.plane}
}

func (p *bspPoly) flip() {
	for i, j := 0, len(p.verts)-1; i < j; i, j = i+1, j-1 {
		p.verts[i], p.verts[j] = p.verts[j], p.verts[i]
	}
	p.plane.flip()
}

const (
	clsCoplanar = 0
	clsFront    = 1
	clsBack     = 2
	clsSpanning = 3
)

func (pl bspPlane) splitPoly(poly bspPoly, coplanarFront, coplanarBack, front, back *[]bspPoly) {
	polyType := 0
	n := len(poly.verts)
	types := make([]int, n)
	for i, v := range poly.verts {
		t := mesh.Dot(pl.n, v) - pl.w
		tp := clsCoplanar
		if t < -bspEps {
			tp = clsBack
		} else if t > bspEps {
			tp = clsFront
		}
		polyType |= tp
		types[i] = tp
	}
	switch polyType {
	case clsCoplanar:
		if mesh.Dot(pl.n, poly.plane.n) > 0 {
			*coplanarFront = append(*coplanarFront, poly)
		} else {
			*coplanarBack = append(*coplanarBack, poly)
		}
	case clsFront:
		*front = append(*front, poly)
	case clsBack:
		*back = append(*back, poly)
	case clsSpanning:
		var f, b []mesh.Vec3
		for i := 0; i < n; i++ {
			j := (i + 1) % n
			ti, tj := types[i], types[j]
			vi, vj := poly.verts[i], poly.verts[j]
			if ti != clsBack {
				f = append(f, vi)
			}
			if ti != clsFront {
				b = append(b, vi)
			}
			if (ti | tj) == clsSpanning {
				denom := mesh.Dot(pl.n, mesh.Sub(vj, vi))
				if math.Abs(denom) > 1e-14 {
					t := (pl.w - mesh.Dot(pl.n, vi)) / denom
					mid := mesh.Add(vi, mesh.Scale(mesh.Sub(vj, vi), t))
					f = append(f, mid)
					b = append(b, mid)
				}
			}
		}
		if len(f) >= 3 {
			*front = append(*front, bspPoly{verts: f, plane: poly.plane})
		}
		if len(b) >= 3 {
			*back = append(*back, bspPoly{verts: b, plane: poly.plane})
		}
	}
}

type bspNode struct {
	plane    bspPlane
	hasPlane bool
	front    *bspNode
	back     *bspNode
	polys    []bspPoly
}

func newBSPNode(polys []bspPoly) *bspNode {
	n := &bspNode{}
	if len(polys) > 0 {
		n.build(polys, 0)
	}
	return n
}

func (n *bspNode) invert() {
	for i := range n.polys {
		n.polys[i].flip()
	}
	n.plane.flip()
	if n.front != nil {
		n.front.invert()
	}
	if n.back != nil {
		n.back.invert()
	}
	n.front, n.back = n.back, n.front
}

func (n *bspNode) clipPolys(polys []bspPoly) []bspPoly {
	if !n.hasPlane {
		return append([]bspPoly(nil), polys...)
	}
	var front, back []bspPoly
	for _, p := range polys {
		n.plane.splitPoly(p, &front, &back, &front, &back)
	}
	if n.front != nil {
		front = n.front.clipPolys(front)
	}
	if n.back != nil {
		back = n.back.clipPolys(back)
	} else {
		back = nil
	}
	return append(front, back...)
}

func (n *bspNode) clipTo(other *bspNode) {
	n.polys = other.clipPolys(n.polys)
	if n.front != nil {
		n.front.clipTo(other)
	}
	if n.back != nil {
		n.back.clipTo(other)
	}
}

func (n *bspNode) allPolys() []bspPoly {
	out := make([]bspPoly, len(n.polys))
	for i, p := range n.polys {
		out[i] = p.clone()
	}
	if n.front != nil {
		out = append(out, n.front.allPolys()...)
	}
	if n.back != nil {
		out = append(out, n.back.allPolys()...)
	}
	return out
}

func (n *bspNode) build(polys []bspPoly, depth int) {
	if len(polys) == 0 {
		return
	}
	if !n.hasPlane {
		// Pick deterministic middle polygon plane to reduce worst-case tree depth.
		n.plane = polys[len(polys)/2].plane
		n.hasPlane = true
	}
	var front, back []bspPoly
	for _, p := range polys {
		n.plane.splitPoly(p, &n.polys, &n.polys, &front, &back)
	}
	if depth >= 64 {
		// Depth guard prevents pathological recursion on degenerate coplanar meshes.
		n.polys = append(n.polys, front...)
		n.polys = append(n.polys, back...)
		return
	}
	if len(front) > 0 {
		if n.front == nil {
			n.front = &bspNode{}
		}
		n.front.build(front, depth+1)
	}
	if len(back) > 0 {
		if n.back == nil {
			n.back = &bspNode{}
		}
		n.back.build(back, depth+1)
	}
}

func meshToBSPPolys(m *mesh.Mesh) []bspPoly {
	out := make([]bspPoly, 0, len(m.Tris))
	for i := range m.Tris {
		a, b, c := m.TriPositions(i)
		pl, ok := makeBSPPlane(a, b, c)
		if !ok {
			continue
		}
		out = append(out, bspPoly{verts: []mesh.Vec3{a, b, c}, plane: pl})
	}
	return out
}

func booleanBSP(op BooleanOp, meshA, meshB *mesh.Mesh) (*mesh.Mesh, error) {
	a := newBSPNode(meshToBSPPolys(meshA))
	b := newBSPNode(meshToBSPPolys(meshB))

	switch op {
	case BoolUnion:
		a.clipTo(b)
		b.clipTo(a)
		b.invert()
		b.clipTo(a)
		b.invert()
		a.build(b.allPolys(), 0)
	case BoolSubtract:
		a.invert()
		a.clipTo(b)
		b.clipTo(a)
		b.invert()
		b.clipTo(a)
		b.invert()
		a.build(b.allPolys(), 0)
		a.invert()
	case BoolIntersect:
		a.invert()
		b.clipTo(a)
		b.invert()
		a.clipTo(b)
		b.clipTo(a)
		a.build(b.allPolys(), 0)
		a.invert()
	default:
		return nil, fmt.Errorf("build: unknown boolean op %d", op)
	}

	polys := a.allPolys()
	if len(polys) == 0 {
		return nil, errors.New("build: boolean operation produced empty geometry")
	}

	// Weld vertices deterministically (lookup-only map, never iterated) and
	// triangulate each convex polygon with crisp outward normals.
	const eps = 1e-6
	keyMap := make(map[weldKey]int32, len(polys)*3)
	out := &mesh.Mesh{}
	addPos := func(p mesh.Vec3) int32 {
		k := weldKey{
			x: int64(math.RoundToEven(p[0] / eps)),
			y: int64(math.RoundToEven(p[1] / eps)),
			z: int64(math.RoundToEven(p[2] / eps)),
		}
		if idx, ok := keyMap[k]; ok {
			return idx
		}
		idx := int32(len(out.Positions))
		out.Positions = append(out.Positions, p)
		keyMap[k] = idx
		return idx
	}

	for _, poly := range polys {
		if len(poly.verts) < 3 {
			continue
		}
		// Deduplicate consecutive identical welded positions.
		pIdxs := make([]int32, 0, len(poly.verts))
		for _, v := range poly.verts {
			pi := addPos(v)
			if len(pIdxs) == 0 || pIdxs[len(pIdxs)-1] != pi {
				pIdxs = append(pIdxs, pi)
			}
		}
		if len(pIdxs) >= 2 && pIdxs[0] == pIdxs[len(pIdxs)-1] {
			pIdxs = pIdxs[:len(pIdxs)-1]
		}
		if len(pIdxs) < 3 {
			continue
		}
		nrm := poly.plane.n
		p0 := out.Positions[pIdxs[0]]
		for i := 1; i+1 < len(pIdxs); i++ {
			p1, p2 := out.Positions[pIdxs[i]], out.Positions[pIdxs[i+1]]
			cr := mesh.Cross(mesh.Sub(p1, p0), mesh.Sub(p2, p0))
			area2 := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
			if area2 < 1e-12 {
				continue
			}
			base := int32(len(out.Corners))
			out.Corners = append(out.Corners,
				mesh.Corner{Pos: pIdxs[0], Normal: nrm},
				mesh.Corner{Pos: pIdxs[i], Normal: nrm},
				mesh.Corner{Pos: pIdxs[i+1], Normal: nrm},
			)
			out.Tris = append(out.Tris, mesh.Tri{base, base + 1, base + 2})
			out.Shell = append(out.Shell, 0)
		}
	}
	if len(out.Tris) == 0 {
		return nil, errors.New("build: boolean operation produced zero triangles")
	}
	u, err := out.ProjectUV(mesh.ProjBox, mesh.ProjectOptions{Axis: 1})
	if err != nil {
		return out, nil
	}
	return u, nil
}

// ---- Watertight BVH-SDF Surface Nets CSG -------------------------------------

func meshToGeomTris(m *mesh.Mesh) []geom.Tri {
	tris := make([]geom.Tri, len(m.Tris))
	for i := range m.Tris {
		a, b, c := m.TriPositions(i)
		tris[i] = geom.Tri{a, b, c}
	}
	return tris
}

// pointInsideMesh determines whether p is strictly inside a closed mesh via
// deterministic 3-ray majority parity along non-axis-aligned directions so
// grazing an edge or vertex on one ray never flips classification.
func pointInsideMesh(p mesh.Vec3, tris []geom.Tri) bool {
	dirs := [3]mesh.Vec3{
		mesh.Normalize(mesh.Vec3{1.0, 0.13729, 0.21947}),
		mesh.Normalize(mesh.Vec3{0.19381, 1.0, 0.27183}),
		mesh.Normalize(mesh.Vec3{0.23147, 0.16180, 1.0}),
	}
	insideVotes := 0
	for _, dir := range dirs {
		hits := 0
		for _, tr := range tris {
			if rayHitsTri(p, dir, tr) {
				hits++
			}
		}
		if hits%2 == 1 {
			insideVotes++
		}
	}
	return insideVotes >= 2
}

func rayHitsTri(orig, dir mesh.Vec3, tr geom.Tri) bool {
	e1 := mesh.Sub(tr[1], tr[0])
	e2 := mesh.Sub(tr[2], tr[0])
	pv := mesh.Cross(dir, e2)
	d := mesh.Dot(e1, pv)
	if d > -1e-14 && d < 1e-14 {
		return false
	}
	inv := 1.0 / d
	s := mesh.Sub(orig, tr[0])
	u := float64(mesh.Dot(s, pv) * inv)
	if u < 0 || u > 1 {
		return false
	}
	qv := mesh.Cross(s, e1)
	v := float64(mesh.Dot(dir, qv) * inv)
	if v < 0 || u+v > 1 {
		return false
	}
	t := float64(mesh.Dot(e2, qv) * inv)
	return t > 1e-9
}

func booleanVolumetric(op BooleanOp, meshA, meshB *mesh.Mesh, res int) (*mesh.Mesh, error) {
	if res < 8 || res > 128 {
		return nil, fmt.Errorf("build: volumetric boolean resolution %d must be in 8..128", res)
	}
	trisA := meshToGeomTris(meshA)
	trisB := meshToGeomTris(meshB)
	bvhA := geom.NewBVH(trisA)
	bvhB := geom.NewBVH(trisB)

	loA, hiA, okA := meshA.Bounds()
	loB, hiB, okB := meshB.Bounds()
	if !okA || !okB {
		return nil, errors.New("build: boolean operand has empty bounds")
	}
	var lo, hi mesh.Vec3
	switch op {
	case BoolUnion:
		for a := 0; a < 3; a++ {
			lo[a] = min(loA[a], loB[a])
			hi[a] = max(hiA[a], hiB[a])
		}
	case BoolSubtract:
		lo, hi = loA, hiA
	case BoolIntersect:
		for a := 0; a < 3; a++ {
			lo[a] = max(loA[a], loB[a])
			hi[a] = min(hiA[a], hiB[a])
			if lo[a] >= hi[a] {
				return nil, errors.New("build: boolean intersect operands do not overlap")
			}
		}
	}

	evalA := func(p mesh.Vec3) float64 {
		d := bvhA.PointDistance(p)
		if p[0] >= loA[0] && p[0] <= hiA[0] && p[1] >= loA[1] && p[1] <= hiA[1] && p[2] >= loA[2] && p[2] <= hiA[2] {
			if pointInsideMesh(p, trisA) {
				return -d
			}
		}
		return d
	}
	evalB := func(p mesh.Vec3) float64 {
		d := bvhB.PointDistance(p)
		if p[0] >= loB[0] && p[0] <= hiB[0] && p[1] >= loB[1] && p[1] <= hiB[1] && p[2] >= loB[2] && p[2] <= hiB[2] {
			if pointInsideMesh(p, trisB) {
				return -d
			}
		}
		return d
	}

	evalOp := func(p mesh.Vec3) float64 {
		da, db := evalA(p), evalB(p)
		switch op {
		case BoolUnion:
			return min(da, db)
		case BoolSubtract:
			return max(da, -db)
		case BoolIntersect:
			return max(da, db)
		}
		return da
	}
	return extractSurfaceNets(evalOp, lo, hi, res, mesh.Vec3{})
}
