package mesh

import (
	"math"
	"sort"

	"m31labs.dev/greenware/det"
)

// DefaultWeldToleranceM is the positional weld tolerance (1 micrometre) used
// when analyzing topological adjacency across UV/material seams.
const DefaultWeldToleranceM = 1e-6

// ManufacturabilityReport summarizes topological and geometric validity of a
// mesh for manufacturing (3D printing, CAD handoff) and asset QA.
// All accounting is strictly deterministic (sorted slices, no map iteration,
// FMA-free float64 products) and separates edge closure, solid validity, and
// multi-shell assembly contact.
type ManufacturabilityReport struct {
	WeldToleranceM             float64 `json:"weld_tolerance_m"`
	TriangleCount              int     `json:"triangle_count"`
	DegenerateTriangles        int     `json:"degenerate_triangles"`
	BoundaryEdges              int     `json:"boundary_edges"`
	NonManifoldEdges           int     `json:"non_manifold_edges"`
	NonManifoldOrientationEdge int     `json:"non_manifold_orientation_edges"`
	NonManifoldVertices        int     `json:"non_manifold_vertices"`
	ReversedNormalTriangles    int     `json:"reversed_normal_triangles"`
	InvalidIndices             int     `json:"invalid_indices"`
	InvalidPositions           int     `json:"invalid_positions"`
	ShellCount                 int     `json:"shell_count"`
	ConnectedShellCount        int     `json:"connected_shell_count"`
	ReversedShells             int     `json:"reversed_shells"`
	SelfIntersectingPairs      int     `json:"self_intersecting_pairs"`
	AssemblyIntersectingPairs  int     `json:"assembly_intersecting_pairs"`
	EdgeClosed                 bool    `json:"edge_closed"`
	Watertight                 bool    `json:"watertight"`
	ValidSolid                 bool    `json:"valid_solid"`
	ValidVolume                bool    `json:"valid_volume"`
	SurfaceAreaM2              float64 `json:"surface_area_m2"`
	SignedVolumeM3             float64 `json:"signed_volume_m3"`
}

// HasErrors reports structural faults that break downstream consumers.
func (r ManufacturabilityReport) HasErrors() bool {
	return r.InvalidIndices > 0 || r.InvalidPositions > 0 || r.DegenerateTriangles > 0 ||
		r.NonManifoldEdges > 0 || r.NonManifoldOrientationEdge > 0 || r.NonManifoldVertices > 0 ||
		r.ReversedShells > 0 || r.SelfIntersectingPairs > 0
}

// HasWarnings reports open boundaries or inverted shading normals.
func (r ManufacturabilityReport) HasWarnings() bool {
	return r.BoundaryEdges > 0 || r.ReversedNormalTriangles > 0
}

type quantVert struct{ x, y, z int64 }

func quantizeVert(v Vec3, eps float64) quantVert {
	return quantVert{
		x: int64(math.RoundToEven(v[0] / eps)),
		y: int64(math.RoundToEven(v[1] / eps)),
		z: int64(math.RoundToEven(v[2] / eps)),
	}
}

func quantVertLess(a, b quantVert) bool {
	if a.x != b.x {
		return a.x < b.x
	}
	if a.y != b.y {
		return a.y < b.y
	}
	return a.z < b.z
}

type directedEdgeRec struct {
	a, b   quantVert // canonical undirected endpoints: a < b
	dir    int8      // +1 if triangle half-edge went a->b, -1 if b->a
	triIdx int       // index into validTris
}

func makeDirectedEdgeRec(u, v quantVert, triIdx int) directedEdgeRec {
	if quantVertLess(u, v) {
		return directedEdgeRec{a: u, b: v, dir: 1, triIdx: triIdx}
	}
	return directedEdgeRec{a: v, b: u, dir: -1, triIdx: triIdx}
}

func directedEdgeLess(e1, e2 directedEdgeRec) bool {
	if e1.a != e2.a {
		return quantVertLess(e1.a, e2.a)
	}
	if e1.b != e2.b {
		return quantVertLess(e1.b, e2.b)
	}
	if e1.dir != e2.dir {
		return e1.dir < e2.dir
	}
	return e1.triIdx < e2.triIdx
}

type validTriData struct {
	a, b, c    Vec3
	ka, kb, kc quantVert
	lo, hi     Vec3
	signedVol  float64
	comp       int
}

type vertTriUse struct {
	v      quantVert
	triIdx int
	other1 quantVert
	other2 quantVert
}

