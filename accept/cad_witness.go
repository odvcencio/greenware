package accept

import (
	"fmt"
	"math"
	"sort"

	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/det"
	kgeom "m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/units"
)

func trisToGeom(ts []tri) []kgeom.Tri {
	out := make([]kgeom.Tri, len(ts))
	for i, t := range ts {
		out[i] = kgeom.Tri{t[0], t[1], t[2]}
	}
	return out
}

func trisToMesh(ts []tri) *mesh.Mesh {
	m := &mesh.Mesh{
		Positions: make([]mesh.Vec3, 0, len(ts)*3),
		Corners:   make([]mesh.Corner, 0, len(ts)*3),
		Tris:      make([]mesh.Tri, 0, len(ts)),
		Shell:     make([]int32, 0, len(ts)),
	}
	for _, t := range ts {
		base := int32(len(m.Positions))
		nrm := mesh.Normalize(mesh.Cross(mesh.Sub(t[1], t[0]), mesh.Sub(t[2], t[0])))
		m.Positions = append(m.Positions, t[0], t[1], t[2])
		m.Corners = append(m.Corners,
			mesh.Corner{Pos: base, Normal: nrm},
			mesh.Corner{Pos: base + 1, Normal: nrm},
			mesh.Corner{Pos: base + 2, Normal: nrm},
		)
		m.Tris = append(m.Tris, mesh.Tri{base, base + 1, base + 2})
		m.Shell = append(m.Shell, 0)
	}
	return m
}

func (ev *evaluator) subtreeTris(h *handle) []tri {
	var out []tri
	for _, n := range ev.sc.subtree(h.idx) {
		out = append(out, ev.sc.ownTris(n)...)
	}
	return out
}

func (ev *evaluator) sceneOrNodeTris(arg ast.Expr, fn string) ([]tri, string, *evalErr) {
	if arg == nil {
		var tris []tri
		for _, i := range ev.sc.allVisible() {
			tris = append(tris, ev.sc.ownTris(i)...)
		}
		return tris, "the whole scene", nil
	}
	h, err := ev.handleArg(arg, fn)
	if err != nil {
		return nil, "", err
	}
	return ev.subtreeTris(h), h.name, nil
}

func (ev *evaluator) socketArg(e ast.Expr, what string) (*handle, *evalErr) {
	if e == nil {
		return nil, refuse("%s needs a socket", what)
	}
	if n, ok := identifier(e); ok {
		return ev.resolve(n, true)
	}
	v, err := ev.eval(e)
	if err != nil {
		return nil, err
	}
	if v.h == nil || !v.h.socket {
		return nil, refuse("%s needs a socket, found a %s", what, describe(v))
	}
	return v.h, nil
}

func (ev *evaluator) angleArg(e ast.Expr, defRad float64, what string) (float64, *evalErr) {
	if e == nil {
		return defRad, nil
	}
	v, err := ev.eval(e)
	if err != nil {
		return 0, err
	}
	if v.u.Kind != units.KNumber {
		return 0, refuse("%s angle must be a number or angle, found %s", what, describe(v))
	}
	if v.u.Dim == units.Angle {
		return v.u.Num, nil
	}
	if v.u.Dim == (units.Dim{}) {
		// Bare number treated as degrees for concise acceptance specs (e.g. overhang_area(45)).
		return float64(v.u.Num * (math.Pi / 180.0)), nil
	}
	return 0, refuse("%s expects an angle (e.g. 45deg), got %s", what, v.u.Describe())
}

