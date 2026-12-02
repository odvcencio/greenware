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

// findKnotSpan implements Piegl & Tiller Algorithm A2.1 (binary search) to find
// span index i such that knots[i] <= u < knots[i+1] (clamping u == knots[n] to n-1).
func findKnotSpan(n, p int, u float64, knots []float64) int {
	if u >= knots[n] {
		return n - 1
	}
	if u <= knots[p] {
		return p
	}
	lo, hi := p, n
	mid := (lo + hi) / 2
	for u < knots[mid] || u >= knots[mid+1] {
		if u < knots[mid] {
			hi = mid
		} else {
			lo = mid
		}
		mid = (lo + hi) / 2
		if hi-lo <= 1 {
			break
		}
	}
	return mid
}

// basisFuns implements Piegl & Tiller Algorithm A2.2 in O(p^2) iterative time,
// returning the p+1 non-zero basis functions N_{span-p+j, p}(u) for j=0..p.
func basisFuns(span, p int, u float64, knots []float64) []float64 {
	N := make([]float64, p+1)
	left := make([]float64, p+1)
	right := make([]float64, p+1)
	N[0] = 1.0
	for j := 1; j <= p; j++ {
		left[j] = u - knots[span+1-j]
		right[j] = knots[span+j] - u
		saved := 0.0
		for r := 0; r < j; r++ {
			denom := right[r+1] + left[j-r]
			var temp float64
			if denom != 0 {
				temp = N[r] / denom
			}
			N[r] = saved + float64(right[r+1]*temp)
			saved = float64(left[j-r] * temp)
		}
		N[j] = saved
	}
	return N
}

// dersBasisFuns1 implements Piegl & Tiller Algorithm A2.3 for order k=1 in
// iterative O(p^2) time, returning the p+1 non-zero basis values N and first
// derivatives dN at span for indices (span-p)..span.
func dersBasisFuns1(span, p int, u float64, knots []float64) ([]float64, []float64) {
	ndu := make([][]float64, p+1)
	for i := range ndu {
		ndu[i] = make([]float64, p+1)
	}
	left := make([]float64, p+1)
	right := make([]float64, p+1)
	ndu[0][0] = 1.0
	for j := 1; j <= p; j++ {
		left[j] = u - knots[span+1-j]
		right[j] = knots[span+j] - u
		saved := 0.0
		for r := 0; r < j; r++ {
			ndu[j][r] = right[r+1] + left[j-r]
			var temp float64
			if ndu[j][r] != 0 {
				temp = ndu[r][j-1] / ndu[j][r]
			}
			ndu[r][j] = saved + float64(right[r+1]*temp)
			saved = float64(left[j-r] * temp)
		}
		ndu[j][j] = saved
	}
	vals := make([]float64, p+1)
	ders := make([]float64, p+1)
	for j := 0; j <= p; j++ {
		vals[j] = ndu[j][p]
	}
	if p == 0 {
		return vals, ders
	}
	fp := float64(p)
	for r := 0; r <= p; r++ {
		var d float64
		if r >= 1 {
			den := ndu[p][r-1]
			if den != 0 {
				d += float64(fp * (ndu[r-1][p-1] / den))
			}
		}
		if r <= p-1 {
			den := ndu[p][r]
			if den != 0 {
				d -= float64(fp * (ndu[r][p-1] / den))
			}
		}
		ders[r] = d
	}
	return vals, ders
}

const maxNURBSDegree = 16

func validateKnots(knots []float64, nPts, deg int) error {
	if len(knots) != nPts+deg+1 {
		return errors.New("build: NURBS knot vector length mismatch")
	}
	for i, k := range knots {
		if math.IsNaN(k) || math.IsInf(k, 0) {
			return errors.New("build: NURBS knot must be finite")
		}
		if i > 0 && k < knots[i-1] {
			return errors.New("build: NURBS knots must be monotonically non-decreasing")
		}
	}
	if !(knots[len(knots)-deg-1] > knots[deg]) {
		return errors.New("build: NURBS parameter domain must be non-empty")
	}
	return nil
}

// Validate checks a NURBS curve definition.
func (c NURBSCurve) Validate() error {
	if c.Degree < 1 || c.Degree > maxNURBSDegree {
		return fmt.Errorf("build: NURBS curve degree must be in 1..%d", maxNURBSDegree)
	}
	if len(c.Points) < c.Degree+1 {
		return fmt.Errorf("build: NURBS curve needs at least %d control points", c.Degree+1)
	}
	if err := validateKnots(c.Knots, len(c.Points), c.Degree); err != nil {
		return err
	}
	for _, pt := range c.Points {
		if !(pt.Weight > 0) || math.IsNaN(pt.Weight) || math.IsInf(pt.Weight, 0) {
			return errors.New("build: NURBS control point weights must be positive")
		}
	}
	return nil
}