// AnalyzeManufacturability inspects m deterministically with no map-iteration
// dependence: directed half-edge incidence (catching same-winding duplicate
// triangles), vertex-link manifoldness (catching bow-tie pinch vertices),
// topological connected-shell orientation (catching inverted shells), and
// within-shell vs inter-shell triangle intersections.
func AnalyzeManufacturability(m *Mesh) ManufacturabilityReport {
	rep, _ := AnalyzeManufacturabilityCancel(m, nil)
	return rep
}

// AnalyzeManufacturabilityCancel behaves like AnalyzeManufacturability while
// checking cancel periodically during the O(N log N) sweep-and-prune pass.
func AnalyzeManufacturabilityCancel(m *Mesh, cancel func() bool) (ManufacturabilityReport, bool) {
	if m == nil {
		return ManufacturabilityReport{WeldToleranceM: DefaultWeldToleranceM}, false
	}
	const weldEps = DefaultWeldToleranceM
	const areaEps = 1e-12

	rep := ManufacturabilityReport{
		WeldToleranceM: weldEps,
		ShellCount:     m.NumShells(),
	}
	validPos := make([]bool, len(m.Positions))
	for i, p := range m.Positions {
		ok := finiteF64(p[0]) && finiteF64(p[1]) && finiteF64(p[2])
		validPos[i] = ok
		if !ok {
			rep.InvalidPositions++
		}
	}

	validTris := make([]validTriData, 0, len(m.Tris))
	edges := make([]directedEdgeRec, 0, len(m.Tris)*3)
	vUses := make([]vertTriUse, 0, len(m.Tris)*3)

	for _, t := range m.Tris {
		if int(t[0]) < 0 || int(t[0]) >= len(m.Corners) ||
			int(t[1]) < 0 || int(t[1]) >= len(m.Corners) ||
			int(t[2]) < 0 || int(t[2]) >= len(m.Corners) {
			rep.InvalidIndices++
			continue
		}
		ca, cb, cc := m.Corners[t[0]], m.Corners[t[1]], m.Corners[t[2]]
		ia, ib, ic := int(ca.Pos), int(cb.Pos), int(cc.Pos)
		if ia < 0 || ia >= len(validPos) || !validPos[ia] ||
			ib < 0 || ib >= len(validPos) || !validPos[ib] ||
			ic < 0 || ic >= len(validPos) || !validPos[ic] {
			rep.InvalidIndices++
			continue
		}
		a, b, c := m.Positions[ia], m.Positions[ib], m.Positions[ic]
		ka, kb, kc := quantizeVert(a, weldEps), quantizeVert(b, weldEps), quantizeVert(c, weldEps)
		cross := Cross(Sub(b, a), Sub(c, a))
		clen := det.Sqrt(float64(cross[0]*cross[0]) + float64(cross[1]*cross[1]) + float64(cross[2]*cross[2]))
		if ka == kb || kb == kc || kc == ka || clen <= areaEps {
			rep.DegenerateTriangles++
			continue
		}
		ti := len(validTris)
		rep.TriangleCount++
		rep.SurfaceAreaM2 += float64(0.5 * clen)
		sv := Dot(a, Cross(b, c)) / 6.0
		rep.SignedVolumeM3 += sv

		lo := Vec3{math.Min(a[0], math.Min(b[0], c[0])), math.Min(a[1], math.Min(b[1], c[1])), math.Min(a[2], math.Min(b[2], c[2]))}
		hi := Vec3{math.Max(a[0], math.Max(b[0], c[0])), math.Max(a[1], math.Max(b[1], c[1])), math.Max(a[2], math.Max(b[2], c[2]))}
		validTris = append(validTris, validTriData{
			a: a, b: b, c: c, ka: ka, kb: kb, kc: kc,
			lo: lo, hi: hi, signedVol: sv, comp: -1,
		})

		edges = append(edges,
			makeDirectedEdgeRec(ka, kb, ti),
			makeDirectedEdgeRec(kb, kc, ti),
			makeDirectedEdgeRec(kc, ka, ti),
		)
		vUses = append(vUses,
			vertTriUse{v: ka, triIdx: ti, other1: kb, other2: kc},
			vertTriUse{v: kb, triIdx: ti, other1: kc, other2: ka},
			vertTriUse{v: kc, triIdx: ti, other1: ka, other2: kb},
		)

		triN := Vec3{cross[0] / clen, cross[1] / clen, cross[2] / clen}
		avgN := Add(Add(ca.Normal, cb.Normal), cc.Normal)
		al := det.Sqrt(float64(avgN[0]*avgN[0]) + float64(avgN[1]*avgN[1]) + float64(avgN[2]*avgN[2]))
		if al > 1e-9 {
			avgN = Vec3{avgN[0] / al, avgN[1] / al, avgN[2] / al}
			if Dot(triN, avgN) < -0.5 {
				rep.ReversedNormalTriangles++
			}
		}
	}

	if len(validTris) == 0 {
		return rep, false
	}

	// 1. Deterministic sorted directed-edge run-length counting + DSU shell grouping.
	dsuParent := make([]int, len(validTris))
	for i := range dsuParent {
		dsuParent[i] = i
	}
	var dsuFind func(int) int
	dsuFind = func(x int) int {
		for dsuParent[x] != x {
			dsuParent[x] = dsuParent[dsuParent[x]]
			x = dsuParent[x]
		}
		return x
	}
	dsuUnion := func(x, y int) {
		rx, ry := dsuFind(x), dsuFind(y)
		if rx != ry {
			if rx < ry {
				dsuParent[ry] = rx
			} else {
				dsuParent[rx] = ry
			}
		}
	}

	sort.Slice(edges, func(i, j int) bool { return directedEdgeLess(edges[i], edges[j]) })
	// Track which connected shells have any open boundary edge so we only check
	// reversed-shell volume on closed shells.
	shellHasBoundary := make([]bool, len(validTris))
	for i := 0; i < len(edges); {
		j := i + 1
		for j < len(edges) && edges[j].a == edges[i].a && edges[j].b == edges[i].b {
			j++
		}
		cnt := j - i
		firstTri := edges[i].triIdx
		for k := i + 1; k < j; k++ {
			dsuUnion(firstTri, edges[k].triIdx)
		}
		switch {
		case cnt == 1:
			rep.BoundaryEdges++
			shellHasBoundary[firstTri] = true
		case cnt == 2:
			// Directed half-edge orientation check: two valid adjacent triangles
			// MUST traverse their shared edge in opposite directions (+1 and -1).
			if edges[i].dir == edges[i+1].dir {
				rep.NonManifoldOrientationEdge++
			}
		default:
			rep.NonManifoldEdges++
		}
		i = j
	}

	// Assign canonical connected-component shell IDs and evaluate per-shell signed volume.
	rootToComp := make(map[int]int)
	var compVols []float64
	var compOpen []bool
	for ti := range validTris {
		r := dsuFind(ti)
		cid, ok := rootToComp[r]
		if !ok {
			cid = len(compVols)
			rootToComp[r] = cid
			compVols = append(compVols, 0)
			compOpen = append(compOpen, false)
		}
		validTris[ti].comp = cid
		compVols[cid] += validTris[ti].signedVol
		if shellHasBoundary[ti] {
			compOpen[cid] = true
		}
	}
	rep.ConnectedShellCount = len(compVols)
	// Classify closed shells with negative signed volume: if a negative-volume
	// closed shell lies wholly inside a positive-volume enclosing shell, it is a
	// valid inward-oriented enclosed cavity (e.g. a hollow void) rather than a
	// reversed solid. Positive-volume shells are always outward-oriented (even
	// when seated inside another part of a multi-shell assembly).
	compVerts := make([][]Vec3, len(compVols))
	for i := range validTris {
		cid := validTris[i].comp
		if compVols[cid] <= 1e-15 && !compOpen[cid] && len(compVerts[cid]) < 8 {
			compVerts[cid] = append(compVerts[cid], validTris[i].a)
		}
	}
	for cid := range compVols {
		if compOpen[cid] || compVols[cid] > 1e-15 {
			continue
		}
		isValidCavity := false
		if compVols[cid] < -1e-15 && len(compVerts[cid]) > 0 && len(compVols) > 1 {
			for other := range compVols {
				if other == cid || compOpen[other] || compVols[other] <= 1e-15 {
					continue
				}
				allInside := true
				for _, pt := range compVerts[cid] {
					if !pointInsideComponent(pt, validTris, other) {
						allInside = false
						break
					}
				}
				if allInside {
					isValidCavity = true
					break
				}
			}
		}
		if !isValidCavity {
			rep.ReversedShells++
		}
	}

	// 2. Vertex-link manifoldness check (catches bow-tie / pinch vertices where
	//    a vertex's incident triangles split into >= 2 disconnected fans).
	sort.Slice(vUses, func(i, j int) bool {
		if vUses[i].v != vUses[j].v {
			return quantVertLess(vUses[i].v, vUses[j].v)
		}
		return vUses[i].triIdx < vUses[j].triIdx
	})
	for i := 0; i < len(vUses); {
		j := i + 1
		for j < len(vUses) && vUses[j].v == vUses[i].v {
			j++
		}
		fan := vUses[i:j]
		if len(fan) > 1 && !vertexLinkConnected(fan) {
			rep.NonManifoldVertices++
		}
		i = j
	}

	// 3. Deterministic X-sweep AABB self-intersection vs assembly-contact check.
	order := make([]int, len(validTris))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := validTris[order[i]], validTris[order[j]]
		if a.lo[0] != b.lo[0] {
			return a.lo[0] < b.lo[0]
		}
		return order[i] < order[j]
	})
	const maxReportedIntersections = 256
	for ii := 0; ii < len(order); ii++ {
		if cancel != nil && (ii&63) == 0 && cancel() {
			return ManufacturabilityReport{WeldToleranceM: DefaultWeldToleranceM}, true
		}
		i := order[ii]
		ti := &validTris[i]
		for jj := ii + 1; jj < len(order); jj++ {
			j := order[jj]
			tj := &validTris[j]
			if tj.lo[0] > ti.hi[0]+weldEps {
				break
			}
			if tj.lo[1] > ti.hi[1]+weldEps || tj.hi[1] < ti.lo[1]-weldEps ||
				tj.lo[2] > ti.hi[2]+weldEps || tj.hi[2] < ti.lo[2]-weldEps {
				continue
			}
			shared := countSharedQuantVerts(ti, tj)
			if ti.comp == tj.comp && rep.SelfIntersectingPairs >= maxReportedIntersections {
				continue
			}
			if ti.comp != tj.comp && rep.AssemblyIntersectingPairs >= maxReportedIntersections {
				continue
			}
			hit := false
			switch shared {
			case 3:
				hit = true
			case 2:
				hit = twoSharedVertTrisIntersect(ti, tj)
			case 1:
				hit = singleSharedVertTrisIntersect(ti, tj)
			default:
				hit = nonAdjacentTrisIntersect(ti, tj)
			}
			if hit {
				if ti.comp == tj.comp {
					rep.SelfIntersectingPairs++
				} else {
					rep.AssemblyIntersectingPairs++
				}
			}
		}
	}

	rep.EdgeClosed = rep.TriangleCount > 0 &&
		rep.DegenerateTriangles == 0 &&
		rep.BoundaryEdges == 0 &&
		rep.NonManifoldEdges == 0 &&
		rep.NonManifoldOrientationEdge == 0 &&
		rep.InvalidIndices == 0 &&
		rep.InvalidPositions == 0

	rep.Watertight = rep.EdgeClosed &&
		rep.NonManifoldVertices == 0 &&
		rep.ReversedShells == 0 &&
		rep.SignedVolumeM3 > 0

	rep.ValidSolid = rep.Watertight && rep.SelfIntersectingPairs == 0
	rep.ValidVolume = rep.ValidSolid && rep.AssemblyIntersectingPairs == 0
	return rep, false
}

