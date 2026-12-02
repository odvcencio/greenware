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

func newBSPNode(polys []bspPoly) (*bspNode, error) {
	n := &bspNode{}
	if len(polys) > 0 {
		if err := n.build(polys, 0); err != nil {
			return nil, err
		}
	}
	return n, nil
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

const maxBSPDepth = 96

func (n *bspNode) build(polys []bspPoly, depth int) error {
	if len(polys) == 0 {
		return nil
	}
	if !n.hasPlane {
		// Pick deterministic best-balanced splitter plane among sampled candidates
		// to minimize tree depth and avoid degenerate splits.
		n.plane = chooseDeterministicSplitter(polys)
		n.hasPlane = true
	}
	var front, back []bspPoly
	for _, p := range polys {
		n.plane.splitPoly(p, &n.polys, &n.polys, &front, &back)
	}
	if depth >= maxBSPDepth && (len(front) > 0 || len(back) > 0) {
		return fmt.Errorf("build: boolean BSP partition depth budget (%d) exceeded; simplify operands or use volumetric boolean resolution", maxBSPDepth)
	}
	if len(front) > 0 {
		if n.front == nil {
			n.front = &bspNode{}
		}
		if err := n.front.build(front, depth+1); err != nil {
			return err
		}
	}
	if len(back) > 0 {
		if n.back == nil {
			n.back = &bspNode{}
		}
		if err := n.back.build(back, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// chooseDeterministicSplitter picks a plane from polys that minimizes splits
// and imbalance across a deterministic stride of candidate splitters.
func chooseDeterministicSplitter(polys []bspPoly) bspPlane {
	n := len(polys)
	if n <= 3 {
		return polys[n/2].plane
	}
	step := 1
	if n > 12 {
		step = n / 12
	}
	bestIdx := n / 2
	bestScore := int64(1 << 60)
	for ci := 0; ci < n; ci += step {
		pl := polys[ci].plane
		var nf, nb, ns int64
		for j := 0; j < n; j++ {
			var polyType int
			for _, v := range polys[j].verts {
				t := mesh.Dot(pl.n, v) - pl.w
				if t < -bspEps {
					polyType |= 2
				} else if t > bspEps {
					polyType |= 1
				}
			}
			switch polyType {
			case 1:
				nf++
			case 2:
				nb++
			case 3:
				ns++
			}
		}
		diff := nf - nb
		if diff < 0 {
			diff = -diff
		}
		score := ns*4 + diff
		if score < bestScore {
			bestScore = score
			bestIdx = ci
		}
	}
	return polys[bestIdx].plane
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
	a, err := newBSPNode(meshToBSPPolys(meshA))
	if err != nil {
		return nil, err
	}
	b, err := newBSPNode(meshToBSPPolys(meshB))
	if err != nil {
		return nil, err
	}

	switch op {
	case BoolUnion:
		a.clipTo(b)
		b.clipTo(a)
		b.invert()
		b.clipTo(a)
		b.invert()
		if err := a.build(b.allPolys(), 0); err != nil {
			return nil, err
		}
	case BoolSubtract:
		a.invert()
		a.clipTo(b)
		b.clipTo(a)
		b.invert()
		b.clipTo(a)
		b.invert()
		if err := a.build(b.allPolys(), 0); err != nil {
			return nil, err
		}
		a.invert()
	case BoolIntersect:
		a.invert()
		b.clipTo(a)
		b.invert()
		a.clipTo(b)
		b.clipTo(a)
		if err := a.build(b.allPolys(), 0); err != nil {
			return nil, err
		}
		a.invert()
	default:
		return nil, fmt.Errorf("build: unknown boolean op %d", op)
	}

	polys := a.allPolys()
	if len(polys) == 0 {
		return nil, errors.New("build: boolean operation produced empty geometry")
	}

	// Weld vertices deterministically (lookup-only map, never iterated), split
	// T-junctions along polygon edges, and triangulate each convex polygon.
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

	type weldedPoly struct {
		ids []int32
		nrm mesh.Vec3
	}
	wPolys := make([]weldedPoly, 0, len(polys))
	for _, poly := range polys {
		if len(poly.verts) < 3 {
			continue
		}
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
		wPolys = append(wPolys, weldedPoly{ids: pIdxs, nrm: poly.plane.n})
	}
	for pi := range wPolys {
		wPolys[pi].ids = splitPolyTJunctions(wPolys[pi].ids, out.Positions)
	}

	for _, wp := range wPolys {
		pIdxs := wp.ids
		nrm := wp.nrm
		if len(pIdxs) < 3 {
			continue
		}
		// Check whether fanning from pIdxs[0] would skip a collinear edge vertex
		// (re-introducing a T-junction). If so, triangulate from the strictly
		// interior polygon centroid so EVERY conforming boundary segment is
		// preserved with non-zero area and matched interior spokes.
		needCentroid := false
		p0 := out.Positions[pIdxs[0]]
		for i := 1; i+1 < len(pIdxs); i++ {
			cr := mesh.Cross(mesh.Sub(out.Positions[pIdxs[i]], p0), mesh.Sub(out.Positions[pIdxs[i+1]], p0))
			if det.Sqrt(float64(cr[0]*cr[0])+float64(cr[1]*cr[1])+float64(cr[2]*cr[2])) < 1e-12 {
				needCentroid = true
				break
			}
		}
		if needCentroid {
			var c mesh.Vec3
			for _, id := range pIdxs {
				c = mesh.Add(c, out.Positions[id])
			}
			inv := 1.0 / float64(len(pIdxs))
			c = mesh.Vec3{float64(c[0] * inv), float64(c[1] * inv), float64(c[2] * inv)}
			cIdx := addPos(c)
			for i := 0; i < len(pIdxs); i++ {
				ia := pIdxs[i]
				ib := pIdxs[(i+1)%len(pIdxs)]
				if ia == cIdx || ib == cIdx || ia == ib {
					continue
				}
				cr := mesh.Cross(mesh.Sub(out.Positions[ia], c), mesh.Sub(out.Positions[ib], c))
				if det.Sqrt(float64(cr[0]*cr[0])+float64(cr[1]*cr[1])+float64(cr[2]*cr[2])) < 1e-12 {
					continue
				}
				base := int32(len(out.Corners))
				out.Corners = append(out.Corners,
					mesh.Corner{Pos: cIdx, Normal: nrm},
					mesh.Corner{Pos: ia, Normal: nrm},
					mesh.Corner{Pos: ib, Normal: nrm},
				)
				out.Tris = append(out.Tris, mesh.Tri{base, base + 1, base + 2})
				out.Shell = append(out.Shell, 0)
			}
			continue
		}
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
	if rep := mesh.AnalyzeManufacturability(out); !rep.Watertight || rep.SelfIntersectingPairs > 0 {
		return nil, fmt.Errorf("build: boolean BSP produced invalid solid topology (boundary=%d non_manifold=%d orient=%d verts=%d rev=%d self_isect=%d); use volumetric boolean resolution",
			rep.BoundaryEdges, rep.NonManifoldEdges, rep.NonManifoldOrientationEdge, rep.NonManifoldVertices, rep.ReversedShells, rep.SelfIntersectingPairs)
	}
	u, err := out.ProjectUV(mesh.ProjBox, mesh.ProjectOptions{Axis: 1})
	if err != nil {
		return out, nil
	}
	return u, nil
}

// splitPolyTJunctions inserts any welded vertex from allPos that lies strictly
// on a polygon edge (within 1e-5 m) so adjoining faces share conforming edges.
func splitPolyTJunctions(ids []int32, allPos []mesh.Vec3) []int32 {
	const tol = 1e-5
	const tol2 = float64(tol * tol)
	out := make([]int32, 0, len(ids)+4)
	n := len(ids)
	for i := 0; i < n; i++ {
		ia := ids[i]
		ib := ids[(i+1)%n]
		out = append(out, ia)
		pa, pb := allPos[ia], allPos[ib]
		ab := mesh.Sub(pb, pa)
		len2 := mesh.Dot(ab, ab)
		if len2 < 1e-14 {
			continue
		}
		loX, hiX := math.Min(pa[0], pb[0])-tol, math.Max(pa[0], pb[0])+tol
		loY, hiY := math.Min(pa[1], pb[1])-tol, math.Max(pa[1], pb[1])+tol
		loZ, hiZ := math.Min(pa[2], pb[2])-tol, math.Max(pa[2], pb[2])+tol

		type hit struct {
			id int32
			t  float64
		}
		var mids []hit
		for k, pk := range allPos {
			ik := int32(k)
			if ik == ia || ik == ib {
				continue
			}
			if pk[0] < loX || pk[0] > hiX || pk[1] < loY || pk[1] > hiY || pk[2] < loZ || pk[2] > hiZ {
				continue
			}
			ap := mesh.Sub(pk, pa)
			t := mesh.Dot(ap, ab) / len2
			if t <= 1e-5 || t >= 1-1e-5 {
				continue
			}
			proj := mesh.Add(pa, mesh.Scale(ab, t))
			diff := mesh.Sub(pk, proj)
			if mesh.Dot(diff, diff) <= tol2 {
				mids = append(mids, hit{id: ik, t: t})
			}
		}
		for a := 1; a < len(mids); a++ {
			cur := mids[a]
			b := a - 1
			for b >= 0 && (mids[b].t > cur.t || (mids[b].t == cur.t && mids[b].id > cur.id)) {
				mids[b+1] = mids[b]
				b--
			}
			mids[b+1] = cur
		}
		for _, m := range mids {
			if out[len(out)-1] != m.id {
				out = append(out, m.id)
			}
		}
	}
	return out
}

// ---- Watertight BVH-SDF Dual Contouring CSG ---------------------------------

func meshToGeomTris(m *mesh.Mesh) []geom.Tri {
	tris := make([]geom.Tri, len(m.Tris))
	for i := range m.Tris {
		a, b, c := m.TriPositions(i)
		tris[i] = geom.Tri{a, b, c}
	}
	return tris
}

func booleanVolumetric(op BooleanOp, meshA, meshB *mesh.Mesh, res int) (*mesh.Mesh, error) {
	return BooleanVolumetricMulti(op, []*mesh.Mesh{meshA, meshB}, res)
}

// BooleanVolumetricMulti composes two or more closed solids in one signed-distance
// field pass using BVH-accelerated O(log N) distance + parity queries and extracts
// a single watertight mesh, avoiding iterative re-meshing drift across operands.
func BooleanVolumetricMulti(op BooleanOp, operands []*mesh.Mesh, res int) (*mesh.Mesh, error) {
	return BooleanVolumetricMultiCancel(op, operands, res, nil)
}

// BooleanVolumetricMultiCancel is BooleanVolumetricMulti with an optional
// cancellation hook checked per Z-slice and full solid-topology validation.
func BooleanVolumetricMultiCancel(op BooleanOp, operands []*mesh.Mesh, res int, cancel func() bool) (*mesh.Mesh, error) {
	if res < 8 || res > 160 {
		return nil, fmt.Errorf("build: volumetric boolean resolution %d must be in 8..160", res)
	}
	if len(operands) < 2 {
		return nil, errors.New("build: volumetric boolean requires at least 2 operands")
	}
	type opData struct {
		bvh    *geom.BVH
		lo, hi mesh.Vec3
	}
	ops := make([]opData, len(operands))
	for i, m := range operands {
		if m == nil || len(m.Tris) == 0 {
			return nil, fmt.Errorf("build: boolean operand %d is empty", i)
		}
		loI, hiI, okI := m.Bounds()
		if !okI {
			return nil, fmt.Errorf("build: boolean operand %d has empty bounds", i)
		}
		ops[i] = opData{
			bvh: geom.NewBVH(meshToGeomTris(m)),
			lo:  loI,
			hi:  hiI,
		}
	}

	lo, hi := ops[0].lo, ops[0].hi
	switch op {
	case BoolUnion:
		for i := 1; i < len(ops); i++ {
			for a := 0; a < 3; a++ {
				lo[a] = min(lo[a], ops[i].lo[a])
				hi[a] = max(hi[a], ops[i].hi[a])
			}
		}
	case BoolSubtract:
		// Result lies strictly inside operands[0].
	case BoolIntersect:
		for i := 1; i < len(ops); i++ {
			for a := 0; a < 3; a++ {
				lo[a] = max(lo[a], ops[i].lo[a])
				hi[a] = min(hi[a], ops[i].hi[a])
				if lo[a] >= hi[a] {
					return nil, errors.New("build: boolean intersect operands do not overlap")
				}
			}
		}
	default:
		return nil, fmt.Errorf("build: unknown boolean op %d", op)
	}

	evalOne := func(od opData, p mesh.Vec3) float64 {
		d := od.bvh.PointDistance(p)
		if od.bvh.PointInside(p) {
			return -d
		}
		return d
	}

	evalOp := func(p mesh.Vec3) float64 {
		d := evalOne(ops[0], p)
		for i := 1; i < len(ops); i++ {
			di := evalOne(ops[i], p)
			switch op {
			case BoolUnion:
				if di < d {
					d = di
				}
			case BoolSubtract:
				if -di > d {
					d = -di
				}
			case BoolIntersect:
				if di > d {
					d = di
				}
			}
		}
		return d
	}
	out, err := extractSurfaceNetsCancel(evalOp, lo, hi, res, mesh.Vec3{}, cancel)
	if err != nil {
		return nil, err
	}
	rep, cancelled := mesh.AnalyzeManufacturabilityCancel(out, cancel)
	if cancelled {
		return nil, errors.New("build: volumetric boolean cancelled")
	}
	if !rep.ValidVolume {
		return nil, fmt.Errorf("build: volumetric boolean produced invalid volume (watertight=%v boundary=%d non_manifold=%d reversed=%d self_intersect=%d inter_shell_intersect=%d); increase resolution",
			rep.Watertight, rep.BoundaryEdges, rep.NonManifoldEdges, rep.ReversedShells, rep.SelfIntersectingPairs, rep.AssemblyIntersectingPairs)
	}
	return out, nil
}
