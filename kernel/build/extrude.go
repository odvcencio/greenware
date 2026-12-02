package build

import (
	"errors"
	"fmt"
	"math"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// ExtrudeParams describes a 2D simple polygon extruded along Axis through
// [-Depth/2, +Depth/2] and moved to Centre. Profile points are (x, z) in the
// cross-section plane perpendicular to +Y (before Axis rotation).
type ExtrudeParams struct {
	Centre   mesh.Vec3
	Axis     Axis
	Profile  [][2]float64
	Holes    [][][2]float64 // optional inner hole loops (automatically oriented opposite outer loop)
	Depth    float64
	Segments int     // height divisions along the extrusion (>= 1, default 1)
	Twist    float64 // total twist in radians from bottom to top
	EndScale float64 // uniform profile scale at top (0 or 1 means no taper)
	Bevel    float64 // optional symmetric cap bevel inset/height (>= 0)
	Caps     bool    // cap both ends (true by default for closed solids)
}

// Extrude builds a closed (when Caps is true) extruded polygon solid with
// deterministic ear-clipping cap triangulation, sharp cap edges, optional twist,
// taper, and cap bevel. Upgraded from Kiln's extrude primitive with general
// concave polygon support and strict determinism.
func Extrude(p ExtrudeParams) (*mesh.Mesh, error) {
	if len(p.Profile) < 3 {
		return nil, errors.New("build: extrude profile needs at least 3 points")
	}
	if !(p.Depth > 0) {
		return nil, errors.New("build: extrude depth must be positive")
	}
	segs := p.Segments
	if segs == 0 {
		segs = 1
	}
	if segs < 1 {
		return nil, errors.New("build: extrude segments must be at least 1")
	}
	endScale := p.EndScale
	if endScale == 0 {
		endScale = 1
	}
	if !(endScale > 0) {
		return nil, errors.New("build: extrude end_scale must be positive")
	}
	if p.Bevel < 0 || float64(2*p.Bevel) >= p.Depth {
		return nil, fmt.Errorf("build: extrude bevel %g invalid for depth %g", p.Bevel, p.Depth)
	}

	// Copy and clean consecutive duplicate vertices.
	poly := make([][2]float64, 0, len(p.Profile))
	for _, pt := range p.Profile {
		if len(poly) > 0 {
			dx := pt[0] - poly[len(poly)-1][0]
			dz := pt[1] - poly[len(poly)-1][1]
			if float64(dx*dx)+float64(dz*dz) < 1e-18 {
				continue
			}
		}
		poly = append(poly, pt)
	}
	if len(poly) >= 2 {
		dx := poly[0][0] - poly[len(poly)-1][0]
		dz := poly[0][1] - poly[len(poly)-1][1]
		if float64(dx*dx)+float64(dz*dz) < 1e-18 {
			poly = poly[:len(poly)-1]
		}
	}
	if len(poly) < 3 {
		return nil, errors.New("build: extrude profile has fewer than 3 distinct points")
	}

	// Ensure counter-clockwise winding when viewed from +Y.
	// In XZ plane viewed from +Y (X right, Z down), signed area > 0 corresponds
	// to clockwise in standard (x,z) and CCW from +Y. Let's check normal of
	// (x0,0,z0), (x1,0,z1), (x2,0,z2):
	// e1 = (x1-x0, 0, z1-z0), e2 = (x2-x0, 0, z2-z0)
	// cross(e1, e2).y = (z1-z0)*(x2-x0) - (x1-x0)*(z2-z0) = -((x1-x0)*(z2-z0) - (z1-z0)*(x2-x0)).
	// So top cap facing +Y needs standard 2D signed area sum(x_i*z_{i+1} - x_{i+1}*z_i) < 0.
	// Profile-relative area tolerance so sub-micrometre CAD profiles stay valid
	// while truly degenerate collinear profiles still fail cleanly.
	profileAreaEps := func(pts [][2]float64) float64 {
		loX, hiX := pts[0][0], pts[0][0]
		loZ, hiZ := pts[0][1], pts[0][1]
		for _, pt := range pts[1:] {
			if pt[0] < loX {
				loX = pt[0]
			}
			if pt[0] > hiX {
				hiX = pt[0]
			}
			if pt[1] < loZ {
				loZ = pt[1]
			}
			if pt[1] > hiZ {
				hiZ = pt[1]
			}
		}
		dx, dz := hiX-loX, hiZ-loZ
		diag2 := float64(dx*dx) + float64(dz*dz)
		if !(diag2 > 0) {
			return 1e-30
		}
		return float64(1e-12 * diag2)
	}
	area2 := signedArea2D(poly)
	if math.Abs(area2) <= profileAreaEps(poly) {
		return nil, errors.New("build: extrude profile has zero area")
	}
	if area2 > 0 {
		// Reverse so area2 < 0 (CCW seen from +Y).
		for i, j := 0, len(poly)-1; i < j; i, j = i+1, j-1 {
			poly[i], poly[j] = poly[j], poly[i]
		}
	}

	// Clean and orient any inner hole loops (standard 2D signed area > 0 = CW seen from +Y).
	var holes [][][2]float64
	for hi, rawHole := range p.Holes {
		h := cleanLoop2D(rawHole)
		if len(h) < 3 {
			return nil, fmt.Errorf("build: extrude hole %d has fewer than 3 distinct points", hi)
		}
		ha := signedArea2D(h)
		if math.Abs(ha) <= profileAreaEps(h) {
			return nil, fmt.Errorf("build: extrude hole %d has zero area", hi)
		}
		if ha < 0 {
			// Reverse hole so signedArea2D > 0 (CW seen from +Y, opposite outer loop).
			for i, j := 0, len(h)-1; i < j; i, j = i+1, j-1 {
				h[i], h[j] = h[j], h[i]
			}
		}
		holes = append(holes, h)
	}

	// Compute true constant-distance mitered inward offset loops when bevel > 0.
	insetPoly := poly
	insetHoles := holes
	if p.Bevel > 0 {
		var oerr error
		insetPoly, oerr = offsetLoop2D(poly, p.Bevel, true)
		if oerr != nil {
			return nil, fmt.Errorf("build: extrude outer bevel offset collapsed: %w", oerr)
		}
		if len(holes) > 0 {
			insetHoles = make([][][2]float64, len(holes))
			for hi, h := range holes {
				// Holes expand outward by bevel (moving into the solid material around the hole).
				ih, herr := offsetLoop2D(h, p.Bevel, false)
				if herr != nil {
					return nil, fmt.Errorf("build: extrude hole %d bevel offset collapsed: %w", hi, herr)
				}
				insetHoles[hi] = ih
			}
		}
	}

	// Triangulate the actual cap profile (inset loops when beveled, base loops otherwise),
	// bridging any inner holes into one simple polygon deterministically.
	capLoops := make([][][2]float64, 0, 1+len(insetHoles))
	capLoops = append(capLoops, insetPoly)
	capLoops = append(capLoops, insetHoles...)
	mergedCapPts, mergedCapMap, err := bridgeHolesXZ(insetPoly, insetHoles)
	if err != nil {
		return nil, err
	}
	capTris, err := triangulatePolygonXZ(mergedCapPts)
	if err != nil {
		return nil, err
	}
	_ = capLoops

	// Compute 2D bounds across outer profile for clean cap UVs.
	nOuter := len(poly)
	minX, maxX := poly[0][0], poly[0][0]
	minZ, maxZ := poly[0][1], poly[0][1]
	for i := 0; i < nOuter; i++ {
		if poly[i][0] < minX {
			minX = poly[i][0]
		}
		if poly[i][0] > maxX {
			maxX = poly[i][0]
		}
		if poly[i][1] < minZ {
			minZ = poly[i][1]
		}
		if poly[i][1] > maxZ {
			maxZ = poly[i][1]
		}
	}

	// Build height rings: optional bottom bevel ring, main body rings, optional top bevel ring.
	type ringSpec struct {
		y, scale, twist float64
		beveled         bool
	}
	h2 := p.Depth / 2.0
	var rings []ringSpec
	if p.Bevel > 0 {
		rings = append(rings, ringSpec{y: -h2, scale: 1.0, twist: 0, beveled: true})
	}
	yStart := -h2 + p.Bevel
	yEnd := h2 - p.Bevel
	for s := 0; s <= segs; s++ {
		t := float64(s) / float64(segs)
		y := yStart + float64(t*(yEnd-yStart))
		sc := 1.0 + float64(t*(endScale-1.0))
		tw := float64(t * p.Twist)
		rings = append(rings, ringSpec{y: y, scale: sc, twist: tw, beveled: false})
	}
	if p.Bevel > 0 {
		rings = append(rings, ringSpec{y: h2, scale: endScale, twist: p.Twist, beveled: true})
	}

	// All boundary loops: loop 0 is outer, loops 1.. are holes.
	baseLoops := make([][][2]float64, 0, 1+len(holes))
	baseLoops = append(baseLoops, poly)
	baseLoops = append(baseLoops, holes...)
	bevLoops := make([][][2]float64, 0, 1+len(insetHoles))
	bevLoops = append(bevLoops, insetPoly)
	bevLoops = append(bevLoops, insetHoles...)

	m := &mesh.Mesh{}
	nRings := len(rings)
	// loopRingPos[loopIdx][ringIdx][vertIdx] -> position index in m.Positions
	loopRingPos := make([][][]int32, len(baseLoops))
	for li := range baseLoops {
		nPts := len(baseLoops[li])
		loopRingPos[li] = make([][]int32, nRings)
		perim := make([]float64, nPts+1)
		for i := 0; i < nPts; i++ {
			nxt := baseLoops[li][(i+1)%nPts]
			dx := nxt[0] - baseLoops[li][i][0]
			dz := nxt[1] - baseLoops[li][i][1]
			perim[i+1] = perim[i] + det.Sqrt(float64(dx*dx)+float64(dz*dz))
		}
		totalPerim := perim[nPts]
		if totalPerim < 1e-12 {
			totalPerim = 1
		}
		for rIdx, rs := range rings {
			loopRingPos[li][rIdx] = make([]int32, nPts)
			st, ct := det.Sin(rs.twist), det.Cos(rs.twist)
			srcLoop := baseLoops[li]
			if rs.beveled {
				srcLoop = bevLoops[li]
			}
			for i := 0; i < nPts; i++ {
				sx := float64(srcLoop[i][0] * rs.scale)
				sz := float64(srcLoop[i][1] * rs.scale)
				rx := float64(sx*ct) + float64(sz*st)
				rz := -float64(sx*st) + float64(sz*ct)
				pi := int32(len(m.Positions))
				m.Positions = append(m.Positions, mesh.Vec3{rx, rs.y, rz})
				loopRingPos[li][rIdx][i] = pi
			}
		}

		// Side walls for this loop (per-triangle normals when twisted so non-planar quads shade accurately).
		for r := 0; r+1 < nRings; r++ {
			v0 := (rings[r].y + h2) / p.Depth
			v1 := (rings[r+1].y + h2) / p.Depth
			for i := 0; i < nPts; i++ {
				j := (i + 1) % nPts
				p00 := loopRingPos[li][r][i]
				p01 := loopRingPos[li][r][j]
				p10 := loopRingPos[li][r+1][i]
				p11 := loopRingPos[li][r+1][j]
				a, b, c, d := m.Positions[p00], m.Positions[p01], m.Positions[p11], m.Positions[p10]
				u0 := perim[i] / totalPerim
				u1 := perim[i+1] / totalPerim
				if p.Twist != 0 {
					// Non-planar twisted quad: distinct outward face normal per emitted triangle!
					n1 := mesh.Normalize(mesh.Cross(mesh.Sub(b, a), mesh.Sub(c, a)))
					n2 := mesh.Normalize(mesh.Cross(mesh.Sub(c, a), mesh.Sub(d, a)))
					b1 := int32(len(m.Corners))
					m.Corners = append(m.Corners,
						mesh.Corner{Pos: p00, Normal: n1, UV: mesh.Vec2{u0, v0}},
						mesh.Corner{Pos: p01, Normal: n1, UV: mesh.Vec2{u1, v0}},
						mesh.Corner{Pos: p11, Normal: n1, UV: mesh.Vec2{u1, v1}},
					)
					b2 := int32(len(m.Corners))
					m.Corners = append(m.Corners,
						mesh.Corner{Pos: p00, Normal: n2, UV: mesh.Vec2{u0, v0}},
						mesh.Corner{Pos: p11, Normal: n2, UV: mesh.Vec2{u1, v1}},
						mesh.Corner{Pos: p10, Normal: n2, UV: mesh.Vec2{u0, v1}},
					)
					m.Tris = append(m.Tris, mesh.Tri{b1, b1 + 1, b1 + 2}, mesh.Tri{b2, b2 + 1, b2 + 2})
					m.Shell = append(m.Shell, 0, 0)
				} else {
					nrm := mesh.Normalize(mesh.Cross(mesh.Sub(b, a), mesh.Sub(c, a)))
					base := int32(len(m.Corners))
					m.Corners = append(m.Corners,
						mesh.Corner{Pos: p00, Normal: nrm, UV: mesh.Vec2{u0, v0}},
						mesh.Corner{Pos: p01, Normal: nrm, UV: mesh.Vec2{u1, v0}},
						mesh.Corner{Pos: p11, Normal: nrm, UV: mesh.Vec2{u1, v1}},
						mesh.Corner{Pos: p10, Normal: nrm, UV: mesh.Vec2{u0, v1}},
					)
					m.Tris = append(m.Tris, mesh.Tri{base, base + 1, base + 2}, mesh.Tri{base, base + 2, base + 3})
					m.Shell = append(m.Shell, 0, 0)
				}
			}
		}
	}

	if p.Caps {
		spanX := maxX - minX
		if spanX < 1e-12 {
			spanX = 1
		}
		spanZ := maxZ - minZ
		if spanZ < 1e-12 {
			spanZ = 1
		}
		addCap := func(rIdx int, top bool) {
			nrm := mesh.Vec3{0, -1, 0}
			if top {
				nrm = mesh.Vec3{0, 1, 0}
			}
			// Build one corner per (loopIdx, vertIdx) at this cap ring.
			loopCorners := make([][]int32, len(baseLoops))
			for li := range baseLoops {
				nPts := len(baseLoops[li])
				loopCorners[li] = make([]int32, nPts)
				srcLoop := baseLoops[li]
				if rings[rIdx].beveled {
					srcLoop = bevLoops[li]
				}
				for i := 0; i < nPts; i++ {
					u := (srcLoop[i][0] - minX) / spanX
					v := (srcLoop[i][1] - minZ) / spanZ
					ci := int32(len(m.Corners))
					m.Corners = append(m.Corners, mesh.Corner{Pos: loopRingPos[li][rIdx][i], Normal: nrm, UV: mesh.Vec2{u, v}})
					loopCorners[li][i] = ci
				}
			}
			for _, t := range capTris {
				m0, m1, m2 := mergedCapMap[t[0]], mergedCapMap[t[1]], mergedCapMap[t[2]]
				c0 := loopCorners[m0.loopIdx][m0.vertIdx]
				c1 := loopCorners[m1.loopIdx][m1.vertIdx]
				c2 := loopCorners[m2.loopIdx][m2.vertIdx]
				if top {
					m.Tris = append(m.Tris, mesh.Tri{c0, c1, c2})
				} else {
					m.Tris = append(m.Tris, mesh.Tri{c0, c2, c1})
				}
				m.Shell = append(m.Shell, 0)
			}
		}
		addCap(0, false)
		addCap(nRings-1, true)
	}

	return place(m, p.Axis, p.Centre), nil
}

type loopVertRef struct {
	loopIdx int
	vertIdx int
}

func cleanLoop2D(pts [][2]float64) [][2]float64 {
	out := make([][2]float64, 0, len(pts))
	for _, pt := range pts {
		if len(out) > 0 {
			dx := pt[0] - out[len(out)-1][0]
			dz := pt[1] - out[len(out)-1][1]
			if float64(dx*dx)+float64(dz*dz) < 1e-18 {
				continue
			}
		}
		out = append(out, pt)
	}
	if len(out) >= 2 {
		dx := out[0][0] - out[len(out)-1][0]
		dz := out[0][1] - out[len(out)-1][1]
		if float64(dx*dx)+float64(dz*dz) < 1e-18 {
			out = out[:len(out)-1]
		}
	}
	return out
}

// offsetLoop2D offsets every edge of a simple 2D XZ polygon by a constant
// perpendicular distance `dist` using miter-limited bisector intersection.
// When isOuter==true (loop has signedArea2D < 0), offsets inward into the solid;
// when isOuter==false (hole has signedArea2D > 0), offsets outward into the solid.
func offsetLoop2D(loop [][2]float64, dist float64, isOuter bool) ([][2]float64, error) {
	n := len(loop)
	out := make([][2]float64, n)
	// For outer loop (CCW seen from +Y, signedArea2D < 0), going edge (dx, dz):
	// outward normal is (-dz, dx), so inward normal is (+dz, -dx)!
	// For hole loop (CW seen from +Y, signedArea2D > 0), moving into solid is STILL (+dz, -dx)!
	// Verify on outer square (0,0)->(0,1)->(1,1)->(1,0): edge 0->1 has dx=0, dz=1 => (+1, 0) = INWARD (+X)!
	// Verify on CW hole (0.3,0.3)->(0.7,0.3)->(0.7,0.7)->(0.3,0.7): edge 0->1 has dx=0.4, dz=0 => (0, -1) = INTO SOLID (-Z)!
	edgeInwardNormal := func(a, b [2]float64) ([2]float64, bool) {
		dx, dz := b[0]-a[0], b[1]-a[1]
		l := det.Sqrt(float64(dx*dx) + float64(dz*dz))
		if l < 1e-12 {
			return [2]float64{}, false
		}
		return [2]float64{dz / l, -dx / l}, true
	}
	const maxMiter = 3.0
	for i := 0; i < n; i++ {
		prev := loop[(i+n-1)%n]
		curr := loop[i]
		next := loop[(i+1)%n]
		n1, ok1 := edgeInwardNormal(prev, curr)
		n2, ok2 := edgeInwardNormal(curr, next)
		if !ok1 || !ok2 {
			out[i] = curr
			continue
		}
		bx, bz := n1[0]+n2[0], n1[1]+n2[1]
		bl := det.Sqrt(float64(bx*bx) + float64(bz*bz))
		if bl < 1e-9 {
			out[i] = [2]float64{curr[0] + float64(n1[0]*dist), curr[1] + float64(n1[1]*dist)}
			continue
		}
		bx, bz = bx/bl, bz/bl
		denom := float64(bx*n1[0]) + float64(bz*n1[1])
		if denom < 1.0/maxMiter {
			denom = 1.0 / maxMiter
		}
		step := dist / denom
		out[i] = [2]float64{curr[0] + float64(bx*step), curr[1] + float64(bz*step)}
	}
	aOrig := signedArea2D(loop)
	aOff := signedArea2D(out)
	if isOuter {
		if aOff >= -1e-12 || (aOrig < 0 && aOff > 0) {
			return nil, errors.New("inset bevel collapsed or inverted outer profile")
		}
	} else {
		if aOff <= 1e-12 {
			return nil, errors.New("inset bevel collapsed hole loop")
		}
	}
	// Reject edge flips (e.g. a square inset beyond half its width folds inside-out
	// with positive area!) and non-adjacent edge self-intersections.
	for i := 0; i < n; i++ {
		j := (i + 1) % n
		odx, odz := loop[j][0]-loop[i][0], loop[j][1]-loop[i][1]
		ndx, ndz := out[j][0]-out[i][0], out[j][1]-out[i][1]
		if float64(odx*ndx)+float64(odz*ndz) <= 1e-12 {
			return nil, errors.New("inset bevel collapsed or reversed an edge")
		}
	}
	for i := 0; i < n; i++ {
		i2 := (i + 1) % n
		for j := i + 2; j < n; j++ {
			j2 := (j + 1) % n
			if j2 == i {
				continue
			}
			if segmentsIntersect2D(out[i], out[i2], out[j], out[j2]) {
				return nil, errors.New("inset bevel produced self-intersecting profile")
			}
		}
	}
	return out, nil
}

func segmentsIntersect2D(a, b, c, d [2]float64) bool {
	cross2 := func(o, u, v [2]float64) float64 {
		return float64((u[0]-o[0])*(v[1]-o[1])) - float64((u[1]-o[1])*(v[0]-o[0]))
	}
	d1 := cross2(a, b, c)
	d2 := cross2(a, b, d)
	d3 := cross2(c, d, a)
	d4 := cross2(c, d, b)
	return ((d1 > 1e-12 && d2 < -1e-12) || (d1 < -1e-12 && d2 > 1e-12)) &&
		((d3 > 1e-12 && d4 < -1e-12) || (d3 < -1e-12 && d4 > 1e-12))
}

// bridgeHolesXZ deterministically merges inner hole loops into outer via zero-
// width visibility bridges so triangulatePolygonXZ triangulates profiles with holes.
func bridgeHolesXZ(outer [][2]float64, holes [][][2]float64) ([][2]float64, []loopVertRef, error) {
	pts := make([][2]float64, len(outer))
	refs := make([]loopVertRef, len(outer))
	for i, p := range outer {
		pts[i] = p
		refs[i] = loopVertRef{loopIdx: 0, vertIdx: i}
	}
	if len(holes) == 0 {
		return pts, refs, nil
	}
	// Order holes by descending maximum X coordinate (standard Eberly hole-bridging order).
	type holeInfo struct {
		origIdx  int
		rightIdx int
		maxX     float64
	}
	order := make([]holeInfo, len(holes))
	for hi, h := range holes {
		best := 0
		for j := 1; j < len(h); j++ {
			if h[j][0] > h[best][0] || (h[j][0] == h[best][0] && h[j][1] < h[best][1]) {
				best = j
			}
		}
		order[hi] = holeInfo{origIdx: hi, rightIdx: best, maxX: h[best][0]}
	}
	// Deterministic insertion sort by descending maxX.
	for i := 1; i < len(order); i++ {
		cur := order[i]
		j := i - 1
		for j >= 0 && (order[j].maxX < cur.maxX || (order[j].maxX == cur.maxX && order[j].origIdx > cur.origIdx)) {
			order[j+1] = order[j]
			j--
		}
		order[j+1] = cur
	}

	for _, hi := range order {
		h := holes[hi.origIdx]
		mPt := h[hi.rightIdx]
		// Eberly horizontal +X ray visibility test: guarantees a bridge segment
		// lying strictly inside the solid without crossing any outer or hole edge.
		bestOuter := findVisibleBridgeVertex(pts, mPt)
		if bestOuter < 0 {
			return nil, nil, errors.New("build: failed to bridge extrude hole into outer profile")
		}
		// Splice bridge: ... outer[bestOuter], hole[rightIdx], ..., hole[rightIdx-1], hole[rightIdx], outer[bestOuter], ...
		nh := len(h)
		newPts := make([][2]float64, 0, len(pts)+nh+2)
		newRefs := make([]loopVertRef, 0, len(refs)+nh+2)
		newPts = append(newPts, pts[:bestOuter+1]...)
		newRefs = append(newRefs, refs[:bestOuter+1]...)
		for k := 0; k <= nh; k++ {
			vi := (hi.rightIdx + k) % nh
			newPts = append(newPts, h[vi])
			newRefs = append(newRefs, loopVertRef{loopIdx: hi.origIdx + 1, vertIdx: vi})
		}
		newPts = append(newPts, pts[bestOuter])
		newRefs = append(newRefs, refs[bestOuter])
		newPts = append(newPts, pts[bestOuter+1:]...)
		newRefs = append(newRefs, refs[bestOuter+1:]...)
		pts, refs = newPts, newRefs
	}
	return pts, refs, nil
}

// findVisibleBridgeVertex implements Eberly's horizontal +X ray visibility
// algorithm for a polygon oriented with signedArea2D < 0 (CCW seen from +Y).
func findVisibleBridgeVertex(outer [][2]float64, mPt [2]float64) int {
	n := len(outer)
	if n == 0 {
		return -1
	}
	// Step 1: Cast ray in +X from mPt=(mx, mz) to find closest edge intersection I=(ix, mz).
	bestX := math.Inf(1)
	hitEdge := -1
	for i := 0; i < n; i++ {
		a := outer[i]
		b := outer[(i+1)%n]
		// Only edges crossing mz where interior is to the left (in XZ with area<0,
		// upward edges in +Z or downward edges in -Z? Check square (0,0)->(0,1)->(1,1)->(1,0):
		// right wall is (1,1)->(1,0), i.e., a[1] > b[1]! Interior is to its -X side!).
		if a[1] > mPt[1] && b[1] <= mPt[1] || (a[1] >= mPt[1] && b[1] < mPt[1]) {
			t := (mPt[1] - a[1]) / (b[1] - a[1])
			ix := a[0] + float64(t*(b[0]-a[0]))
			if ix >= mPt[0]-1e-9 && ix < bestX {
				bestX = ix
				hitEdge = i
			}
		} else if math.Abs(a[1]-mPt[1]) < 1e-9 && a[0] >= mPt[0]-1e-9 && a[0] < bestX {
			bestX = a[0]
			hitEdge = i
		}
	}
	if hitEdge < 0 {
		// Fallback: closest vertex with x >= mPt[0].
		best := -1
		bestD2 := math.Inf(1)
		for i, p := range outer {
			dx, dz := p[0]-mPt[0], p[1]-mPt[1]
			d2 := float64(dx*dx) + float64(dz*dz)
			if d2 < bestD2 {
				bestD2 = d2
				best = i
			}
		}
		return best
	}
	aIdx := hitEdge
	bIdx := (hitEdge + 1) % n
	a, b := outer[aIdx], outer[bIdx]
	if math.Abs(a[1]-mPt[1]) < 1e-9 && math.Abs(a[0]-bestX) < 1e-9 {
		return aIdx
	}
	if math.Abs(b[1]-mPt[1]) < 1e-9 && math.Abs(b[0]-bestX) < 1e-9 {
		return bIdx
	}
	// Candidate P is the endpoint of hitEdge with maximum X.
	pIdx := aIdx
	if b[0] > a[0] {
		pIdx = bIdx
	}
	pPt := outer[pIdx]
	iPt := [2]float64{bestX, mPt[1]}

	// Step 2: Check if any reflex vertex of outer lies inside triangle (mPt, iPt, pPt).
	cross2 := func(u, v, w [2]float64) float64 {
		return float64((v[0]-u[0])*(w[1]-u[1])) - float64((v[1]-u[1])*(w[0]-u[0]))
	}
	// Orient triangle (mPt, iPt, pPt) to have consistent sign for point-in-tri test.
	tArea := cross2(mPt, iPt, pPt)
	if math.Abs(tArea) < 1e-14 {
		return pIdx
	}
	bestCand := pIdx
	bestTan := math.Inf(1)
	bestDist2 := math.Inf(1)
	for i := 0; i < n; i++ {
		if i == pIdx {
			continue
		}
		prev := outer[(i+n-1)%n]
		curr := outer[i]
		next := outer[(i+1)%n]
		// In outer (area < 0), reflex vertex has cross2(prev, curr, next) > 0.
		if cross2(prev, curr, next) <= 1e-12 {
			continue
		}
		c1 := cross2(mPt, iPt, curr)
		c2 := cross2(iPt, pPt, curr)
		c3 := cross2(pPt, mPt, curr)
		inside := (tArea > 0 && c1 >= -1e-12 && c2 >= -1e-12 && c3 >= -1e-12) ||
			(tArea < 0 && c1 <= 1e-12 && c2 <= 1e-12 && c3 <= 1e-12)
		if !inside {
			continue
		}
		dx := curr[0] - mPt[0]
		dz := math.Abs(curr[1] - mPt[1])
		d2 := float64(dx*dx) + float64(dz*dz)
		var slope float64
		if dx > 1e-12 {
			slope = dz / dx
		} else {
			slope = math.Inf(1)
		}
		if slope < bestTan-1e-12 || (math.Abs(slope-bestTan) <= 1e-12 && d2 < bestDist2) {
			bestTan = slope
			bestDist2 = d2
			bestCand = i
		}
	}
	return bestCand
}

func signedArea2D(poly [][2]float64) float64 {
	var sum float64
	n := len(poly)
	for i := 0; i < n; i++ {
		j := (i + 1) % n
		sum += float64(poly[i][0]*poly[j][1]) - float64(poly[j][0]*poly[i][1])
	}
	return sum
}

// triangulatePolygonXZ triangulates a simple polygon whose standard 2D signed
// area is negative (CCW seen from +Y in XZ plane) via deterministic ear clipping.
func triangulatePolygonXZ(poly [][2]float64) ([][3]int, error) {
	n := len(poly)
	if n < 3 {
		return nil, errors.New("build: polygon needs at least 3 points")
	}
	if n == 3 {
		return [][3]int{{0, 1, 2}}, nil
	}
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	cross2 := func(a, b, c [2]float64) float64 {
		// In XZ seen from +Y, convex ear has standard 2D cross < 0.
		return float64((b[0]-a[0])*(c[1]-a[1])) - float64((b[1]-a[1])*(c[0]-a[0]))
	}
	samePt := func(u, v [2]float64) bool {
		dx, dz := u[0]-v[0], u[1]-v[1]
		return float64(dx*dx)+float64(dz*dz) < 1e-18
	}
	pointInTri := func(pt, a, b, c [2]float64) bool {
		if samePt(pt, a) || samePt(pt, b) || samePt(pt, c) {
			return false
		}
		c1 := cross2(a, b, pt)
		c2 := cross2(b, c, pt)
		c3 := cross2(c, a, pt)
		const eps = 1e-12
		return c1 <= eps && c2 <= eps && c3 <= eps
	}

	tris := make([][3]int, 0, n-2)
	guard := n * n
	for len(idx) > 3 && guard > 0 {
		guard--
		m := len(idx)
		clipped := false
		for i := 0; i < m; i++ {
			prev := idx[(i+m-1)%m]
			curr := idx[i]
			next := idx[(i+1)%m]
			a, b, c := poly[prev], poly[curr], poly[next]
			if cross2(a, b, c) >= -1e-14 {
				continue // reflex or collinear
			}
			contains := false
			for j := 0; j < m; j++ {
				k := idx[j]
				if k == prev || k == curr || k == next {
					continue
				}
				if pointInTri(poly[k], a, b, c) {
					contains = true
					break
				}
			}
			if !contains {
				tris = append(tris, [3]int{prev, curr, next})
				idx = append(idx[:i], idx[i+1:]...)
				clipped = true
				break
			}
		}
		if !clipped {
			return nil, errors.New("build: extrude cap triangulation stalled on degenerate or self-intersecting profile")
		}
	}
	if len(idx) == 3 {
		tris = append(tris, [3]int{idx[0], idx[1], idx[2]})
	}
	return tris, nil
}