// vertexLinkConnected reports whether all triangles incident to a shared vertex
// form a single edge-connected fan (closed umbrella or single open fan).
func vertexLinkConnected(fan []vertTriUse) bool {
	n := len(fan)
	visited := make([]bool, n)
	queue := []int{0}
	visited[0] = true
	seen := 1
	for head := 0; head < len(queue); head++ {
		cur := fan[queue[head]]
		for k := 0; k < n; k++ {
			if visited[k] {
				continue
			}
			o := fan[k]
			if cur.other1 == o.other1 || cur.other1 == o.other2 ||
				cur.other2 == o.other1 || cur.other2 == o.other2 {
				visited[k] = true
				seen++
				queue = append(queue, k)
			}
		}
	}
	return seen == n
}

func countSharedQuantVerts(a, b *validTriData) int {
	av := [3]quantVert{a.ka, a.kb, a.kc}
	bv := [3]quantVert{b.ka, b.kb, b.kc}
	n := 0
	for _, x := range av {
		for _, y := range bv {
			if x == y {
				n++
				break
			}
		}
	}
	return n
}

// twoSharedVertTrisIntersect detects folded-back coplanar triangles sharing an
// edge (E0, E1) whose opposite vertices lie in the same plane on the SAME side
// of the shared edge, creating positive-area overlap.
func twoSharedVertTrisIntersect(a, b *validTriData) bool {
	av := [3]Vec3{a.a, a.b, a.c}
	ak := [3]quantVert{a.ka, a.kb, a.kc}
	bv := [3]Vec3{b.a, b.b, b.c}
	bk := [3]quantVert{b.ka, b.kb, b.kc}
	var sharedPts [2]Vec3
	nShared := 0
	oppA, oppB := -1, -1
	for i := 0; i < 3; i++ {
		found := false
		for j := 0; j < 3; j++ {
			if ak[i] == bk[j] {
				found = true
				break
			}
		}
		if found {
			if nShared < 2 {
				sharedPts[nShared] = av[i]
				nShared++
			}
		} else {
			oppA = i
		}
	}
	for j := 0; j < 3; j++ {
		found := false
		for i := 0; i < 3; i++ {
			if bk[j] == ak[i] {
				found = true
				break
			}
		}
		if !found {
			oppB = j
		}
	}
	if nShared != 2 || oppA < 0 || oppB < 0 {
		return false
	}
	e := Sub(sharedPts[1], sharedPts[0])
	va := Sub(av[oppA], sharedPts[0])
	vb := Sub(bv[oppB], sharedPts[0])
	na := Cross(e, va)
	nb := Cross(e, vb)
	la := Len(na)
	lb := Len(nb)
	if la <= 1e-18 || lb <= 1e-18 {
		return false
	}
	unA := Scale(na, 1.0/la)
	unB := Scale(nb, 1.0/lb)
	// Coplanar folded-back iff normals are parallel AND point in the SAME direction
	// relative to edge e = sharedPts[1]-sharedPts[0] (meaning oppA and oppB sit on
	// the same side of the shared edge line).
	cosAng := Dot(unA, unB)
	if cosAng < 1.0-1e-6 {
		return false
	}
	// Verify oppB actually lies in a's plane within tight geometric tolerance.
	planeDist := math.Abs(Dot(unA, vb))
	return planeDist <= 1e-6*max(Len(e), max(Len(va), Len(vb)))
}