// Evaluate computes the point on the NURBS curve at parameter u in O(p^2) time.
func (c NURBSCurve) Evaluate(u float64) mesh.Vec3 {
	uMin := c.Knots[c.Degree]
	uMax := c.Knots[len(c.Knots)-c.Degree-1]
	if u < uMin {
		u = uMin
	}
	if u > uMax {
		u = uMax
	}
	span := findKnotSpan(len(c.Points), c.Degree, u, c.Knots)
	N := basisFuns(span, c.Degree, u, c.Knots)
	var sx, sy, sz, sw float64
	for j := 0; j <= c.Degree; j++ {
		b := N[j]
		if b == 0 {
			continue
		}
		pt := c.Points[span-c.Degree+j]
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
	Cancel    func() bool
}

// NURBSSurface builds a deterministic tensor-product rational NURBS surface
// (or closed thickened shell when Thickness > 0). Upgraded from Kiln's NURBS
// surface with exact homogeneous tensor-product weighting, iterative O(p^2)
// basis/derivative evaluation, and FMA-free math.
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
	if degU < 1 || degU >= p.PointsU || degV < 1 || degV >= p.PointsV || degU > maxNURBSDegree || degV > maxNURBSDegree {
		return nil, fmt.Errorf("build: invalid NURBS degrees (%d,%d) for grid %dx%d (max degree %d)", degU, degV, p.PointsU, p.PointsV, maxNURBSDegree)
	}
	knotsU := p.KnotsU
	if len(knotsU) == 0 {
		knotsU = OpenUniformKnots(p.PointsU, degU)
	}
	knotsV := p.KnotsV
	if len(knotsV) == 0 {
		knotsV = OpenUniformKnots(p.PointsV, degV)
	}
	if err := validateKnots(knotsU, p.PointsU, degU); err != nil {
		return nil, err
	}
	if err := validateKnots(knotsV, p.PointsV, degV); err != nil {
		return nil, err
	}
	pts := make([]NURBSPoint, len(p.Points))
	maxW := 0.0
	for i, cp := range p.Points {
		w := cp.Weight
		if w == 0 {
			w = 1
		}
		if !(w > 0) || math.IsNaN(w) || math.IsInf(w, 0) {
			return nil, errors.New("build: NURBS control point weights must be finite and positive")
		}
		if w > maxW {
			maxW = w
		}
		pts[i] = NURBSPoint{Pos: cp.Pos, Weight: w}
	}
	// Scaling all homogeneous NURBS weights by a common positive constant leaves
	// the rational surface mathematically identical; normalizing by maxW prevents
	// small positive weights (e.g. 1e-31) from underflowing the denominator check.
	if maxW > 0 && maxW != 1 {
		for i := range pts {
			pts[i].Weight = pts[i].Weight / maxW
		}
	}
	segU := p.SegU
	if segU <= 0 {
		segU = 16
	}
	segV := p.SegV
	if segV <= 0 {
		segV = 16
	}
	const maxGridVerts = 1000000
	const maxBasisEntries = 2000000
	if segU > maxGridVerts-1 || segV > maxGridVerts-1 {
		return nil, fmt.Errorf("build: NURBS segments %dx%d exceed safety limit", segU, segV)
	}
	cols := segU + 1
	rows := segV + 1
	if cols > maxGridVerts/rows {
		return nil, fmt.Errorf("build: NURBS grid %dx%d exceeds safety vertex limit", cols, rows)
	}
	if p.PointsU > maxBasisEntries/cols || p.PointsV > maxBasisEntries/rows ||
		cols*p.PointsU+rows*p.PointsV > maxBasisEntries {
		return nil, fmt.Errorf("build: NURBS basis tables (%dx%d + %dx%d) exceed safety memory limit", cols, p.PointsU, rows, p.PointsV)
	}

	uMin, uMax := knotsU[degU], knotsU[len(knotsU)-degU-1]
	vMin, vMax := knotsV[degV], knotsV[len(knotsV)-degV-1]

	// Exact analytical rational tensor-product evaluation returning S(u,v) and
	// exact partial derivatives S_u, S_v via the quotient rule:
	// S_u = (A_u * W - A * W_u) / W^2, S_v = (A_v * W - A * W_v) / W^2.
	// Precompute U and V basis & derivative tables via iterative O(p^2) Algorithm A2.3!
	buTab := make([][]float64, cols)
	duTab := make([][]float64, cols)
	for i := 0; i < cols; i++ {
		if p.Cancel != nil && p.Cancel() {
			return nil, errors.New("build: NURBS evaluation cancelled")
		}
		tu := float64(i) / float64(segU)
		u := uMin + float64(tu*(uMax-uMin))
		span := findKnotSpan(p.PointsU, degU, u, knotsU)
		nv, dv := dersBasisFuns1(span, degU, u, knotsU)
		bu := make([]float64, p.PointsU)
		du := make([]float64, p.PointsU)
		for k := 0; k <= degU; k++ {
			idx := span - degU + k
			bu[idx] = nv[k]
			du[idx] = dv[k]
		}
		buTab[i], duTab[i] = bu, du
	}
	bvTab := make([][]float64, rows)
	dvTab := make([][]float64, rows)
	for j := 0; j < rows; j++ {
		if p.Cancel != nil && p.Cancel() {
			return nil, errors.New("build: NURBS evaluation cancelled")
		}
		tv := float64(j) / float64(segV)
		v := vMin + float64(tv*(vMax-vMin))
		span := findKnotSpan(p.PointsV, degV, v, knotsV)
		nv, dv := dersBasisFuns1(span, degV, v, knotsV)
		bv := make([]float64, p.PointsV)
		dvv := make([]float64, p.PointsV)
		for k := 0; k <= degV; k++ {
			idx := span - degV + k
			bv[idx] = nv[k]
			dvv[idx] = dv[k]
		}
		bvTab[j], dvTab[j] = bv, dvv
	}

	gridPos := make([]mesh.Vec3, cols*rows)
	gridNrm := make([]mesh.Vec3, cols*rows)
	gridUV := make([]mesh.Vec2, cols*rows)

	for j := 0; j < rows; j++ {
		if p.Cancel != nil && p.Cancel() {
			return nil, errors.New("build: NURBS evaluation cancelled")
		}
		tv := float64(j) / float64(segV)
		bv, dv := bvTab[j], dvTab[j]
		for i := 0; i < cols; i++ {
			tu := float64(i) / float64(segU)
			bu, du := buTab[i], duTab[i]
			var ax, ay, az, sw float64
			var aux, auy, auz, swu float64
			var avx, avy, avz, swv float64
			for jj := 0; jj < p.PointsV; jj++ {
				bvj, dvj := bv[jj], dv[jj]
				if bvj == 0 && dvj == 0 {
					continue
				}
				for ii := 0; ii < p.PointsU; ii++ {
					bui, dui := bu[ii], du[ii]
					if bui == 0 && dui == 0 {
						continue
					}
					cp := pts[jj*p.PointsU+ii]
					w0 := float64(float64(bui*bvj) * cp.Weight)
					wu := float64(float64(dui*bvj) * cp.Weight)
					wv := float64(float64(bui*dvj) * cp.Weight)
					ax += float64(cp.Pos[0] * w0)
					ay += float64(cp.Pos[1] * w0)
					az += float64(cp.Pos[2] * w0)
					sw += w0
					aux += float64(cp.Pos[0] * wu)
					auy += float64(cp.Pos[1] * wu)
					auz += float64(cp.Pos[2] * wu)
					swu += wu
					avx += float64(cp.Pos[0] * wv)
					avy += float64(cp.Pos[1] * wv)
					avz += float64(cp.Pos[2] * wv)
					swv += wv
				}
			}
			if sw <= 1e-30 {
				return nil, errors.New("build: NURBS rational denominator vanished")
			}
			pt := mesh.Vec3{ax / sw, ay / sw, az / sw}
			// Exact rational partial derivatives: dS/du = (A_u - S*W_u)/W, dS/dv = (A_v - S*W_v)/W.
			su := mesh.Vec3{(aux - float64(pt[0]*swu)) / sw, (auy - float64(pt[1]*swu)) / sw, (auz - float64(pt[2]*swu)) / sw}
			sv := mesh.Vec3{(avx - float64(pt[0]*swv)) / sw, (avy - float64(pt[1]*swv)) / sw, (avz - float64(pt[2]*swv)) / sw}
			// Normalize tangents independently before cross product so tiny
			// millimetre-scale patches never underflow a fixed cross-product threshold!
			suLen := det.Sqrt(float64(su[0]*su[0]) + float64(su[1]*su[1]) + float64(su[2]*su[2]))
			svLen := det.Sqrt(float64(sv[0]*sv[0]) + float64(sv[1]*sv[1]) + float64(sv[2]*sv[2]))
			n := mesh.Vec3{0, 1, 0}
			if suLen > 1e-18 && svLen > 1e-18 {
				usu := mesh.Vec3{su[0] / suLen, su[1] / suLen, su[2] / suLen}
				usv := mesh.Vec3{sv[0] / svLen, sv[1] / svLen, sv[2] / svLen}
				cn := mesh.Cross(usu, usv)
				nl := det.Sqrt(float64(cn[0]*cn[0]) + float64(cn[1]*cn[1]) + float64(cn[2]*cn[2]))
				if nl > 1e-12 {
					n = mesh.Vec3{cn[0] / nl, cn[1] / nl, cn[2] / nl}
				}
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
			if p.Cancel != nil && (j&15) == 0 && p.Cancel() {
				return nil, errors.New("build: NURBS evaluation cancelled")
			}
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
