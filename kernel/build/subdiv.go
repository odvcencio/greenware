package build

import (
	"errors"
	"fmt"
	"math"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// SubdivideOptions controls deterministic Catmull-Clark subdivision.
type SubdivideOptions struct {
	// Levels is the number of Catmull-Clark iterations (1..4).
	Levels int
	// CreaseAngle in radians keeps edges whose adjacent faces bend by more
	// than CreaseAngle as sharp crease edges (0 means fully smooth interior).
	CreaseAngle float64
}

type subEdgeKey struct{ a, b int32 }

func makeSubEdge(a, b int32) subEdgeKey {
	if b < a {
		return subEdgeKey{a: b, b: a}
	}
	return subEdgeKey{a: a, b: b}
}

type subFace struct {
	verts []int32
	uvs   []mesh.Vec2
	shell int32
}

// Subdivide applies deterministic Catmull-Clark subdivision to m.
// Upgraded from Kiln's subdiv/catmull_clark.go with:
//   - Zero map-iteration order dependence (all edges sorted canonically before
//     indexing so amd64 and arm64 produce identical vertex & triangle streams)
//   - Position welding across UV seams so closed primitives stay watertight
//   - Automatic coplanar quad recovery from triangulated box/extrude faces so
//     subdividing a box yields a true quad Catmull-Clark rounded cube
//   - Crease preservation for boundary edges and edges sharper than CreaseAngle
func Subdivide(m *mesh.Mesh, opts SubdivideOptions) (*mesh.Mesh, error) {
	if m == nil || len(m.Tris) == 0 {
		return nil, errors.New("build: cannot subdivide empty mesh")
	}
	if opts.Levels <= 0 {
		return m.Clone(), nil
	}
	if opts.Levels > 4 {
		return nil, fmt.Errorf("build: subdivide levels %d exceeds safety limit 4", opts.Levels)
	}

	// Step 1: Weld coincident positions deterministically PER SHELL so UV/normal
	// seam duplicates within a shell become shared topological vertices without
	// ever joining touching distinct shells before subdivision!
	type shellWeldKey struct {
		x, y, z int64
		shell   int32
	}
	const weldEps = 1e-7
	keyToIdx := make(map[shellWeldKey]int32, len(m.Positions))
	verts := make([]mesh.Vec3, 0, len(m.Positions))
	weldPos := func(posIdx int32, sh int32) int32 {
		p := m.Positions[posIdx]
		k := shellWeldKey{
			x:     int64(math.RoundToEven(p[0] / weldEps)),
			y:     int64(math.RoundToEven(p[1] / weldEps)),
			z:     int64(math.RoundToEven(p[2] / weldEps)),
			shell: sh,
		}
		if idx, ok := keyToIdx[k]; ok {
			return idx
		}
		idx := int32(len(verts))
		verts = append(verts, p)
		keyToIdx[k] = idx
		return idx
	}

	// Extract triangle faces with UV coordinates per corner.
	triFaces := make([]subFace, 0, len(m.Tris))
	for ti, tr := range m.Tris {
		sh := int32(0)
		if ti < len(m.Shell) {
			sh = m.Shell[ti]
		}
		v0 := weldPos(m.Corners[tr[0]].Pos, sh)
		v1 := weldPos(m.Corners[tr[1]].Pos, sh)
		v2 := weldPos(m.Corners[tr[2]].Pos, sh)
		if v0 == v1 || v1 == v2 || v2 == v0 {
			continue
		}
		triFaces = append(triFaces, subFace{
			verts: []int32{v0, v1, v2},
			uvs:   []mesh.Vec2{m.Corners[tr[0]].UV, m.Corners[tr[1]].UV, m.Corners[tr[2]].UV},
			shell: sh,
		})
	}
	if len(triFaces) == 0 {
		return nil, errors.New("build: mesh has no valid triangles to subdivide")
	}

	// Step 2: Deterministically merge adjacent coplanar triangle pairs into
	// convex quads so standard triangulated boxes/extrusions subdivide cleanly
	// as quad cages instead of pinched triangle poles.
	faces := mergeCoplanarQuads(verts, triFaces)

	// Step 3: Run deterministic Catmull-Clark iterations.
	creaseCos := -2.0 // disabled when CreaseAngle <= 0
	if opts.CreaseAngle > 0 {
		creaseCos = det.Cos(opts.CreaseAngle)
	}
	for lvl := 0; lvl < opts.Levels; lvl++ {
		verts, faces = catmullClarkStep(verts, faces, creaseCos)
	}

	// Step 4: Convert subdivided quad faces back into Greenware *mesh.Mesh with
	// smooth/creased vertex normals.
	out := &mesh.Mesh{Positions: verts}
	for _, f := range faces {
		n := len(f.verts)
		if n < 3 {
			continue
		}
		// Compute face normal.
		fn := faceNormal(verts, f.verts)
		base := int32(len(out.Corners))
		for i := 0; i < n; i++ {
			out.Corners = append(out.Corners, mesh.Corner{
				Pos:    f.verts[i],
				Normal: fn,
				UV:     f.uvs[i],
			})
		}
		for i := 1; i+1 < n; i++ {
			out.Tris = append(out.Tris, mesh.Tri{base, base + int32(i), base + int32(i+1)})
			out.Shell = append(out.Shell, f.shell)
		}
	}

	// Smooth vertex normals per position (or respect crease threshold).
	recomputeSubdivNormals(out, creaseCos)
	return out, nil
}

// CatmullClark subdivides a general polygon control cage (e.g. from Kiln or
// explicit quad cages) directly into a deterministic *mesh.Mesh.
func CatmullClark(verts []mesh.Vec3, faces [][]int, levels int) (*mesh.Mesh, error) {
	if len(verts) == 0 || len(faces) == 0 {
		return nil, errors.New("build: empty Catmull-Clark control mesh")
	}
	if levels < 0 || levels > 4 {
		return nil, fmt.Errorf("build: Catmull-Clark levels %d out of range 0..4", levels)
	}
	curVerts := append([]mesh.Vec3(nil), verts...)
	curFaces := make([]subFace, 0, len(faces))
	for _, f := range faces {
		if len(f) < 3 {
			continue
		}
		vs := make([]int32, len(f))
		uvs := make([]mesh.Vec2, len(f))
		for i, vi := range f {
			if vi < 0 || vi >= len(verts) {
				return nil, fmt.Errorf("build: Catmull-Clark vertex index %d out of range", vi)
			}
			vs[i] = int32(vi)
		}
		curFaces = append(curFaces, subFace{verts: vs, uvs: uvs, shell: 0})
	}
	for l := 0; l < levels; l++ {
		curVerts, curFaces = catmullClarkStep(curVerts, curFaces, -2.0)
	}
	out := &mesh.Mesh{Positions: curVerts}
	for _, f := range curFaces {
		fn := faceNormal(curVerts, f.verts)
		base := int32(len(out.Corners))
		for i := range f.verts {
			out.Corners = append(out.Corners, mesh.Corner{Pos: f.verts[i], Normal: fn, UV: f.uvs[i]})
		}
		for i := 1; i+1 < len(f.verts); i++ {
			out.Tris = append(out.Tris, mesh.Tri{base, base + int32(i), base + int32(i+1)})
			out.Shell = append(out.Shell, 0)
		}
	}
	recomputeSubdivNormals(out, -2.0)
	u, err := out.ProjectUV(mesh.ProjBox, mesh.ProjectOptions{Axis: 1})
	if err != nil {
		return out, nil
	}
	return u, nil
}

type weldKey struct{ x, y, z int64 }

func weldMeshPositions(m *mesh.Mesh, eps float64) ([]mesh.Vec3, []int32) {
	// Deterministic linear scan with quantized key lookup (lookup-only map, never iterated!).
	keyToIdx := make(map[weldKey]int32, len(m.Positions))
	remap := make([]int32, len(m.Positions))
	out := make([]mesh.Vec3, 0, len(m.Positions))
	for i, p := range m.Positions {
		k := weldKey{
			x: int64(math.RoundToEven(p[0] / eps)),
			y: int64(math.RoundToEven(p[1] / eps)),
			z: int64(math.RoundToEven(p[2] / eps)),
		}
		if idx, ok := keyToIdx[k]; ok {
			remap[i] = idx
		} else {
			idx = int32(len(out))
			out = append(out, p)
			keyToIdx[k] = idx
			remap[i] = idx
		}
	}
	return out, remap
}

func mergeCoplanarQuads(verts []mesh.Vec3, tris []subFace) []subFace {
	n := len(tris)
	normals := make([]mesh.Vec3, n)
	for i, f := range tris {
		normals[i] = faceNormal(verts, f.verts)
	}
	// Map undirected edge -> up to 2 incident triangle indices (never iterated).
	type pair struct{ f0, f1 int }
	edgeTris := make(map[subEdgeKey]pair, n*3)
	edgeList := make([]subEdgeKey, 0, n*3)
	for fi, f := range tris {
		for k := 0; k < 3; k++ {
			ek := makeSubEdge(f.verts[k], f.verts[(k+1)%3])
			p, ok := edgeTris[ek]
			if !ok {
				edgeTris[ek] = pair{f0: fi, f1: -1}
				edgeList = append(edgeList, ek)
			} else if p.f1 == -1 {
				p.f1 = fi
				edgeTris[ek] = p
			} else {
				p.f1 = -2 // non-manifold (>= 3 incident faces), permanently ineligible
				edgeTris[ek] = p
			}
		}
	}

	used := make([]bool, n)
	out := make([]subFace, 0, n)
	// Walk edges in deterministic discovery order.
	for _, ek := range edgeList {
		p := edgeTris[ek]
		if p.f1 < 0 || used[p.f0] || used[p.f1] {
			continue
		}
		if tris[p.f0].shell != tris[p.f1].shell {
			continue
		}
		if mesh.Dot(normals[p.f0], normals[p.f1]) < 0.9999 {
			continue
		}
		// Build ordered quad around the shared diagonal.
		f0, f1 := tris[p.f0], tris[p.f1]
		i0 := findEdgeStart(f0.verts, ek)
		i1 := findEdgeStart(f1.verts, ek)
		if i0 < 0 || i1 < 0 {
			continue
		}
		// f0 has edge (vA -> vB) at (i0, (i0+1)%3), opposite vertex vC at (i0+2)%3.
		// f1 has reversed edge (vB -> vA) at (i1, (i1+1)%3), opposite vertex vD at (i1+2)%3.
		vA := f0.verts[i0]
		vB := f0.verts[(i0+1)%3]
		vC := f0.verts[(i0+2)%3]
		vD := f1.verts[(i1+2)%3]
		if f1.verts[i1] != vB || f1.verts[(i1+1)%3] != vA {
			continue
		}
		// Preserve UV chart seams: do not merge two triangles across an edge if
		// their corner UVs disagree along the shared vertices vA or vB.
		uvA0, uvB0 := f0.uvs[i0], f0.uvs[(i0+1)%3]
		uvB1, uvA1 := f1.uvs[i1], f1.uvs[(i1+1)%3]
		if math.Abs(uvA0[0]-uvA1[0]) > 1e-5 || math.Abs(uvA0[1]-uvA1[1]) > 1e-5 ||
			math.Abs(uvB0[0]-uvB1[0]) > 1e-5 || math.Abs(uvB0[1]-uvB1[1]) > 1e-5 {
			continue
		}
		// Check convexity: cross products at all 4 quad corners align with face normal.
		qVerts := []int32{vA, vD, vB, vC}
		qUVs := []mesh.Vec2{
			f0.uvs[i0], f1.uvs[(i1+2)%3], f0.uvs[(i0+1)%3], f0.uvs[(i0+2)%3],
		}
		if !isConvexQuad(verts, qVerts, normals[p.f0]) {
			continue
		}
		used[p.f0] = true
		used[p.f1] = true
		out = append(out, subFace{verts: qVerts, uvs: qUVs, shell: f0.shell})
	}
	for i := 0; i < n; i++ {
		if !used[i] {
			out = append(out, tris[i])
		}
	}
	return out
}

func findEdgeStart(vs []int32, ek subEdgeKey) int {
	for i := 0; i < len(vs); i++ {
		if makeSubEdge(vs[i], vs[(i+1)%len(vs)]) == ek {
			return i
		}
	}
	return -1
}

func isConvexQuad(verts []mesh.Vec3, q []int32, nrm mesh.Vec3) bool {
	for i := 0; i < 4; i++ {
		a := verts[q[i]]
		b := verts[q[(i+1)%4]]
		c := verts[q[(i+2)%4]]
		cr := mesh.Cross(mesh.Sub(b, a), mesh.Sub(c, b))
		if mesh.Dot(cr, nrm) <= 1e-10 {
			return false
		}
	}
	return true
}

func faceNormal(verts []mesh.Vec3, vs []int32) mesh.Vec3 {
	if len(vs) < 3 {
		return mesh.Vec3{0, 1, 0}
	}
	var sum mesh.Vec3
	p0 := verts[vs[0]]
	for i := 1; i+1 < len(vs); i++ {
		cr := mesh.Cross(mesh.Sub(verts[vs[i]], p0), mesh.Sub(verts[vs[i+1]], p0))
		sum = mesh.Add(sum, cr)
	}
	l := det.Sqrt(float64(sum[0]*sum[0]) + float64(sum[1]*sum[1]) + float64(sum[2]*sum[2]))
	if l <= 1e-14 {
		return mesh.Vec3{0, 1, 0}
	}
	return mesh.Vec3{sum[0] / l, sum[1] / l, sum[2] / l}
}

func catmullClarkStep(verts []mesh.Vec3, faces []subFace, creaseCos float64) ([]mesh.Vec3, []subFace) {
	nOrig := len(verts)
	nFaces := len(faces)

	// 1. Face points (centroid of each face) and face normals.
	facePts := make([]mesh.Vec3, nFaces)
	faceNormals := make([]mesh.Vec3, nFaces)
	for fi, f := range faces {
		var sum mesh.Vec3
		for _, vi := range f.verts {
			sum = mesh.Add(sum, verts[vi])
		}
		inv := 1.0 / float64(len(f.verts))
		facePts[fi] = mesh.Scale(sum, inv)
		faceNormals[fi] = faceNormal(verts, f.verts)
	}

	// 2. Collect all undirected edges and incident faces; sort edges canonically
	//    by (a, b) so vertex indexing has ZERO map-iteration dependence!
	type edgeRec struct {
		key   subEdgeKey
		faces []int
		sharp bool
	}
	edgeMap := make(map[subEdgeKey]int, nFaces*4)
	edges := make([]edgeRec, 0, nFaces*4)
	for fi, f := range faces {
		nf := len(f.verts)
		for k := 0; k < nf; k++ {
			ek := makeSubEdge(f.verts[k], f.verts[(k+1)%nf])
			idx, ok := edgeMap[ek]
			if !ok {
				idx = len(edges)
				edgeMap[ek] = idx
				edges = append(edges, edgeRec{key: ek, faces: []int{fi}})
			} else {
				edges[idx].faces = append(edges[idx].faces, fi)
			}
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].key.a != edges[j].key.a {
			return edges[i].key.a < edges[j].key.a
		}
		return edges[i].key.b < edges[j].key.b
	})
	// Rebuild index lookup after canonical sort.
	for i := range edges {
		edgeMap[edges[i].key] = i
		if len(edges[i].faces) != 2 {
			edges[i].sharp = true
		} else if creaseCos > -1.5 {
			d := mesh.Dot(faceNormals[edges[i].faces[0]], faceNormals[edges[i].faces[1]])
			if d < creaseCos {
				edges[i].sharp = true
			}
		}
	}

	// 3. Edge points.
	edgePts := make([]mesh.Vec3, len(edges))
	edgeMids := make([]mesh.Vec3, len(edges))
	for i, e := range edges {
		mid := mesh.Scale(mesh.Add(verts[e.key.a], verts[e.key.b]), 0.5)
		edgeMids[i] = mid
		if e.sharp || len(e.faces) != 2 {
			edgePts[i] = mid
		} else {
			s := mesh.Add(mesh.Add(verts[e.key.a], verts[e.key.b]), mesh.Add(facePts[e.faces[0]], facePts[e.faces[1]]))
			edgePts[i] = mesh.Scale(s, 0.25)
		}
	}

	// 4. Updated original vertices using deterministic incidence lists.
	vFaces := make([][]int, nOrig)
	for fi, f := range faces {
		for _, vi := range f.verts {
			vFaces[vi] = append(vFaces[vi], fi)
		}
	}
	vEdges := make([][]int, nOrig)
	vSharpEdges := make([][]int, nOrig)
	for ei, e := range edges {
		vEdges[e.key.a] = append(vEdges[e.key.a], ei)
		vEdges[e.key.b] = append(vEdges[e.key.b], ei)
		if e.sharp {
			vSharpEdges[e.key.a] = append(vSharpEdges[e.key.a], ei)
			vSharpEdges[e.key.b] = append(vSharpEdges[e.key.b], ei)
		}
	}

	newVerts := make([]mesh.Vec3, 0, nOrig+nFaces+len(edges))
	for vi := 0; vi < nOrig; vi++ {
		P := verts[vi]
		nSharp := len(vSharpEdges[vi])
		switch {
		case nSharp >= 3:
			// Corner where 3+ sharp creases meet: hold vertex exact.
			newVerts = append(newVerts, P)
		case nSharp == 2:
			// Smooth crease rule: (6*P + A + B) / 8.
			e0 := edges[vSharpEdges[vi][0]].key
			e1 := edges[vSharpEdges[vi][1]].key
			other0 := e0.a
			if other0 == int32(vi) {
				other0 = e0.b
			}
			other1 := e1.a
			if other1 == int32(vi) {
				other1 = e1.b
			}
			v := mesh.Scale(mesh.Add(mesh.Scale(P, 6.0), mesh.Add(verts[other0], verts[other1])), 0.125)
			newVerts = append(newVerts, v)
		default:
			nf := len(vFaces[vi])
			ne := len(vEdges[vi])
			if nf == 0 || ne == 0 {
				newVerts = append(newVerts, P)
				continue
			}
			var F mesh.Vec3
			for _, fi := range vFaces[vi] {
				F = mesh.Add(F, facePts[fi])
			}
			F = mesh.Scale(F, 1.0/float64(nf))

			var R mesh.Vec3
			for _, ei := range vEdges[vi] {
				R = mesh.Add(R, edgeMids[ei])
			}
			R = mesh.Scale(R, 1.0/float64(ne))

			n := float64(ne)
			// (F + 2*R + (n-3)*P) / n
			num := mesh.Add(mesh.Add(F, mesh.Scale(R, 2.0)), mesh.Scale(P, n-3.0))
			newVerts = append(newVerts, mesh.Scale(num, 1.0/n))
		}
	}

	faceBase := int32(len(newVerts))
	newVerts = append(newVerts, facePts...)
	edgeBase := int32(len(newVerts))
	newVerts = append(newVerts, edgePts...)

	// 5. Emit one quad per face corner, interpolating UVs bilinearly.
	newFaces := make([]subFace, 0, nFaces*4)
	for fi, f := range faces {
		nf := len(f.verts)
		fIdx := faceBase + int32(fi)
		var fUV mesh.Vec2
		for k := 0; k < nf; k++ {
			fUV[0] += f.uvs[k][0]
			fUV[1] += f.uvs[k][1]
		}
		fUV[0] /= float64(nf)
		fUV[1] /= float64(nf)

		for k := 0; k < nf; k++ {
			prev := (k + nf - 1) % nf
			next := (k + 1) % nf
			vCurr := f.verts[k]
			eNext := edgeBase + int32(edgeMap[makeSubEdge(vCurr, f.verts[next])])
			ePrev := edgeBase + int32(edgeMap[makeSubEdge(f.verts[prev], vCurr)])

			uvCurr := f.uvs[k]
			uvNext := mesh.Vec2{(uvCurr[0] + f.uvs[next][0]) * 0.5, (uvCurr[1] + f.uvs[next][1]) * 0.5}
			uvPrev := mesh.Vec2{(uvCurr[0] + f.uvs[prev][0]) * 0.5, (uvCurr[1] + f.uvs[prev][1]) * 0.5}

			newFaces = append(newFaces, subFace{
				verts: []int32{vCurr, eNext, fIdx, ePrev},
				uvs:   []mesh.Vec2{uvCurr, uvNext, fUV, uvPrev},
				shell: f.shell,
			})
		}
	}
	return newVerts, newFaces
}