// singleSharedVertTrisIntersect tests whether two triangles sharing exactly one
// vertex intersect beyond that shared corner (including coplanar 2D overlap!).
func singleSharedVertTrisIntersect(a, b *validTriData) bool {
	av := [3]Vec3{a.a, a.b, a.c}
	ak := [3]quantVert{a.ka, a.kb, a.kc}
	bv := [3]Vec3{b.a, b.b, b.c}
	bk := [3]quantVert{b.ka, b.kb, b.kc}
	sa, sb := -1, -1
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			if ak[i] == bk[j] {
				sa, sb = i, j
				break
			}
		}
	}
	if sa < 0 || sb < 0 {
		return false
	}
	sPt := av[sa]
	a1, a2 := av[(sa+1)%3], av[(sa+2)%3]
	b1, b2 := bv[(sb+1)%3], bv[(sb+2)%3]
	if segPiercesTri(a1, a2, b.a, b.b, b.c) || segPiercesTri(b1, b2, a.a, a.b, a.c) {
		return true
	}
	// Coplanar check: if both triangles lie in the same plane, test strict 2D
	// interior overlap (ignoring the single shared corner sPt).
	na := Cross(Sub(a1, sPt), Sub(a2, sPt))
	la := Len(na)
	if la <= 1e-18 {
		return false
	}
	unA := Scale(na, 1.0/la)
	scale := max(Len(Sub(a1, sPt)), max(Len(Sub(a2, sPt)), max(Len(Sub(b1, sPt)), Len(Sub(b2, sPt)))))
	tol := float64(1e-6 * scale)
	if math.Abs(Dot(unA, Sub(b1, sPt))) > tol || math.Abs(Dot(unA, Sub(b2, sPt))) > tol {
		return false
	}
	ax, ay, az := math.Abs(unA[0]), math.Abs(unA[1]), math.Abs(unA[2])
	uAxis, vAxis := 0, 1
	if ax >= ay && ax >= az {
		uAxis, vAxis = 1, 2
	} else if ay >= az {
		uAxis, vAxis = 0, 2
	}
	proj := func(v Vec3) [2]float64 { return [2]float64{v[uAxis], v[vAxis]} }
	ps := proj(sPt)
	pa := [3][2]float64{ps, proj(a1), proj(a2)}
	pb := [3][2]float64{ps, proj(b1), proj(b2)}
	cross2 := func(o, p, q [2]float64) float64 {
		return float64((p[0]-o[0])*(q[1]-o[1])) - float64((p[1]-o[1])*(q[0]-o[0]))
	}
	inTriStrict := func(pt [2]float64, t [3][2]float64) bool {
		c0 := cross2(t[0], t[1], pt)
		c1 := cross2(t[1], t[2], pt)
		c2 := cross2(t[2], t[0], pt)
		eps := float64(1e-9 * float64(scale*scale))
		return (c0 > eps && c1 > eps && c2 > eps) || (c0 < -eps && c1 < -eps && c2 < -eps)
	}
	// Opposite vertices or centroids strictly inside the other triangle.
	aCen := [2]float64{(pa[0][0] + pa[1][0] + pa[2][0]) / 3, (pa[0][1] + pa[1][1] + pa[2][1]) / 3}
	bCen := [2]float64{(pb[0][0] + pb[1][0] + pb[2][0]) / 3, (pb[0][1] + pb[1][1] + pb[2][1]) / 3}
	if inTriStrict(pa[1], pb) || inTriStrict(pa[2], pb) || inTriStrict(aCen, pb) ||
		inTriStrict(pb[1], pa) || inTriStrict(pb[2], pa) || inTriStrict(bCen, pa) {
		return true
	}
	// Proper 2D crossings between non-shared edges.
	segCross := func(u1, u2, v1, v2 [2]float64) bool {
		eps := float64(1e-9 * float64(scale*scale))
		d1 := cross2(u1, u2, v1)
		d2 := cross2(u1, u2, v2)
		d3 := cross2(v1, v2, u1)
		d4 := cross2(v1, v2, u2)
		return ((d1 > eps && d2 < -eps) || (d1 < -eps && d2 > eps)) &&
			((d3 > eps && d4 < -eps) || (d3 < -eps && d4 > eps))
	}
	// Test opposite edges against all edges of the other triangle.
	for j := 0; j < 3; j++ {
		if segCross(pa[1], pa[2], pb[j], pb[(j+1)%3]) || segCross(pb[1], pb[2], pa[j], pa[(j+1)%3]) {
			return true
		}
	}
	return false
}

