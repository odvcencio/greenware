package mesh

import (
	"math"
	"sort"

	"m31labs.dev/greenware/det"
)

// ManufacturabilityReport summarizes topological and geometric validity of a
// mesh for manufacturing (3D printing, CAD handoff) and asset QA.
// Upgraded from Kiln's manufacturing check with strictly deterministic sorted
// edge accounting, exact signed volume, and surface area.
type ManufacturabilityReport struct {
	TriangleCount           int     `json:"triangle_count"`
	DegenerateTriangles     int     `json:"degenerate_triangles"`
	BoundaryEdges           int     `json:"boundary_edges"`
	NonManifoldEdges        int     `json:"non_manifold_edges"`
	ReversedNormalTriangles int     `json:"reversed_normal_triangles"`
	InvalidIndices          int     `json:"invalid_indices"`
	InvalidPositions        int     `json:"invalid_positions"`
	ShellCount              int     `json:"shell_count"`
	Watertight              bool    `json:"watertight"`
	SurfaceAreaM2           float64 `json:"surface_area_m2"`
	SignedVolumeM3          float64 `json:"signed_volume_m3"`
}

// HasErrors reports structural faults that break downstream consumers.
func (r ManufacturabilityReport) HasErrors() bool {
	return r.InvalidIndices > 0 || r.InvalidPositions > 0 || r.DegenerateTriangles > 0 || r.NonManifoldEdges > 0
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

type quantEdge struct{ a, b quantVert }

func makeQuantEdge(a, b quantVert) quantEdge {
	if quantVertLess(b, a) {
		a, b = b, a
	}
	return quantEdge{a: a, b: b}
}

func quantEdgeLess(e1, e2 quantEdge) bool {
	if e1.a != e2.a {
		return quantVertLess(e1.a, e2.a)
	}
	return quantVertLess(e1.b, e2.b)
}

// AnalyzeManufacturability inspects m deterministically with no map-iteration
// dependence. Positions are welded at 1e-6 m for topological edge counting so
// UV seams along identical positions still register as closed manifold edges.
func AnalyzeManufacturability(m *Mesh) ManufacturabilityReport {
	if m == nil {
		return ManufacturabilityReport{}
	}
	const weldEps = 1e-6
	const areaEps = 1e-12

	var rep ManufacturabilityReport
	rep.ShellCount = m.NumShells()
	validPos := make([]bool, len(m.Positions))
	for i, p := range m.Positions {
		ok := finiteF64(p[0]) && finiteF64(p[1]) && finiteF64(p[2])
		validPos[i] = ok
		if !ok {
			rep.InvalidPositions++
		}
	}

	edges := make([]quantEdge, 0, len(m.Tris)*3)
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
		rep.TriangleCount++
		rep.SurfaceAreaM2 += float64(0.5 * clen)
		// Signed tetrahedron volume: dot(a, cross(b, c)) / 6.
		rep.SignedVolumeM3 += Dot(a, Cross(b, c)) / 6.0

		edges = append(edges, makeQuantEdge(ka, kb), makeQuantEdge(kb, kc), makeQuantEdge(kc, ka))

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

	// Deterministic sorted edge run-length counting (no Go map iteration).
	sort.Slice(edges, func(i, j int) bool { return quantEdgeLess(edges[i], edges[j]) })
	for i := 0; i < len(edges); {
		j := i + 1
		for j < len(edges) && edges[j] == edges[i] {
			j++
		}
		cnt := j - i
		if cnt == 1 {
			rep.BoundaryEdges++
		} else if cnt > 2 {
			rep.NonManifoldEdges++
		}
		i = j
	}
	rep.Watertight = rep.TriangleCount > 0 && rep.BoundaryEdges == 0 && rep.NonManifoldEdges == 0 && rep.InvalidIndices == 0 && rep.InvalidPositions == 0
	return rep
}

func finiteF64(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}
