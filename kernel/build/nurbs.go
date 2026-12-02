package build

import (
	"errors"
	"fmt"
	"math"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// NURBSPoint is a 3D rational control point (Pos, Weight).
type NURBSPoint struct {
	Pos    mesh.Vec3
	Weight float64
}

// NURBSCurve is a deterministic rational B-spline curve.
type NURBSCurve struct {
	Degree int
	Points []NURBSPoint
	Knots  []float64
}

// OpenUniformKnots builds a clamped uniform knot vector of length nPts+degree+1
// over [0, 1].
func OpenUniformKnots(nPts, degree int) []float64 {
	nKnots := nPts + degree + 1
	knots := make([]float64, nKnots)
	interior := nPts - degree
	if interior <= 0 {
		for i := degree + 1; i < nKnots; i++ {
			knots[i] = 1
		}
		return knots
	}
	for i := 0; i < nKnots; i++ {
		switch {
		case i <= degree:
			knots[i] = 0
		case i >= nPts:
			knots[i] = 1
		default:
			knots[i] = float64(i-degree) / float64(interior)
		}
	}
	return knots
}

// coxDeBoor evaluates B-spline basis function N_{i,p}(u) deterministically.
func coxDeBoor(i, p int, u float64, knots []float64) float64 {
	if p == 0 {
		lo, hi := knots[i], knots[i+1]
		if u >= lo && u < hi {
			return 1
		}
		// Include right endpoint of the full clamped domain.
		last := knots[len(knots)-1]
		if u == last && hi == last && lo < hi {
			return 1
		}
		return 0
	}
	var out float64
	d1 := knots[i+p] - knots[i]
	if d1 > 0 {
		out += float64(((u - knots[i]) / d1) * coxDeBoor(i, p-1, u, knots))
	}
	d2 := knots[i+p+1] - knots[i+1]
	if d2 > 0 {
		out += float64(((knots[i+p+1] - u) / d2) * coxDeBoor(i+1, p-1, u, knots))
	}
	return out
}

// Validate checks a NURBS curve definition.
func (c NURBSCurve) Validate() error {
	if c.Degree < 1 {
		return errors.New("build: NURBS curve degree must be >= 1")
	}
	if len(c.Points) < c.Degree+1 {
		return fmt.Errorf("build: NURBS curve needs at least %d control points", c.Degree+1)
	}
	wantKnots := len(c.Points) + c.Degree + 1
	if len(c.Knots) != wantKnots {
		return fmt.Errorf("build: NURBS curve expects %d knots, got %d", wantKnots, len(c.Knots))
	}
	for i := 1; i < len(c.Knots); i++ {
		if c.Knots[i] < c.Knots[i-1] {
			return errors.New("build: NURBS curve knots must be non-decreasing")
		}
	}
	for _, pt := range c.Points {
		if !(pt.Weight > 0) || math.IsNaN(pt.Weight) {
			return errors.New("build: NURBS control point weights must be positive")
		}
	}
	return nil
}

// Evaluate computes the point on the NURBS curve at parameter u.
func (c NURBSCurve) Evaluate(u float64) mesh.Vec3 {
	uMin := c.Knots[c.Degree]
	uMax := c.Knots[len(c.Knots)-c.Degree-1]
	if u < uMin {
		u = uMin
	}
	if u > uMax {
		u = uMax
	}
	var sx, sy, sz, sw float64
	for i, pt := range c.Points {
		b := coxDeBoor(i, c.Degree, u, c.Knots)
		if b == 0 {
			continue
		}
		w := float64(b * pt.Weight)
		sx += float64(pt.Pos[0] * w)
		sy += float64(pt.Pos[1] * w)
		sz += float64(pt.Pos[2] * w)
		sw += w
	}
	if sw == 0 {
		return mesh.Vec3{}
	}
	return mesh.Vec3{sx / sw, sy / sw, sz / sw}
}

// Sample evaluates segments+1 points uniformly across the curve domain.
func (c NURBSCurve) Sample(segments int) ([]mesh.Vec3, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if segments < 1 {
		return nil, errors.New("build: NURBS sample segments must be >= 1")
	}
	uMin := c.Knots[c.Degree]
	uMax := c.Knots[len(c.Knots)-c.Degree-1]
	pts := make([]mesh.Vec3, segments+1)
	for i := 0; i <= segments; i++ {
		t := float64(i) / float64(segments)
		u := uMin + float64(t*(uMax-uMin))
		pts[i] = c.Evaluate(u)
	}
	return pts, nil
}

// NURBSSurfaceParams describes a tensor-product rational B-spline surface.
// Points are stored row-major: Points[v*PointsU + u]. If KnotsU or KnotsV are
// empty, clamped open-uniform knot vectors are generated automatically.
// When Thickness > 0, the surface is solidified into a closed watertight shell
// by offsetting +/- Thickness/2 along the surface normal and stitching the rim.
type NURBSSurfaceParams struct {
	Centre    mesh.Vec3
	DegreeU   int
	DegreeV   int
	PointsU   int
	PointsV   int
	Points    []NURBSPoint
	KnotsU    []float64
	KnotsV    []float64
	SegU      int
	SegV      int
	Thickness float64
}

// NURBSSurface builds a deterministic tensor-product rational NURBS surface
// (or closed thickened shell when Thickness > 0). Upgraded from Kiln's NURBS
// surface with exact homogeneous tensor-product weighting and FMA-free math.
func NURBSSurface(p NURBSSurfaceParams) (*mesh.Mesh, error) {
	if p.PointsU < 2 || p.PointsV < 2 {
		return nil, errors.New("build: NURBS surface needs at least 2x2 control points")
	}
	if len(p.Points) != p.PointsU*p.PointsV {
		return nil, fmt.Errorf("build: NURBS surface expects %d control points, got %d", p.PointsU*p.PointsV, len(p.Points))
	}
	degU := p.DegreeU
	if degU == 0 {
		degU = min(3, p.PointsU-1)
	}
	degV := p.DegreeV
	if degV == 0 {
		degV = min(3, p.PointsV-1)
	}
	if degU < 1 || degU >= p.PointsU || degV < 1 || degV >= p.PointsV {
		return nil, fmt.Errorf("build: invalid NURBS degrees (%d,%d) for grid %dx%d", degU, degV, p.PointsU, p.PointsV)
	}
	knotsU := p.KnotsU
	if len(knotsU) == 0 {
		knotsU = OpenUniformKnots(p.PointsU, degU)
	}
	knotsV := p.KnotsV
	if len(knotsV) == 0 {
		knotsV = OpenUniformKnots(p.PointsV, degV)
	}
	if len(knotsU) != p.PointsU+degU+1 || len(knotsV) != p.PointsV+degV+1 {
		return nil, errors.New("build: NURBS knot vector length mismatch")
	}
	pts := make([]NURBSPoint, len(p.Points))
	for i, cp := range p.Points {
		w := cp.Weight
		if w == 0 {
			w = 1
		}
		if !(w > 0) || math.IsNaN(w) {
			return nil, errors.New("build: NURBS control point weights must be positive")
		}
		pts[i] = NURBSPoint{Pos: cp.Pos, Weight: w}
	}
	segU := p.SegU
	if segU <= 0 {
		segU = 16
	}
	segV := p.SegV
	if segV <= 0 {
		segV = 16
	}

	uMin, uMax := knotsU[degU], knotsU[len(knotsU)-degU-1]
	vMin, vMax := knotsV[degV], knotsV[len(knotsV)-degV-1]

	// Exact rational tensor-product evaluation:
	// S(u,v) = sum_{i,j} N_i(u) * N_j(v) * w_{i,j} * P_{i,j} / sum_{i,j} N_i(u) * N_j(v) * w_{i,j}.
	eval := func(u, v float64) mesh.Vec3 {
		if u < uMin {
			u = uMin
		}
		if u > uMax {
			u = uMax
		}
		if v < vMin {
			v = vMin
		}
		if v > vMax {
			v = vMax
		}
		bu := make([]float64, p.PointsU)
		for i := 0; i < p.PointsU; i++ {
			bu[i] = coxDeBoor(i, degU, u, knotsU)
		}
		bv := make([]float64, p.PointsV)
		for j := 0; j < p.PointsV; j++ {
			bv[j] = coxDeBoor(j, degV, v, knotsV)
		}
		var sx, sy, sz, sw float64
		for j := 0; j < p.PointsV; j++ {
			if bv[j] == 0 {
				continue
			}
			for i := 0; i < p.PointsU; i++ {
				if bu[i] == 0 {
					continue
				}
				cp := pts[j*p.PointsU+i]
				w := float64(float64(bu[i]*bv[j]) * cp.Weight)
				sx += float64(cp.Pos[0] * w)
				sy += float64(cp.Pos[1] * w)
				sz += float64(cp.Pos[2] * w)
				sw += w
			}
		}
		if sw == 0 {
			return mesh.Vec3{}
		}
		return mesh.Vec3{sx / sw, sy / sw, sz / sw}
	}

	cols := segU + 1
	rows := segV + 1
	gridPos := make([]mesh.Vec3, cols*rows)
	gridNrm := make([]mesh.Vec3, cols*rows)
	gridUV := make([]mesh.Vec2, cols*rows)

	epsU := float64(1e-5 * (uMax - uMin))
	epsV := float64(1e-5 * (vMax - vMin))
	if epsU <= 0 {
		epsU = 1e-5
	}
	if epsV <= 0 {
		epsV = 1e-5
	}

	for j := 0; j < rows; j++ {
		tv := float64(j) / float64(segV)
		v := vMin + float64(tv*(vMax-vMin))
		for i := 0; i < cols; i++ {
			tu := float64(i) / float64(segU)
			u := uMin + float64(tu*(uMax-uMin))
			pt := eval(u, v)
			// Central/one-sided finite difference tangents for accurate smooth normal.
			u0, u1 := max(uMin, u-epsU), min(uMax, u+epsU)
			v0, v1 := max(vMin, v-epsV), min(vMax, v+epsV)
			du := mesh.Sub(eval(u1, v), eval(u0, v))
			dv := mesh.Sub(eval(u, v1), eval(u, v0))
			n := mesh.Cross(du, dv)
			nl := det.Sqrt(float64(n[0]*n[0]) + float64(n[1]*n[1]) + float64(n[2]*n[2]))
			if nl > 1e-14 {
				n = mesh.Vec3{n[0] / nl, n[1] / nl, n[2] / nl}
			} else {
				n = mesh.Vec3{0, 1, 0}
			}
			idx := j*cols + i
			gridPos[idx] = mesh.Add(pt, p.Centre)
			gridNrm[idx] = n
			gridUV[idx] = mesh.Vec2{tu, tv}
		}
	}

	m := &mesh.Mesh{}
	if p.Thickness <= 0 {
		m.Positions = make([]mesh.Vec3, len(gridPos))
		m.Corners = make([]mesh.Corner, len(gridPos))
		for i := range gridPos {
			m.Positions[i] = gridPos[i]
			m.Corners[i] = mesh.Corner{Pos: int32(i), Normal: gridNrm[i], UV: gridUV[i]}
		}
		for j := 0; j < segV; j++ {
			for i := 0; i < segU; i++ {
				a := int32(j*cols + i)
				b := int32(j*cols + i + 1)
				c := int32((j+1)*cols + i + 1)
				d := int32((j+1)*cols + i)
				m.Tris = append(m.Tris, mesh.Tri{a, b, c}, mesh.Tri{a, c, d})
				m.Shell = append(m.Shell, 0, 0)
			}
		}
		return m, nil
	}

	// Thickened watertight closed NURBS shell: top (+h), bottom (-h), and 4 stitched border walls.
	halfT := p.Thickness / 2.0
	nGrid := cols * rows
	m.Positions = make([]mesh.Vec3, nGrid*2)
	m.Corners = make([]mesh.Corner, nGrid*2)
	for i := 0; i < nGrid; i++ {
		off := mesh.Scale(gridNrm[i], halfT)
		m.Positions[i] = mesh.Add(gridPos[i], off)
		m.Positions[nGrid+i] = mesh.Sub(gridPos[i], off)
		m.Corners[i] = mesh.Corner{Pos: int32(i), Normal: gridNrm[i], UV: gridUV[i]}
		m.Corners[nGrid+i] = mesh.Corner{Pos: int32(nGrid + i), Normal: mesh.Scale(gridNrm[i], -1), UV: gridUV[i]}
	}
	for j := 0; j < segV; j++ {
		for i := 0; i < segU; i++ {
			a := int32(j*cols + i)
			b := int32(j*cols + i + 1)
			c := int32((j+1)*cols + i + 1)
			d := int32((j+1)*cols + i)
			// Top face (+normal)
			m.Tris = append(m.Tris, mesh.Tri{a, b, c}, mesh.Tri{a, c, d})
			m.Shell = append(m.Shell, 0, 0)
			// Bottom face (reversed winding, -normal)
			ba, bb, bc, bd := int32(nGrid)+a, int32(nGrid)+b, int32(nGrid)+c, int32(nGrid)+d
			m.Tris = append(m.Tris, mesh.Tri{ba, bc, bb}, mesh.Tri{ba, bd, bc})
			m.Shell = append(m.Shell, 0, 0)
		}
	}
	// Stitch perimeter walls between topPos and botPos with crisp outward wall normals.
	addWall := func(topA, topB int32) {
		botA := int32(nGrid) + topA
		botB := int32(nGrid) + topB
		pa, pb, pc := m.Positions[topA], m.Positions[botA], m.Positions[botB]
		nrm := mesh.Normalize(mesh.Cross(mesh.Sub(pb, pa), mesh.Sub(pc, pa)))
		base := int32(len(m.Corners))
		m.Corners = append(m.Corners,
			mesh.Corner{Pos: topA, Normal: nrm, UV: mesh.Vec2{0, 1}},
			mesh.Corner{Pos: botA, Normal: nrm, UV: mesh.Vec2{0, 0}},
			mesh.Corner{Pos: botB, Normal: nrm, UV: mesh.Vec2{1, 0}},
			mesh.Corner{Pos: topB, Normal: nrm, UV: mesh.Vec2{1, 1}},
		)
		m.Tris = append(m.Tris, mesh.Tri{base, base + 1, base + 2}, mesh.Tri{base, base + 2, base + 3})
		m.Shell = append(m.Shell, 0, 0)
	}
	// Bottom border (j=0, i: 0..segU-1) -> top face goes i -> i+1; rim goes i -> i+1 with topA=i, topB=i+1.
	for i := 0; i < segU; i++ {
		addWall(int32(i), int32(i+1))
	}
	// Right border (i=segU, j: 0..segV-1)
	for j := 0; j < segV; j++ {
		addWall(int32(j*cols+segU), int32((j+1)*cols+segU))
	}
	// Top border (j=segV, i: segU..1)
	for i := segU; i > 0; i-- {
		addWall(int32(segV*cols+i), int32(segV*cols+i-1))
	}
	// Left border (i=0, j: segV..1)
	for j := segV; j > 0; j-- {
		addWall(int32(j*cols), int32((j-1)*cols))
	}
	return m, nil
}