// cadCall evaluates witness-bearing CAD/manufacturing assertions.
func (ev *evaluator) cadCall(c *ast.Call) (val, bool, *evalErr) {
	switch c.Func {
	case "clearance", "interference":
		args, err := bind(c, "a", "b")
		if err != nil {
			return val{}, true, err
		}
		ha, err := ev.handleArg(args[0], c.Func)
		if err != nil {
			return val{}, true, err
		}
		hb, err := ev.handleArg(args[1], c.Func)
		if err != nil {
			return val{}, true, err
		}
		trisA := ev.subtreeTris(ha)
		trisB := ev.subtreeTris(hb)
		if len(trisA) == 0 {
			return val{}, true, refuse("%s: %s has no drawn triangles", c.Func, ha.name)
		}
		if len(trisB) == 0 {
			return val{}, true, refuse("%s: %s has no drawn triangles", c.Func, hb.name)
		}
		gA := trisToGeom(trisA)
		gB := trisToGeom(trisB)
		bvhA := kgeom.NewBVH(gA)
		bvhB := kgeom.NewBVH(gB)
		res := kgeom.MinDistance(bvhA, bvhB, math.Inf(1))
		if !res.Found {
			return val{}, true, refuse("%s: could not measure distance between %s and %s", c.Func, ha.name, hb.name)
		}
		pA, pB, dist := kgeom.TriClosestPair(gA[res.A], gB[res.B])

		// Containment check: ONLY classify point-inside against a validated
		// closed solid (`ValidSolid`), so open sheets can never manufacture a
		// false negative clearance! Derive signed clearance and witness points
		// from the same component pair.
		contained := false
		signedClearance := dist
		if dist > 0 {
			repA := mesh.AnalyzeManufacturability(trisToMesh(trisA))
			repB := mesh.AnalyzeManufacturability(trisToMesh(trisB))
			compsA := splitGeomComponents(gA)
			compsB := splitGeomComponents(gB)
			bestPen := math.Inf(1)
			var penPA, penPB mesh.Vec3
			if repB.ValidSolid {
				for _, comp := range compsA {
					if len(comp) == 0 {
						continue
					}
					if bvhB.PointInside(comp[0][0]) {
						cbvh := kgeom.NewBVH(comp)
						cr := kgeom.MinDistance(cbvh, bvhB, math.Inf(1))
						if cr.Found {
							qa, qb, d := kgeom.TriClosestPair(comp[cr.A], gB[cr.B])
							if !contained || d < bestPen {
								contained = true
								bestPen = d
								penPA, penPB = qa, qb
							}
						}
					}
				}
			}
			if repA.ValidSolid {
				for _, comp := range compsB {
					if len(comp) == 0 {
						continue
					}
					if bvhA.PointInside(comp[0][0]) {
						cbvh := kgeom.NewBVH(comp)
						cr := kgeom.MinDistance(bvhA, cbvh, math.Inf(1))
						if cr.Found {
							qa, qb, d := kgeom.TriClosestPair(gA[cr.A], comp[cr.B])
							if !contained || d < bestPen {
								contained = true
								bestPen = d
								penPA, penPB = qa, qb
							}
						}
					}
				}
			}
			if contained {
				pA, pB = penPA, penPB
				signedClearance = -bestPen
			}
		}
		interferes := dist <= 1e-7 || contained

		ptA := [3]float64(pA)
		ptB := [3]float64(pB)
		ev.witness = &Witness{
			Kind:         c.Func,
			PartA:        ha.name,
			PartB:        hb.name,
			PointA:       &ptA,
			PointB:       &ptB,
			Measured:     signedClearance,
			Units:        "m",
			Valid:        true,
			Conservative: true,
		}
		name := exprString(c)
		if c.Func == "clearance" {
			ev.recordLen(name, signedClearance)
			ev.record(name+" witness_a", ha.name+" "+fmtPoint(pA), nil)
			ev.record(name+" witness_b", hb.name+" "+fmtPoint(pB), nil)
			if contained {
				ev.recordBool(name+" contained", true)
			}
			return uval(units.Len(signedClearance)), true, nil
		}
		ev.recordBool(name, interferes)
		ev.recordLen(name+" clearance", signedClearance)
		ev.record(name+" witness_a", ha.name+" "+fmtPoint(pA), nil)
		ev.record(name+" witness_b", hb.name+" "+fmtPoint(pB), nil)
		if contained {
			ev.recordBool(name+" contained", true)
		}
		return uval(units.Switch(interferes)), true, nil

	case "min_wall_thickness":
		args, err := bind(c, "node")
		if err != nil {
			return val{}, true, err
		}
		tris, what, err := ev.sceneOrNodeTris(args[0], "min_wall_thickness")
		if err != nil {
			return val{}, true, err
		}
		if len(tris) < 4 {
			return val{}, true, refuse("min_wall_thickness(%s): insufficient geometry (%d triangles)", what, len(tris))
		}
		mWall := trisToMesh(tris)
		wallRep := mesh.AnalyzeManufacturability(mWall)
		if !wallRep.ValidVolume {
			return val{}, true, refuse("min_wall_thickness(%s): requires a valid closed non-overlapping solid (watertight=%v boundary=%d reversed=%d self_intersect=%d inter_shell_intersect=%d)",
				what, wallRep.Watertight, wallRep.BoundaryEdges, wallRep.ReversedShells, wallRep.SelfIntersectingPairs, wallRep.AssemblyIntersectingPairs)
		}
		wLo, wHi, _ := boundsOf(tris)
		wSpan := mesh.Sub(wHi, wLo)
		wDiag := det.Sqrt(float64(wSpan[0]*wSpan[0]) + float64(wSpan[1]*wSpan[1]) + float64(wSpan[2]*wSpan[2]))
		rayTMin := float64(1e-6 * wDiag)
		if rayTMin < 1e-8 {
			rayTMin = 1e-8
		}
		gTris := trisToGeom(tris)
		bvh := kgeom.NewBVH(gTris)

		// Sample centroid + 3 quarter-inset interior points per triangle so thin
		// wedges and tapered walls cannot hide between face centroids.
		wallBary := [4][3]float64{
			{1.0 / 3.0, 1.0 / 3.0, 1.0 / 3.0},
			{0.70, 0.15, 0.15},
			{0.15, 0.70, 0.15},
			{0.15, 0.15, 0.70},
		}
		minT := math.Inf(1)
		var entryPt, exitPt v3
		var uncertainty float64
		hitCount := 0
		for i, tr := range gTris {
			e1 := mesh.Sub(tr[1], tr[0])
			e2 := mesh.Sub(tr[2], tr[0])
			cr := mesh.Cross(e1, e2)
			cl := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
			if cl < 1e-14 {
				continue
			}
			outN := mesh.Vec3{cr[0] / cl, cr[1] / cl, cr[2] / cl}
			inDir := mesh.Scale(outN, -1)
			for _, b := range wallBary {
				pt := mesh.Vec3{
					float64(tr[0][0]*b[0]) + float64(tr[1][0]*b[1]) + float64(tr[2][0]*b[2]),
					float64(tr[0][1]*b[0]) + float64(tr[1][1]*b[1]) + float64(tr[2][1]*b[2]),
					float64(tr[0][2]*b[0]) + float64(tr[1][2]*b[1]) + float64(tr[2][2]*b[2]),
				}
				t, hitIdx, ok := bvh.RayCast(pt, inDir, rayTMin, minT)
				if !ok || hitIdx == i {
					continue
				}
				// Verify the hit triangle is an opposing surface (its outward normal
				// aligns with the inward ray direction, i.e., ray exits the wall).
				ht := gTris[hitIdx]
				hcr := mesh.Cross(mesh.Sub(ht[1], ht[0]), mesh.Sub(ht[2], ht[0]))
				hl := det.Sqrt(float64(hcr[0]*hcr[0]) + float64(hcr[1]*hcr[1]) + float64(hcr[2]*hcr[2]))
				if hl < 1e-14 {
					continue
				}
				hitN := mesh.Vec3{hcr[0] / hl, hcr[1] / hl, hcr[2] / hl}
				if mesh.Dot(hitN, inDir) <= 0.1 {
					continue
				}
				hitCount++
				if t < minT {
					minT = t
					entryPt = pt
					exitPt = mesh.Add(pt, mesh.Scale(inDir, t))
					uncertainty = float64(0.25 * det.Sqrt(float64(0.5*cl)))
				}
			}
		}
		if hitCount == 0 || math.IsInf(minT, 1) {
			return val{}, true, refuse("min_wall_thickness(%s): no opposing wall hits found (mesh may be open or inverted)", what)
		}
		pEntry := [3]float64(entryPt)
		pExit := [3]float64(exitPt)
		ev.witness = &Witness{
			Kind:         "min_wall_thickness",
			PartA:        what,
			PointA:       &pEntry,
			PointB:       &pExit,
			Measured:     minT,
			Units:        "m",
			Valid:        true,
			Sampled:      true,
			Conservative: false,
		}
		name := exprString(c)
		ev.recordLen(name, minT)
		ev.record(name+" witness_entry", fmtPoint(entryPt), nil)
		ev.record(name+" witness_exit", fmtPoint(exitPt), nil)
		ev.recordLen(name+" uncertainty", uncertainty)
		ev.recordBool(name+" sampled_estimate", true)
		return uval(units.Len(minT)), true, nil

	case "overhang_area":
		args, err := bind(c, "max_angle", "node")
		if err != nil {
			return val{}, true, err
		}
		maxRad, err := ev.angleArg(args[0], math.Pi/4.0, "overhang_area")
		if err != nil {
			return val{}, true, err
		}
		if maxRad < 0 || maxRad > math.Pi/2.0 {
			return val{}, true, refuse("overhang_area max_angle must be between 0deg and 90deg")
		}
		tris, what, err := ev.sceneOrNodeTris(args[1], "overhang_area")
		if err != nil {
			return val{}, true, err
		}
		if len(tris) == 0 {
			return val{}, true, refuse("overhang_area(%s): no drawn triangles", what)
		}
		// Build plate is always the whole scene's lowest Y plane (never the
		// selected subtree's own bottom, which would mask suspended undersides!).
		allSceneTris, _, _ := ev.sceneOrNodeTris(nil, "overhang_area")
		lo, _, ok := boundsOf(allSceneTris)
		if !ok {
			lo, _, ok = boundsOf(tris)
		}
		if !ok {
			return val{}, true, refuse("overhang_area(%s): empty bounds", what)
		}
		floorY := lo[1] + 1e-4
		// Angle from vertical: vertical wall has n.y = 0 (0 deg), downward face has
		// n.y = -sin(angle). Overhang exceeds maxRad when n.y < -sin(maxRad).
		threshY := -det.Sin(maxRad)
		var totalArea float64
		var worstNy float64
		var worstPt v3
		hasOverhang := false
		for _, t := range tris {
			// Skip triangles resting on the build plate.
			if t[0][1] <= floorY && t[1][1] <= floorY && t[2][1] <= floorY {
				continue
			}
			cr := mesh.Cross(mesh.Sub(t[1], t[0]), mesh.Sub(t[2], t[0]))
			cl := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
			if cl < 1e-12 {
				continue
			}
			ny := cr[1] / cl
			if ny < threshY-1e-9 {
				totalArea += float64(0.5 * cl)
				if !hasOverhang || ny < worstNy {
					hasOverhang = true
					worstNy = ny
					worstPt = v3{
						(t[0][0] + t[1][0] + t[2][0]) / 3.0,
						(t[0][1] + t[1][1] + t[2][1]) / 3.0,
						(t[0][2] + t[1][2] + t[2][2]) / 3.0,
					}
				}
			}
		}
		wOver := &Witness{
			Kind:         "overhang_area",
			PartA:        what,
			Measured:     totalArea,
			Units:        "m^2",
			Valid:        true,
			Conservative: true,
		}
		name := exprString(c)
		ev.record(name, fmt.Sprintf("%.6f m^2", totalArea), &totalArea)
		if hasOverhang {
			pWorst := [3]float64(worstPt)
			wOver.PointA = &pWorst
			clamped := -worstNy
			if clamped > 1 {
				clamped = 1
			}
			deg := float64(det.Asin(clamped) * (180.0 / math.Pi))
			ev.record(name+" steepest_overhang", fmt.Sprintf("%.2f deg", deg), &deg)
			ev.record(name+" worst_witness", fmtPoint(worstPt), nil)
		}
		ev.witness = wOver
		return uval(units.Num(totalArea)), true, nil

	case "socket_aligned":
		args, err := bind(c, "a", "b", "max_angle", "opposite")
		if err != nil {
			return val{}, true, err
		}
		sa, err := ev.socketArg(args[0], "socket_aligned")
		if err != nil {
			return val{}, true, err
		}
		sb, err := ev.socketArg(args[1], "socket_aligned")
		if err != nil {
			return val{}, true, err
		}
		maxRad, err := ev.angleArg(args[2], float64(1.0*(math.Pi/180.0)), "socket_aligned")
		if err != nil {
			return val{}, true, err
		}
		opposite := false
		if args[3] != nil {
			ov, err := ev.eval(args[3])
			if err != nil {
				return val{}, true, err
			}
			if ov.u.Kind != units.KSwitch {
				return val{}, true, refuse("socket_aligned opposite must be a switch")
			}
			opposite = ov.u.Bool
		}

		wA := ev.sc.nodes[sa.idx].world
		wB := ev.sc.nodes[sb.idx].world
		// Validate the FULL 3x3 world basis of both sockets via scale-relative
		// determinant so collapsed X or collinear Y/Z are always refused!
		basisValid := func(m [3][3]float64) bool {
			c0 := mesh.Vec3{m[0][0], m[1][0], m[2][0]}
			c1 := mesh.Vec3{m[0][1], m[1][1], m[2][1]}
			c2 := mesh.Vec3{m[0][2], m[1][2], m[2][2]}
			l0, l1, l2 := mesh.Len(c0), mesh.Len(c1), mesh.Len(c2)
			if !(l0 > 1e-12) || !(l1 > 1e-12) || !(l2 > 1e-12) {
				return false
			}
			detM := mesh.Dot(c0, mesh.Cross(c1, c2))
			scale := float64(float64(l0*l1) * l2)
			return math.Abs(detM) > float64(1e-9*scale)
		}
		if !basisValid(wA.m) || !basisValid(wB.m) {
			return val{}, true, refuse("socket_aligned(%s, %s): singular socket basis transform", sa.name, sb.name)
		}
		upA := mesh.Normalize(mesh.Vec3{wA.m[0][1], wA.m[1][1], wA.m[2][1]})
		fwdA := mesh.Normalize(mesh.Vec3{wA.m[0][2], wA.m[1][2], wA.m[2][2]})
		upB := mesh.Normalize(mesh.Vec3{wB.m[0][1], wB.m[1][1], wB.m[2][1]})
		fwdB := mesh.Normalize(mesh.Vec3{wB.m[0][2], wB.m[1][2], wB.m[2][2]})
		if opposite {
			fwdB = mesh.Scale(fwdB, -1)
		}
		axisErr := angleBetween(fwdA, fwdB)
		twistErr := angleBetween(upA, upB)
		originDist := mesh.Len(mesh.Sub(wA.t, wB.t))
		aligned := axisErr <= maxRad+1e-9 && twistErr <= maxRad+1e-9

		name := exprString(c)
		axisDeg := float64(axisErr * (180.0 / math.Pi))
		twistDeg := float64(twistErr * (180.0 / math.Pi))
		maxErrDeg := axisDeg
		if twistDeg > maxErrDeg {
			maxErrDeg = twistDeg
		}
		maxDegThresh := float64(maxRad * (180.0 / math.Pi))
		marginDeg := maxDegThresh - maxErrDeg
		pSA := [3]float64(wA.t)
		pSB := [3]float64(wB.t)
		ev.witness = &Witness{
			Kind:         "socket_aligned",
			PartA:        sa.name,
			PartB:        sb.name,
			PointA:       &pSA,
			PointB:       &pSB,
			Measured:     maxErrDeg,
			Threshold:    &maxDegThresh,
			Op:           "<=",
			Margin:       &marginDeg,
			Units:        "deg",
			Valid:        true,
			Conservative: true,
		}
		ev.recordBool(name, aligned)
		ev.record(name+" axis_error", fmt.Sprintf("%.3f deg", axisDeg), &axisDeg)
		ev.record(name+" twist_error", fmt.Sprintf("%.3f deg", twistDeg), &twistDeg)
		ev.recordLen(name+" origin_distance", originDist)
		return uval(units.Switch(aligned)), true, nil

	case "com_margin":
		args, err := bind(c, "node")
		if err != nil {
			return val{}, true, err
		}
		tris, what, err := ev.sceneOrNodeTris(args[0], "com_margin")
		if err != nil {
			return val{}, true, err
		}
		if len(tris) < 4 {
			return val{}, true, refuse("com_margin(%s): insufficient geometry", what)
		}
		m := trisToMesh(tris)
		rep := mesh.AnalyzeManufacturability(m)
		if !rep.ValidVolume {
			return val{}, true, refuse("com_margin(%s): requires a valid closed non-overlapping volume (watertight=%v boundary=%d reversed=%d self_intersect=%d inter_shell_intersect=%d)",
				what, rep.Watertight, rep.BoundaryEdges, rep.ReversedShells, rep.SelfIntersectingPairs, rep.AssemblyIntersectingPairs)
		}
		// Exact signed-tetrahedra volume-weighted center of mass.
		var totalVol float64
		var comNum v3
		allSceneTris, _, _ := ev.sceneOrNodeTris(nil, "com_margin")
		sceneLo, _, hasSceneLo := boundsOf(allSceneTris)
		loY := math.Inf(1)
		for _, t := range tris {
			for k := 0; k < 3; k++ {
				if t[k][1] < loY {
					loY = t[k][1]
				}
			}
			v6 := mesh.Dot(t[0], mesh.Cross(t[1], t[2]))
			vol := v6 / 6.0
			totalVol += vol
			// Tetrahedron centroid with origin is (t0 + t1 + t2) / 4.
			comNum[0] += float64(vol * ((t[0][0] + t[1][0] + t[2][0]) * 0.25))
			comNum[1] += float64(vol * ((t[0][1] + t[1][1] + t[2][1]) * 0.25))
			comNum[2] += float64(vol * ((t[0][2] + t[1][2] + t[2][2]) * 0.25))
		}
		if !(totalVol > 1e-12) {
			return val{}, true, refuse("com_margin(%s): solid has zero or negative volume (%.6f)", what, totalVol)
		}
		com := v3{comNum[0] / totalVol, comNum[1] / totalVol, comNum[2] / totalVol}

		// Use the scene's actual build plate with tight 0.1mm contact tolerance so
		// floating outriggers cannot fraudulently expand the support polygon.
		plateY := loY
		if hasSceneLo {
			plateY = sceneLo[1]
		}
		floorTol := plateY + 1e-4
		var foot [][2]float64
		for _, t := range tris {
			for k := 0; k < 3; k++ {
				if t[k][1] <= floorTol {
					foot = append(foot, [2]float64{t[k][0], t[k][2]})
				}
			}
		}
		hull := convexHull2D(foot)
		if len(hull) < 3 {
			return val{}, true, refuse("com_margin(%s): floor support footprint has fewer than 3 non-collinear points (%d)", what, len(hull))
		}
		margin := signedMarginInConvexHull2D([2]float64{com[0], com[2]}, hull)
		pCom := [3]float64(com)
		pFloor := [3]float64{com[0], plateY, com[2]}
		ev.witness = &Witness{
			Kind:         "com_margin",
			PartA:        what,
			PointA:       &pCom,
			PointB:       &pFloor,
			Measured:     margin,
			Units:        "m",
			Valid:        true,
			Conservative: true,
		}
		name := exprString(c)
		ev.recordLen(name, margin)
		ev.record(name+" com", fmtPoint(com), nil)
		ev.recordCount(name+" support_hull_vertices", len(hull), "vertices")
		return uval(units.Len(margin)), true, nil
	}
	return val{}, false, nil
}