func pointInsideComponent(pt Vec3, tris []validTriData, comp int) bool {
	dirs := [3]Vec3{
		Normalize(Vec3{1.0, 0.13729, 0.21947}),
		Normalize(Vec3{0.19381, 1.0, 0.27183}),
		Normalize(Vec3{0.23147, 0.16180, 1.0}),
	}
	votes := 0
	for _, dir := range dirs {
		hits := 0
		for i := range tris {
			if tris[i].comp != comp {
				continue
			}
			t := &tris[i]
			e1 := Sub(t.b, t.a)
			e2 := Sub(t.c, t.a)
			pv := Cross(dir, e2)
			d := Dot(e1, pv)
			if d > -1e-14 && d < 1e-14 {
				continue
			}
			inv := 1.0 / d
			s := Sub(pt, t.a)
			u := float64(Dot(s, pv) * inv)
			if u < 0 || u > 1 {
				continue
			}
			qv := Cross(s, e1)
			v := float64(Dot(dir, qv) * inv)
			if v < 0 || u+v > 1 {
				continue
			}
			if float64(Dot(e2, qv)*inv) > 1e-9 {
				hits++
			}
		}
		if hits%2 == 1 {
			votes++
		}
	}
	return votes >= 2
}

func nonAdjacentTrisIntersect(a, b *validTriData) bool {
	// Test each edge of a against triangle b, and each edge of b against a.
	if segPiercesTri(a.a, a.b, b.a, b.b, b.c) ||
		segPiercesTri(a.b, a.c, b.a, b.b, b.c) ||
		segPiercesTri(a.c, a.a, b.a, b.b, b.c) {
		return true
	}
	if segPiercesTri(b.a, b.b, a.a, a.b, a.c) ||
		segPiercesTri(b.b, b.c, a.a, a.b, a.c) ||
		segPiercesTri(b.c, b.a, a.a, a.b, a.c) {
		return true
	}
	// Coplanar overlap test: if all vertices of b lie on a's plane (within 1e-6),
	// project to dominant 2D axes and check interior overlap.
	na := Cross(Sub(a.b, a.a), Sub(a.c, a.a))
	nl := det.Sqrt(float64(na[0]*na[0]) + float64(na[1]*na[1]) + float64(na[2]*na[2]))
	if nl > 1e-12 {
		un := Vec3{na[0] / nl, na[1] / nl, na[2] / nl}
		da := Dot(un, a.a)
		if math.Abs(Dot(un, b.a)-da) < 1e-6 &&
			math.Abs(Dot(un, b.b)-da) < 1e-6 &&
			math.Abs(Dot(un, b.c)-da) < 1e-6 {
			return coplanarTrisOverlap2D(a, b, un)
		}
	}
	return false
}

