// Package geom measures triangle soups: the distance between two triangles and
// the least distance between two sets of them, found with a bounding-volume
// tree. It is the kernel of the fit check (language reference 5.8): the gap
// between a mounted gear and the host's posed skin.
//
// Every floating-point multiply is wrapped in float64(...), which forbids a
// fused multiply-add on arm64, so amd64 and arm64 give the same bits.
package geom

import (
	"math"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// Vec is a 3D point.
type Vec = mesh.Vec3

// Tri is a triangle by its three corners.
type Tri [3]Vec

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

// segmentHitsTri reports whether the segment p-q pierces the triangle
// (Moeller-Trumbore, edges inclusive).
func segmentHitsTri(p, q Vec, tr Tri) bool {
	d := mesh.Sub(q, p)
	e1, e2 := mesh.Sub(tr[1], tr[0]), mesh.Sub(tr[2], tr[0])
	pv := mesh.Cross(d, e2)
	det := mesh.Dot(e1, pv)
	if det > -1e-18 && det < 1e-18 {
		return false
	}
	inv := 1 / det
	s := mesh.Sub(p, tr[0])
	u := float64(mesh.Dot(s, pv) * inv)
	if u < -1e-9 || u > 1+1e-9 {
		return false
	}
	qv := mesh.Cross(s, e1)
	v := float64(mesh.Dot(d, qv) * inv)
	if v < -1e-9 || u+v > 1+1e-9 {
		return false
	}
	t := float64(mesh.Dot(e2, qv) * inv)
	return t >= 0 && t <= 1
}

// closestOnTri is the point of triangle abc nearest p (Ericson, Real-Time
// Collision Detection, 5.1.5).
func closestOnTri(p, a, b, c Vec) Vec {
	ab, ac, ap := mesh.Sub(b, a), mesh.Sub(c, a), mesh.Sub(p, a)
	d1, d2 := mesh.Dot(ab, ap), mesh.Dot(ac, ap)
	if d1 <= 0 && d2 <= 0 {
		return a
	}
	bp := mesh.Sub(p, b)
	d3, d4 := mesh.Dot(ab, bp), mesh.Dot(ac, bp)
	if d3 >= 0 && d4 <= d3 {
		return b
	}
	vc := float64(d1*d4) - float64(d3*d2)
	if vc <= 0 && d1 >= 0 && d3 <= 0 {
		return mesh.Add(a, mesh.Scale(ab, d1/(d1-d3)))
	}
	cp := mesh.Sub(p, c)
	d5, d6 := mesh.Dot(ab, cp), mesh.Dot(ac, cp)
	if d6 >= 0 && d5 <= d6 {
		return c
	}
	vb := float64(d5*d2) - float64(d1*d6)
	if vb <= 0 && d2 >= 0 && d6 <= 0 {
		return mesh.Add(a, mesh.Scale(ac, d2/(d2-d6)))
	}
	va := float64(d3*d6) - float64(d5*d4)
	if va <= 0 && (d4-d3) >= 0 && (d5-d6) >= 0 {
		w := (d4 - d3) / ((d4 - d3) + (d5 - d6))
		return mesh.Add(b, mesh.Scale(mesh.Sub(c, b), w))
	}
	den := 1 / (va + vb + vc)
	return mesh.Add(a, mesh.Add(mesh.Scale(ab, float64(vb*den)), mesh.Scale(ac, float64(vc*den))))
}

// PointTriDistance is the distance from p to the triangle.
func PointTriDistance(p Vec, tr Tri) float64 {
	return mesh.Len(mesh.Sub(p, closestOnTri(p, tr[0], tr[1], tr[2])))
}

// segSegDistance is the distance between segments p1-q1 and p2-q2 (Ericson,
// 5.1.9).
func segSegDistance(p1, q1, p2, q2 Vec) float64 {
	d1, d2, r := mesh.Sub(q1, p1), mesh.Sub(q2, p2), mesh.Sub(p1, p2)
	a, e, f := mesh.Dot(d1, d1), mesh.Dot(d2, d2), mesh.Dot(d2, r)
	const eps = 1e-18
	var s, t float64
	switch {
	case a <= eps && e <= eps:
		return mesh.Len(r)
	case a <= eps:
		s, t = 0, clamp01(f/e)
	default:
		c := mesh.Dot(d1, r)
		if e <= eps {
			t, s = 0, clamp01(-c/a)
		} else {
			b := mesh.Dot(d1, d2)
			den := float64(a*e) - float64(b*b)
			if den > 0 {
				s = clamp01((float64(b*f) - float64(c*e)) / den)
			}
			t = (float64(b*s) + f) / e
			switch {
			case t < 0:
				t, s = 0, clamp01(-c/a)
			case t > 1:
				t, s = 1, clamp01((b-c)/a)
			}
		}
	}
	c1 := mesh.Add(p1, mesh.Scale(d1, s))
	c2 := mesh.Add(p2, mesh.Scale(d2, t))
	return mesh.Len(mesh.Sub(c1, c2))
}

// TriDistance is the least distance between two triangle surfaces: zero when
// they intersect, otherwise reached between two edges or between a corner and
// the other triangle.
func TriDistance(a, b Tri) float64 {
	for i := 0; i < 3; i++ {
		if segmentHitsTri(a[i], a[(i+1)%3], b) || segmentHitsTri(b[i], b[(i+1)%3], a) {
			return 0
		}
	}
	best := math.Inf(1)
	for i := 0; i < 3; i++ {
		best = math.Min(best, math.Min(PointTriDistance(a[i], b), PointTriDistance(b[i], a)))
		for j := 0; j < 3; j++ {
			best = math.Min(best, segSegDistance(a[i], a[(i+1)%3], b[j], b[(j+1)%3]))
		}
	}
	return best
}

// box is an axis-aligned bounding box.
type box struct{ lo, hi Vec }

func (b box) union(o box) box {
	for k := 0; k < 3; k++ {
		b.lo[k] = math.Min(b.lo[k], o.lo[k])
		b.hi[k] = math.Max(b.hi[k], o.hi[k])
	}
	return b
}

// boxDistance is the least distance between two boxes (zero when they touch).
func boxDistance(a, b box) float64 {
	var s float64
	for k := 0; k < 3; k++ {
		var d float64
		switch {
		case a.hi[k] < b.lo[k]:
			d = b.lo[k] - a.hi[k]
		case b.hi[k] < a.lo[k]:
			d = a.lo[k] - b.hi[k]
		}
		s += float64(d * d)
	}
	return det.Sqrt(s)
}

func triBox(t Tri) box {
	b := box{lo: t[0], hi: t[0]}
	for _, p := range t[1:] {
		for k := 0; k < 3; k++ {
			b.lo[k] = math.Min(b.lo[k], p[k])
			b.hi[k] = math.Max(b.hi[k], p[k])
		}
	}
	return b
}

const leafSize = 4

type node struct {
	box         box
	left, right int32 // children, or -1 for a leaf
	first, n    int32 // a leaf's range in the BVH's order
}

// BVH is a bounding-volume tree over a set of triangles.
type BVH struct {
	tris  []Tri
	order []int32 // triangle indices, leaf ranges are contiguous
	nodes []node
}

// NewBVH builds a tree by median split on the longest axis of the triangle
// centroids. The tree depends only on the triangles and their order.
func NewBVH(tris []Tri) *BVH {
	b := &BVH{tris: tris, order: make([]int32, len(tris))}
	for i := range b.order {
		b.order[i] = int32(i)
	}
	if len(tris) > 0 {
		b.build(0, len(tris))
	}
	return b
}

func (b *BVH) build(first, end int) int32 {
	bx := triBox(b.tris[b.order[first]])
	cl, ch := centroid(b.tris[b.order[first]]), centroid(b.tris[b.order[first]])
	for _, i := range b.order[first+1 : end] {
		bx = bx.union(triBox(b.tris[i]))
		c := centroid(b.tris[i])
		for k := 0; k < 3; k++ {
			cl[k], ch[k] = math.Min(cl[k], c[k]), math.Max(ch[k], c[k])
		}
	}
	idx := int32(len(b.nodes))
	b.nodes = append(b.nodes, node{box: bx, left: -1, right: -1, first: int32(first), n: int32(end - first)})
	if end-first <= leafSize {
		return idx
	}
	axis := 0
	for k := 1; k < 3; k++ {
		if ch[k]-cl[k] > ch[axis]-cl[axis] {
			axis = k
		}
	}
	sub := b.order[first:end]
	sort.SliceStable(sub, func(i, j int) bool { return centroid(b.tris[sub[i]])[axis] < centroid(b.tris[sub[j]])[axis] })
	mid := first + (end-first)/2
	l := b.build(first, mid)
	r := b.build(mid, end)
	b.nodes[idx].left, b.nodes[idx].right, b.nodes[idx].n = l, r, 0
	return idx
}

func centroid(t Tri) Vec {
	return Vec{(t[0][0] + t[1][0] + t[2][0]) / 3, (t[0][1] + t[1][1] + t[2][1]) / 3, (t[0][2] + t[1][2] + t[2][2]) / 3}
}

// Result is the closest pair found by MinDistance.
type Result struct {
	Distance float64
	// A and B are the indices of the triangles in the two sets.
	A, B int
	// Found is false when no pair is closer than the limit.
	Found bool
}

// MinDistance returns the closest pair of triangles, one from each tree,
// among pairs closer than limit. A pair at exactly limit is not found. Ties
// keep the first pair met, which is the same on every machine.
func MinDistance(x, y *BVH, limit float64) Result {
	r := Result{Distance: limit}
	if len(x.nodes) == 0 || len(y.nodes) == 0 {
		return r
	}
	var rec func(a, b int32)
	rec = func(a, b int32) {
		na, nb := &x.nodes[a], &y.nodes[b]
		if boxDistance(na.box, nb.box) >= r.Distance {
			return
		}
		switch {
		case na.left < 0 && nb.left < 0:
			for _, i := range x.order[na.first : na.first+na.n] {
				for _, j := range y.order[nb.first : nb.first+nb.n] {
					if r.Distance == 0 {
						return
					}
					if d := TriDistance(x.tris[i], y.tris[j]); d < r.Distance {
						r = Result{Distance: d, A: int(i), B: int(j), Found: true}
					}
				}
			}
		case nb.left < 0 || (na.left >= 0 && boxVolume(na.box) >= boxVolume(nb.box)):
			rec(na.left, b)
			rec(na.right, b)
		default:
			rec(a, nb.left)
			rec(a, nb.right)
		}
	}
	rec(0, 0)
	return r
}

func boxVolume(b box) float64 {
	return float64((b.hi[0]-b.lo[0])*(b.hi[1]-b.lo[1])) + float64((b.hi[2]-b.lo[2])*0.001)
}

// PointDistance returns the shortest Euclidean distance from p to any triangle
// in the BVH, or +Inf if the BVH is empty.
func (b *BVH) PointDistance(p Vec) float64 {
	if len(b.nodes) == 0 {
		return math.Inf(1)
	}
	pb := box{lo: p, hi: p}
	best := math.Inf(1)
	var rec func(idx int32)
	rec = func(idx int32) {
		n := &b.nodes[idx]
		if boxDistance(pb, n.box) >= best {
			return
		}
		if n.left < 0 {
			for _, i := range b.order[n.first : n.first+n.n] {
				if d := PointTriDistance(p, b.tris[i]); d < best {
					best = d
					if best == 0 {
						return
					}
				}
			}
			return
		}
		dl := boxDistance(pb, b.nodes[n.left].box)
		dr := boxDistance(pb, b.nodes[n.right].box)
		if dl <= dr {
			if dl < best {
				rec(n.left)
			}
			if dr < best {
				rec(n.right)
			}
		} else {
			if dr < best {
				rec(n.right)
			}
			if dl < best {
				rec(n.left)
			}
		}
	}
	rec(0)
	return best
}

// rayHitsBox checks whether the ray orig + t*dir (t in [minT, maxT]) intersects bx.
func rayHitsBox(orig, dir Vec, bx box, minT, maxT float64) bool {
	tmin, tmax := minT, maxT
	for k := 0; k < 3; k++ {
		if dir[k] == 0 {
			if orig[k] < bx.lo[k] || orig[k] > bx.hi[k] {
				return false
			}
			continue
		}
		inv := 1.0 / dir[k]
		t0 := float64((bx.lo[k] - orig[k]) * inv)
		t1 := float64((bx.hi[k] - orig[k]) * inv)
		if t0 > t1 {
			t0, t1 = t1, t0
		}
		if t0 > tmin {
			tmin = t0
		}
		if t1 < tmax {
			tmax = t1
		}
		if tmax < tmin {
			return false
		}
	}
	return true
}

func vecLess(a, b Vec) bool {
	if a[0] != b[0] {
		return a[0] < b[0]
	}
	if a[1] != b[1] {
		return a[1] < b[1]
	}
	return a[2] < b[2]
}

// rayTriIntersect returns (t, hit) for ray orig + t*dir (t > minT, t <= maxT).
// When halfOpen is true, shared triangle boundaries use deterministic
// coordinate-ordered edge ownership so parity rays never double-count edges.
func rayTriIntersect(orig, dir Vec, tr Tri, minT, maxT float64, halfOpen bool) (float64, bool) {
	e1 := mesh.Sub(tr[1], tr[0])
	e2 := mesh.Sub(tr[2], tr[0])
	pv := mesh.Cross(dir, e2)
	d := mesh.Dot(e1, pv)
	if d > -1e-14 && d < 1e-14 {
		return 0, false
	}
	inv := 1.0 / d
	s := mesh.Sub(orig, tr[0])
	u := float64(mesh.Dot(s, pv) * inv)
	if u < 0 || u > 1 {
		return 0, false
	}
	qv := mesh.Cross(s, e1)
	v := float64(mesh.Dot(dir, qv) * inv)
	if v < 0 || u+v > 1 {
		return 0, false
	}
	if halfOpen {
		w := 1.0 - u - v
		// Half-open boundary tie-break using each triangle's consistent CCW
		// directed edge order:
		//   v == 0 -> edge tr[0] -> tr[1]
		//   w == 0 -> edge tr[1] -> tr[2]
		//   u == 0 -> edge tr[2] -> tr[0]
		// Adjacent consistently-wound triangles traverse their shared edge in
		// opposite directions, so vecLess(start, end) is strictly mutually exclusive.
		if v == 0 && !vecLess(tr[0], tr[1]) {
			return 0, false
		}
		if w == 0 && !vecLess(tr[1], tr[2]) {
			return 0, false
		}
		if u == 0 && !vecLess(tr[2], tr[0]) {
			return 0, false
		}
	}
	t := float64(mesh.Dot(e2, qv) * inv)
	if t <= minT || t > maxT {
		return 0, false
	}
	return t, true
}

// RayCast returns the closest intersection distance t in (minT, maxT] and the
// hit triangle index along orig + t*dir, or hit=false if none.
func (b *BVH) RayCast(orig, dir Vec, minT, maxT float64) (t float64, triIdx int, hit bool) {
	if len(b.nodes) == 0 {
		return 0, -1, false
	}
	bestT := maxT
	bestIdx := -1
	var rec func(idx int32)
	rec = func(idx int32) {
		n := &b.nodes[idx]
		if !rayHitsBox(orig, dir, n.box, minT, bestT) {
			return
		}
		if n.left < 0 {
			for _, i := range b.order[n.first : n.first+n.n] {
				if ht, ok := rayTriIntersect(orig, dir, b.tris[i], minT, bestT, false); ok {
					if ht < bestT || (ht == bestT && (bestIdx < 0 || int(i) < bestIdx)) {
						bestT = ht
						bestIdx = int(i)
					}
				}
			}
			return
		}
		rec(n.left)
		rec(n.right)
	}
	rec(0)
	if bestIdx < 0 {
		return 0, -1, false
	}
	return bestT, bestIdx, true
}

// RayParity counts intersections of ray orig + t*dir (t > 1e-9) with all
// triangles in the BVH in O(log N) expected time using deterministic half-open
// edge tie-breaking.
func (b *BVH) RayParity(orig, dir Vec) int {
	if len(b.nodes) == 0 {
		return 0
	}
	inf := math.Inf(1)
	hits := 0
	var rec func(idx int32)
	rec = func(idx int32) {
		n := &b.nodes[idx]
		if !rayHitsBox(orig, dir, n.box, 1e-9, inf) {
			return
		}
		if n.left < 0 {
			for _, i := range b.order[n.first : n.first+n.n] {
				if _, ok := rayTriIntersect(orig, dir, b.tris[i], 1e-9, inf, true); ok {
					hits++
				}
			}
			return
		}
		rec(n.left)
		rec(n.right)
	}
	rec(0)
	return hits
}

// PointInside tests whether p lies strictly inside a closed triangle mesh using
// BVH-accelerated 3-ray majority parity along fixed irrational directions.
func (b *BVH) PointInside(p Vec) bool {
	if len(b.nodes) == 0 {
		return false
	}
	root := b.nodes[0].box
	if p[0] < root.lo[0] || p[0] > root.hi[0] ||
		p[1] < root.lo[1] || p[1] > root.hi[1] ||
		p[2] < root.lo[2] || p[2] > root.hi[2] {
		return false
	}
	dirs := [3]Vec{
		mesh.Normalize(Vec{1.0, 0.13729, 0.21947}),
		mesh.Normalize(Vec{0.19381, 1.0, 0.27183}),
		mesh.Normalize(Vec{0.23147, 0.16180, 1.0}),
	}
	insideVotes := 0
	for _, dir := range dirs {
		if b.RayParity(p, dir)%2 == 1 {
			insideVotes++
		}
	}
	return insideVotes >= 2
}

// ClosestPoint returns the closest point on the BVH triangle surface to p,
// its Euclidean distance, and the winning triangle index (-1 if empty).
func (b *BVH) ClosestPoint(p Vec) (closest Vec, dist float64, triIdx int) {
	if len(b.nodes) == 0 {
		return Vec{}, math.Inf(1), -1
	}
	pb := box{lo: p, hi: p}
	best := math.Inf(1)
	bestIdx := -1
	var bestPt Vec
	var rec func(idx int32)
	rec = func(idx int32) {
		n := &b.nodes[idx]
		if boxDistance(pb, n.box) >= best {
			return
		}
		if n.left < 0 {
			for _, i := range b.order[n.first : n.first+n.n] {
				tr := b.tris[i]
				q := closestOnTri(p, tr[0], tr[1], tr[2])
				d := mesh.Len(mesh.Sub(p, q))
				if d < best || (d == best && (bestIdx < 0 || int(i) < bestIdx)) {
					best = d
					bestPt = q
					bestIdx = int(i)
					if best == 0 {
						return
					}
				}
			}
			return
		}
		dl := boxDistance(pb, b.nodes[n.left].box)
		dr := boxDistance(pb, b.nodes[n.right].box)
		if dl <= dr {
			if dl < best {
				rec(n.left)
			}
			if dr < best {
				rec(n.right)
			}
		} else {
			if dr < best {
				rec(n.right)
			}
			if dl < best {
				rec(n.left)
			}
		}
	}
	rec(0)
	return bestPt, best, bestIdx
}

// segSegClosest returns the closest points (c1 on p1-q1, c2 on p2-q2) and their distance.
func segSegClosest(p1, q1, p2, q2 Vec) (Vec, Vec, float64) {
	d1, d2, r := mesh.Sub(q1, p1), mesh.Sub(q2, p2), mesh.Sub(p1, p2)
	a, e, f := mesh.Dot(d1, d1), mesh.Dot(d2, d2), mesh.Dot(d2, r)
	const eps = 1e-18
	var s, t float64
	switch {
	case a <= eps && e <= eps:
		return p1, p2, mesh.Len(r)
	case a <= eps:
		s, t = 0, clamp01(f/e)
	default:
		c := mesh.Dot(d1, r)
		if e <= eps {
			t, s = 0, clamp01(-c/a)
		} else {
			b := mesh.Dot(d1, d2)
			den := float64(a*e) - float64(b*b)
			if den > 0 {
				s = clamp01((float64(b*f) - float64(c*e)) / den)
			}
			t = (float64(b*s) + f) / e
			switch {
			case t < 0:
				t, s = 0, clamp01(-c/a)
			case t > 1:
				t, s = 1, clamp01((b-c)/a)
			}
		}
	}
	c1 := mesh.Add(p1, mesh.Scale(d1, s))
	c2 := mesh.Add(p2, mesh.Scale(d2, t))
	return c1, c2, mesh.Len(mesh.Sub(c1, c2))
}

func segmentTriHitPoint(p, q Vec, tr Tri) (Vec, bool) {
	d := mesh.Sub(q, p)
	e1, e2 := mesh.Sub(tr[1], tr[0]), mesh.Sub(tr[2], tr[0])
	pv := mesh.Cross(d, e2)
	dt := mesh.Dot(e1, pv)
	if dt > -1e-18 && dt < 1e-18 {
		return Vec{}, false
	}
	inv := 1 / dt
	s := mesh.Sub(p, tr[0])
	u := float64(mesh.Dot(s, pv) * inv)
	if u < -1e-9 || u > 1+1e-9 {
		return Vec{}, false
	}
	qv := mesh.Cross(s, e1)
	v := float64(mesh.Dot(d, qv) * inv)
	if v < -1e-9 || u+v > 1+1e-9 {
		return Vec{}, false
	}
	t := float64(mesh.Dot(e2, qv) * inv)
	if t < 0 || t > 1 {
		return Vec{}, false
	}
	return mesh.Add(p, mesh.Scale(d, t)), true
}

// TriClosestPair returns witness points (pA on a, pB on b) achieving TriDistance(a, b).
func TriClosestPair(a, b Tri) (pA, pB Vec, dist float64) {
	for i := 0; i < 3; i++ {
		if hit, ok := segmentTriHitPoint(a[i], a[(i+1)%3], b); ok {
			return hit, hit, 0
		}
		if hit, ok := segmentTriHitPoint(b[i], b[(i+1)%3], a); ok {
			return hit, hit, 0
		}
	}
	best := math.Inf(1)
	for i := 0; i < 3; i++ {
		qb := closestOnTri(a[i], b[0], b[1], b[2])
		if d := mesh.Len(mesh.Sub(a[i], qb)); d < best {
			best, pA, pB = d, a[i], qb
		}
		qa := closestOnTri(b[i], a[0], a[1], a[2])
		if d := mesh.Len(mesh.Sub(qa, b[i])); d < best {
			best, pA, pB = d, qa, b[i]
		}
		for j := 0; j < 3; j++ {
			c1, c2, d := segSegClosest(a[i], a[(i+1)%3], b[j], b[(j+1)%3])
			if d < best {
				best, pA, pB = d, c1, c2
			}
		}
	}
	return pA, pB, best
}

// Tris returns the triangle slice held by the BVH.
func (b *BVH) Tris() []Tri { return b.tris }