func angleBetween(a, b mesh.Vec3) float64 {
	d := mesh.Dot(a, b)
	if d < -1 {
		d = -1
	} else if d > 1 {
		d = 1
	}
	return det.Acos(d)
}

// convexHull2D computes the counter-clockwise 2D convex hull via Andrew's
// monotone chain algorithm (strictly deterministic).
func convexHull2D(pts [][2]float64) [][2]float64 {
	if len(pts) == 0 {
		return nil
	}
	cp := make([][2]float64, len(pts))
	copy(cp, pts)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i][0] != cp[j][0] {
			return cp[i][0] < cp[j][0]
		}
		return cp[i][1] < cp[j][1]
	})
	// Deduplicate close vertices.
	uniq := make([][2]float64, 0, len(cp))
	for _, p := range cp {
		if len(uniq) > 0 {
			dx, dy := p[0]-uniq[len(uniq)-1][0], p[1]-uniq[len(uniq)-1][1]
			if float64(dx*dx)+float64(dy*dy) < 1e-12 {
				continue
			}
		}
		uniq = append(uniq, p)
	}
	if len(uniq) < 3 {
		return uniq
	}
	cross := func(o, a, b [2]float64) float64 {
		return float64((a[0]-o[0])*(b[1]-o[1])) - float64((a[1]-o[1])*(b[0]-o[0]))
	}
	lower := make([][2]float64, 0, len(uniq))
	for _, p := range uniq {
		for len(lower) >= 2 && cross(lower[len(lower)-2], lower[len(lower)-1], p) <= 1e-12 {
			lower = lower[:len(lower)-1]
		}
		lower = append(lower, p)
	}
	upper := make([][2]float64, 0, len(uniq))
	for i := len(uniq) - 1; i >= 0; i-- {
		p := uniq[i]
		for len(upper) >= 2 && cross(upper[len(upper)-2], upper[len(upper)-1], p) <= 1e-12 {
			upper = upper[:len(upper)-1]
		}
		upper = append(upper, p)
	}
	return append(lower[:len(lower)-1], upper[:len(upper)-1]...)
}