func coplanarTrisOverlap2D(a, b *validTriData, n Vec3) bool {
	// Drop dominant normal axis to project cleanly into 2D.
	ax, ay := 0, 1
	nx, ny, nz := math.Abs(n[0]), math.Abs(n[1]), math.Abs(n[2])
	if nx >= ny && nx >= nz {
		ax, ay = 1, 2
	} else if ny >= nx && ny >= nz {
		ax, ay = 0, 2
	}
	pa := [3][2]float64{{a.a[ax], a.a[ay]}, {a.b[ax], a.b[ay]}, {a.c[ax], a.c[ay]}}
	pb := [3][2]float64{{b.a[ax], b.a[ay]}, {b.b[ax], b.b[ay]}, {b.c[ax], b.c[ay]}}
	cross2 := func(o, u, v [2]float64) float64 {
		return float64((u[0]-o[0])*(v[1]-o[1])) - float64((u[1]-o[1])*(v[0]-o[0]))
	}
	ptStrictlyInside := func(p [2]float64, t [3][2]float64) bool {
		c0 := cross2(t[0], t[1], p)
		c1 := cross2(t[1], t[2], p)
		c2 := cross2(t[2], t[0], p)
		const eps = 1e-9
		return (c0 > eps && c1 > eps && c2 > eps) || (c0 < -eps && c1 < -eps && c2 < -eps)
	}
	// Check centroids & vertices strictly inside the other triangle.
	ca := [2]float64{(pa[0][0] + pa[1][0] + pa[2][0]) / 3.0, (pa[0][1] + pa[1][1] + pa[2][1]) / 3.0}
	cb := [2]float64{(pb[0][0] + pb[1][0] + pb[2][0]) / 3.0, (pb[0][1] + pb[1][1] + pb[2][1]) / 3.0}
	if ptStrictlyInside(ca, pb) || ptStrictlyInside(cb, pa) {
		return true
	}
	for i := 0; i < 3; i++ {
		if ptStrictlyInside(pa[i], pb) || ptStrictlyInside(pb[i], pa) {
			return true
		}
	}
	// Proper 2D segment crossings between edges of a and b.
	for i := 0; i < 3; i++ {
		u1, u2 := pa[i], pa[(i+1)%3]
		for j := 0; j < 3; j++ {
			v1, v2 := pb[j], pb[(j+1)%3]
			d1 := cross2(u1, u2, v1)
			d2 := cross2(u1, u2, v2)
			d3 := cross2(v1, v2, u1)
			d4 := cross2(v1, v2, u2)
			if ((d1 > 1e-9 && d2 < -1e-9) || (d1 < -1e-9 && d2 > 1e-9)) &&
				((d3 > 1e-9 && d4 < -1e-9) || (d3 < -1e-9 && d4 > 1e-9)) {
				return true
			}
		}
	}
	return false
}

func segPiercesTri(p, q, a, b, c Vec3) bool {
	d := Sub(q, p)
	e1 := Sub(b, a)
	e2 := Sub(c, a)
	h := Cross(d, e2)
	detv := Dot(e1, h)
	if detv > -1e-14 && detv < 1e-14 {
		return false
	}
	invDet := 1.0 / detv
	s := Sub(p, a)
	u := float64(Dot(s, h) * invDet)
	if u < -1e-7 || u > 1+1e-7 {
		return false
	}
	qv := Cross(s, e1)
	v := float64(Dot(d, qv) * invDet)
	if v < -1e-7 || u+v > 1+1e-7 {
		return false
	}
	t := float64(Dot(e2, qv) * invDet)
	return t > 1e-7 && t < 1-1e-7
}

func finiteF64(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}
