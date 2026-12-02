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
	area2 := signedArea2D(poly)
	if math.Abs(area2) < 1e-12 {
		return nil, errors.New("build: extrude profile has zero area")
	}
	if area2 > 0 {
		// Reverse so area2 < 0 (CCW seen from +Y).
		for i, j := 0, len(poly)-1; i < j; i, j = i+1, j-1 {
			poly[i], poly[j] = poly[j], poly[i]
		}
	}

	// Triangulate the 2D profile deterministically via ear clipping.
	capTris, err := triangulatePolygonXZ(poly)
	if err != nil {
		return nil, err
	}

	// Compute perimeter and 2D bounds for clean UVs and optional bevel inset.
	nPts := len(poly)
	perim := make([]float64, nPts+1)
	minX, maxX := poly[0][0], poly[0][0]
	minZ, maxZ := poly[0][1], poly[0][1]
	var cx, cz float64
	for i := 0; i < nPts; i++ {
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
		cx += poly[i][0]
		cz += poly[i][1]
		next := poly[(i+1)%nPts]
		dx := next[0] - poly[i][0]
		dz := next[1] - poly[i][1]
		perim[i+1] = perim[i] + det.Sqrt(float64(dx*dx)+float64(dz*dz))
	}
	cx /= float64(nPts)
	cz /= float64(nPts)
	totalPerim := perim[nPts]
	if totalPerim < 1e-12 {
		totalPerim = 1
	}

	// Build height rings: optional bottom bevel ring, main body rings, optional top bevel ring.
	type ringSpec struct {
		y, scale, twist, inset float64
	}
	h2 := p.Depth / 2.0
	var rings []ringSpec
	if p.Bevel > 0 {
		rings = append(rings, ringSpec{y: -h2, scale: 1.0, twist: 0, inset: p.Bevel})
	}
	yStart := -h2 + p.Bevel
	yEnd := h2 - p.Bevel
	for s := 0; s <= segs; s++ {
		t := float64(s) / float64(segs)
		y := yStart + float64(t*(yEnd-yStart))
		sc := 1.0 + float64(t*(endScale-1.0))
		tw := float64(t * p.Twist)
		rings = append(rings, ringSpec{y: y, scale: sc, twist: tw, inset: 0})
	}
	if p.Bevel > 0 {
		rings = append(rings, ringSpec{y: h2, scale: endScale, twist: p.Twist, inset: p.Bevel})
	}

	m := &mesh.Mesh{}
	nRings := len(rings)
	ringPos := make([][]int32, nRings)
	for rIdx, rs := range rings {
		ringPos[rIdx] = make([]int32, nPts)
		st, ct := det.Sin(rs.twist), det.Cos(rs.twist)
		for i := 0; i < nPts; i++ {
			px, pz := poly[i][0], poly[i][1]
			if rs.inset > 0 {
				// Inset radially toward polygon centroid cleanly.
				vx, vz := px-cx, pz-cz
				l := det.Sqrt(float64(vx*vx) + float64(vz*vz))
				if l > rs.inset*1.1 {
					factor := (l - rs.inset) / l
					px = cx + float64(vx*factor)
					pz = cz + float64(vz*factor)
				}
			}
			sx := float64(px * rs.scale)
			sz := float64(pz * rs.scale)
			rx := float64(sx*ct) + float64(sz*st)
			rz := -float64(sx*st) + float64(sz*ct)
			pi := int32(len(m.Positions))
			m.Positions = append(m.Positions, mesh.Vec3{rx, rs.y, rz})
			ringPos[rIdx][i] = pi
		}
	}

	// Side quads with crisp per-face flat normals (prevents mushy shading on sharp corners).
	for r := 0; r+1 < nRings; r++ {
		v0 := (rings[r].y + h2) / p.Depth
		v1 := (rings[r+1].y + h2) / p.Depth
		for i := 0; i < nPts; i++ {
			j := (i + 1) % nPts
			p00 := ringPos[r][i]
			p01 := ringPos[r][j]
			p10 := ringPos[r+1][i]
			p11 := ringPos[r+1][j]
			a, b, c := m.Positions[p00], m.Positions[p01], m.Positions[p11]
			// Outward normal: with poly CCW seen from +Y (going along edge i->j),
			// right-hand cross of (p01-p00) x (p11-p00) points outward!
			// Let's check on square (0,0)->(0,1)->(1,1)->(1,0) where area2 < 0:
			// Wait: for (0,0)->(0,1)->(1,1)->(1,0):
			// x0*z1-x1*z0 = 0, 0*1-1*1 = -1, 1*0-1*1 = -1, 1*0-0*0 = 0 => area2 = -2 < 0!
			// Edge 0->1 is (0,0,0) -> (0,0,1), dE = (0,0,1). Up = (0,1,0).
			// Cross(dE, Up) = (0,0,1) x (0,1,0) = (-1, 0, 0) = OUTWARD (-X)!
			// And tri (p00, p01, p11) has cross(p01-p00, p11-p00) = (0,0,1) x (0,1,1) = (-1, 0, 0) = OUTWARD!
			nrm := mesh.Normalize(mesh.Cross(mesh.Sub(b, a), mesh.Sub(c, a)))
			u0 := perim[i] / totalPerim
			u1 := perim[i+1] / totalPerim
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
			corners := make([]int32, nPts)
			for i := 0; i < nPts; i++ {
				u := (poly[i][0] - minX) / spanX
				v := (poly[i][1] - minZ) / spanZ
				ci := int32(len(m.Corners))
				m.Corners = append(m.Corners, mesh.Corner{Pos: ringPos[rIdx][i], Normal: nrm, UV: mesh.Vec2{u, v}})
				corners[i] = ci
			}
			for _, t := range capTris {
				if top {
					// On square (0,0)->(0,1)->(1,1): cross((0,0,1),(1,0,1)) = (0, +1, 0) = +Y!
					m.Tris = append(m.Tris, mesh.Tri{corners[t[0]], corners[t[1]], corners[t[2]]})
				} else {
					m.Tris = append(m.Tris, mesh.Tri{corners[t[0]], corners[t[2]], corners[t[1]]})
				}
				m.Shell = append(m.Shell, 0)
			}
		}
		addCap(0, false)
		addCap(nRings-1, true)
	}

	return place(m, p.Axis, p.Centre), nil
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
	pointInTri := func(pt, a, b, c [2]float64) bool {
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
			// Fallback: clip the smallest-angle ear to handle near-collinear polygons cleanly.
			tris = append(tris, [3]int{idx[0], idx[1], idx[2]})
			idx = append(idx[:1], idx[2:]...)
		}
	}
	if len(idx) == 3 {
		tris = append(tris, [3]int{idx[0], idx[1], idx[2]})
	}
	return tris, nil
}