// signedMarginInConvexHull2D returns the positive inward distance from p to the
// nearest edge of CCW convex hull when p is inside, or negative Euclidean
// distance outside the hull when p is outside.
func signedMarginInConvexHull2D(p [2]float64, hull [][2]float64) float64 {
	n := len(hull)
	inside := true
	minInward := math.Inf(1)
	minOutDist := math.Inf(1)
	for i := 0; i < n; i++ {
		a := hull[i]
		b := hull[(i+1)%n]
		ex, ey := b[0]-a[0], b[1]-a[1]
		elen := det.Sqrt(float64(ex*ex) + float64(ey*ey))
		if elen < 1e-12 {
			continue
		}
		// For CCW hull, inward normal is (-ey, ex) / elen.
		nx, ny := -ey/elen, ex/elen
		sd := float64((p[0]-a[0])*nx) + float64((p[1]-a[1])*ny)
		if sd < 0 {
			inside = false
		}
		if sd < minInward {
			minInward = sd
		}
		// Distance from p to segment a-b.
		t := (float64((p[0]-a[0])*ex) + float64((p[1]-a[1])*ey)) / float64(elen*elen)
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		qx := a[0] + float64(t*ex)
		qy := a[1] + float64(t*ey)
		dx, dy := p[0]-qx, p[1]-qy
		d := det.Sqrt(float64(dx*dx) + float64(dy*dy))
		if d < minOutDist {
			minOutDist = d
		}
	}
	if inside {
		return minInward
	}
	return -minOutDist
}