func recomputeSubdivNormals(m *mesh.Mesh, creaseCos float64) {
	// Accumulate area-weighted face normals per position. When creaseCos > -1.5,
	// only blend adjacent triangles whose face normals agree within CreaseAngle.
	triNorms := make([]mesh.Vec3, len(m.Tris))
	triRaw := make([]mesh.Vec3, len(m.Tris))
	posTris := make([][]int, len(m.Positions))
	for ti, tr := range m.Tris {
		a := m.Positions[m.Corners[tr[0]].Pos]
		b := m.Positions[m.Corners[tr[1]].Pos]
		c := m.Positions[m.Corners[tr[2]].Pos]
		cr := mesh.Cross(mesh.Sub(b, a), mesh.Sub(c, a))
		triRaw[ti] = cr
		l := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
		if l > 1e-14 {
			triNorms[ti] = mesh.Vec3{cr[0] / l, cr[1] / l, cr[2] / l}
		} else {
			triNorms[ti] = mesh.Vec3{0, 1, 0}
		}
		for k := 0; k < 3; k++ {
			p := m.Corners[tr[k]].Pos
			posTris[p] = append(posTris[p], ti)
		}
	}
	if creaseCos <= -1.5 {
		posNorm := make([]mesh.Vec3, len(m.Positions))
		for p, list := range posTris {
			var acc mesh.Vec3
			for _, ti := range list {
				acc = mesh.Add(acc, triRaw[ti])
			}
			l := det.Sqrt(float64(acc[0]*acc[0]) + float64(acc[1]*acc[1]) + float64(acc[2]*acc[2]))
			if l > 1e-14 {
				posNorm[p] = mesh.Vec3{acc[0] / l, acc[1] / l, acc[2] / l}
			} else {
				posNorm[p] = mesh.Vec3{0, 1, 0}
			}
		}
		for i := range m.Corners {
			m.Corners[i].Normal = posNorm[m.Corners[i].Pos]
		}
		return
	}
	for ti, tr := range m.Tris {
		refN := triNorms[ti]
		for k := 0; k < 3; k++ {
			ci := tr[k]
			p := m.Corners[ci].Pos
			var acc mesh.Vec3
			for _, oti := range posTris[p] {
				if mesh.Dot(refN, triNorms[oti]) >= creaseCos {
					acc = mesh.Add(acc, triRaw[oti])
				}
			}
			l := det.Sqrt(float64(acc[0]*acc[0]) + float64(acc[1]*acc[1]) + float64(acc[2]*acc[2]))
			if l > 1e-14 {
				m.Corners[ci].Normal = mesh.Vec3{acc[0] / l, acc[1] / l, acc[2] / l}
			} else {
				m.Corners[ci].Normal = refN
			}
		}
	}
}