// splitGeomComponents partitions tris into vertex-connected shells via
// deterministic union-find on quantized vertex coordinates so multi-part
// subtrees test EVERY component for containment.
func splitGeomComponents(tris []kgeom.Tri) [][]kgeom.Tri {
	n := len(tris)
	if n == 0 {
		return nil
	}
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}
	type qKey struct{ x, y, z int64 }
	q := func(v mesh.Vec3) qKey {
		return qKey{
			int64(math.RoundToEven(float64(v[0] * 1e5))),
			int64(math.RoundToEven(float64(v[1] * 1e5))),
			int64(math.RoundToEven(float64(v[2] * 1e5))),
		}
	}
	firstByVert := make(map[qKey]int, n)
	for i, tr := range tris {
		for k := 0; k < 3; k++ {
			key := q(tr[k])
			if prev, ok := firstByVert[key]; ok {
				union(prev, i)
			} else {
				firstByVert[key] = i
			}
		}
	}
	idxByRoot := make(map[int]int)
	var comps [][]kgeom.Tri
	for i, tr := range tris {
		r := find(i)
		ci, ok := idxByRoot[r]
		if !ok {
			ci = len(comps)
			idxByRoot[r] = ci
			comps = append(comps, nil)
		}
		comps[ci] = append(comps[ci], tr)
	}
	return comps
}
