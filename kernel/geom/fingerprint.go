package geom

import (
	"math"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// FingerprintDim is the fixed dimension of Greenware's deterministic geometric
// shape descriptor. It feeds CorkScrewDB's vector channel directly without
// requiring any neural model.
const FingerprintDim = 64

// FingerprintSchemaV2 identifies the rotation-, scale-, translation-, and
// triangle-order-invariant v2 shape descriptor format.
const FingerprintSchemaV2 = "greenware.fingerprint/2"

// FingerprintSummary carries the 64D L2-normalized pure-shape vector plus
// separated physical size, principal orientation, and topological metadata.
type FingerprintSummary struct {
	Schema        string                  `json:"schema"`
	Vector        [FingerprintDim]float32 `json:"vector"`
	Eigenvalues   [3]float64              `json:"eigenvalues"`
	PrincipalAxes [3][3]float64           `json:"principal_axes"`
	Compactness   float64                 `json:"compactness"`
	BoundsMin     [3]float64              `json:"bounds_min"`
	BoundsMax     [3]float64              `json:"bounds_max"`
	Size          [3]float64              `json:"size"`
	Diagonal      float64                 `json:"diagonal"`
	SurfaceAreaM2 float64                 `json:"surface_area_m2"`
	VolumeM3      float64                 `json:"volume_m3"`
	Triangles     int                     `json:"triangles"`
	Watertight    bool                    `json:"watertight"`
	ValidVolume   bool                    `json:"valid_volume"`
	Sockets       int                     `json:"sockets"`
}

// Fingerprint computes a strictly deterministic, pure-Go 64-dimensional shape
// descriptor (schema greenware.fingerprint/2) that is invariant to 3D rotation,
// translation, uniform scaling, and input triangle permutation:
//
//   - [0..5]:   Dimensionless principal area-covariance eigenvalue fractions,
//     aspect ratios sqrt(λ2/λ1), sqrt(λ3/λ1), and isoperimetric compactness
//   - [6..21]:  16-bin rotation-invariant pairwise surface normal-angle histogram
//   - [22..53]: 32-bin scale/rotation-invariant D2 pairwise interior-point distance histogram
//   - [54..61]: 8-bin scale/rotation-invariant D1 radial distance-to-centroid histogram
//   - [62..63]: Oriented-frame volume fill ratio & surface-area compactness ratio
//
// Physical size, world orientation, triangle count, watertightness, and socket
// count are kept in explicit metadata fields rather than polluting shape cosine
// similarity. All arithmetic avoids FMA fusion and map iteration so amd64 and
// arm64 produce bit-identical float32 vectors.
func Fingerprint(tris []Tri, socketCount int, watertight bool) FingerprintSummary {
	out := FingerprintSummary{
		Schema:      FingerprintSchemaV2,
		Triangles:   len(tris),
		Sockets:     socketCount,
		Watertight:  watertight,
		ValidVolume: watertight,
	}
	if len(tris) == 0 {
		return out
	}

	// Pass 1: exact bounds, surface area, signed volume, and continuous area-weighted centroid.
	lo := tris[0][0]
	hi := tris[0][0]
	var totalArea, signedVol float64
	var centroid Vec

	type triElem struct {
		tr      Tri
		center  Vec
		normal  Vec
		area    float64
		keyDist float64
		keyRad  float64
		keyPeri float64
	}
	elems := make([]triElem, 0, len(tris))

	finite3 := func(v Vec) bool {
		return !math.IsNaN(v[0]) && !math.IsInf(v[0], 0) &&
			!math.IsNaN(v[1]) && !math.IsInf(v[1], 0) &&
			!math.IsNaN(v[2]) && !math.IsInf(v[2], 0)
	}

	// Pass 0: finite bounding box so degeneracy thresholds are strictly scale-invariant.
	hasFinite := false
	for _, tr := range tris {
		if !finite3(tr[0]) || !finite3(tr[1]) || !finite3(tr[2]) {
			continue
		}
		hasFinite = true
		for k := 0; k < 3; k++ {
			p := tr[k]
			for a := 0; a < 3; a++ {
				if p[a] < lo[a] {
					lo[a] = p[a]
				}
				if p[a] > hi[a] {
					hi[a] = p[a]
				}
			}
		}
	}
	if !hasFinite {
		return out
	}
	size := Vec{hi[0] - lo[0], hi[1] - lo[1], hi[2] - lo[2]}
	diag := det.Sqrt(float64(size[0]*size[0]) + float64(size[1]*size[1]) + float64(size[2]*size[2]))
	out.BoundsMin = [3]float64(lo)
	out.BoundsMax = [3]float64(hi)
	out.Size = [3]float64(size)
	out.Diagonal = diag
	if !(diag > 0) || math.IsNaN(diag) || math.IsInf(diag, 0) {
		return out
	}
	areaEps := float64(1e-12 * float64(diag*diag))

	for _, tr := range tris {
		if !finite3(tr[0]) || !finite3(tr[1]) || !finite3(tr[2]) {
			continue
		}
		e1 := mesh.Sub(tr[1], tr[0])
		e2 := mesh.Sub(tr[2], tr[0])
		cr := mesh.Cross(e1, e2)
		cl := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
		area := float64(0.5 * cl)
		if !(area > areaEps) {
			continue
		}
		c := Vec{
			(tr[0][0] + tr[1][0] + tr[2][0]) / 3.0,
			(tr[0][1] + tr[1][1] + tr[2][1]) / 3.0,
			(tr[0][2] + tr[1][2] + tr[2][2]) / 3.0,
		}
		nrm := Vec{cr[0] / cl, cr[1] / cl, cr[2] / cl}
		totalArea += area
		// Translate relative to lo before signed-volume accumulation for numerical stability;
		// volume is ONLY exposed for validated closed solids so open meshes stay 100%
		// translation-invariant!
		aRel := mesh.Sub(tr[0], lo)
		bRel := mesh.Sub(tr[1], lo)
		cRel := mesh.Sub(tr[2], lo)
		signedVol += mesh.Dot(aRel, mesh.Cross(bRel, cRel)) / 6.0
		centroid[0] += float64(c[0] * area)
		centroid[1] += float64(c[1] * area)
		centroid[2] += float64(c[2] * area)
		elems = append(elems, triElem{tr: tr, center: c, normal: nrm, area: area})
	}

	out.SurfaceAreaM2 = totalArea
	if watertight {
		out.VolumeM3 = math.Abs(signedVol)
	} else {
		out.VolumeM3 = 0
	}

	if !(totalArea > areaEps) || len(elems) == 0 {
		return out
	}
	centroid = Vec{centroid[0] / totalArea, centroid[1] / totalArea, centroid[2] / totalArea}

	// Pass 2: exact continuous triangle surface covariance matrix about centroid:
	// Cov = (1 / totalArea) * sum( (area / 12) * (v0*v0^T + v1*v1^T + v2*v2^T + 9*c*c^T) )
	// Mathematically exact and invariant to triangle subdivision, order, and rotation.
	var cov [3][3]float64
	for i := range elems {
		e := &elems[i]
		v0 := mesh.Sub(e.tr[0], centroid)
		v1 := mesh.Sub(e.tr[1], centroid)
		v2 := mesh.Sub(e.tr[2], centroid)
		vc := mesh.Sub(e.center, centroid)
		w := e.area / 12.0
		for r := 0; r < 3; r++ {
			for col := r; col < 3; col++ {
				term := float64(v0[r]*v0[col]) + float64(v1[r]*v1[col]) + float64(v2[r]*v2[col]) + float64(9.0*float64(vc[r]*vc[col]))
				cov[r][col] += float64(w * term)
			}
		}
		// Compute rotation-invariant sorting keys for deterministic order-invariant sampling.
		cd := vecLen3(vc)
		e.keyDist = cd
		if cd > 1e-12 {
			e.keyRad = math.Abs(mesh.Dot(e.normal, Vec{vc[0] / cd, vc[1] / cd, vc[2] / cd}))
		}
		e.keyPeri = vecLen3(mesh.Sub(e.tr[1], e.tr[0])) + vecLen3(mesh.Sub(e.tr[2], e.tr[1])) + vecLen3(mesh.Sub(e.tr[0], e.tr[2]))
	}
	invArea := 1.0 / totalArea
	for r := 0; r < 3; r++ {
		for col := r; col < 3; col++ {
			cov[r][col] = float64(cov[r][col] * invArea)
			cov[col][r] = cov[r][col]
		}
	}

	eigs, axes := symEigen3x3(cov)
	out.Eigenvalues = eigs
	out.PrincipalAxes = axes

	trace := eigs[0] + eigs[1] + eigs[2]
	if !(trace > float64(1e-18*float64(diag*diag))) {
		return out
	}
	charRadius := det.Sqrt(trace)

	// Strictly SO(3) rotation- and translation-invariant bounding sphere radius
	// about centroid (never depends on eigenvector choice inside repeated eigenspaces!).
	maxR := 0.0
	for _, e := range elems {
		for k := 0; k < 3; k++ {
			r := vecLen3(mesh.Sub(e.tr[k], centroid))
			if r > maxR {
				maxR = r
			}
		}
	}

	// Sort triangles by strictly transitive, quantized rotation- and scale-invariant
	// keys so stratified sampling is invariant to input permutation across tie groups.
	invCR := 1.0 / charRadius
	invAreaKey := 1.0 / totalArea
	quantKey := func(v float64) int64 {
		return int64(math.RoundToEven(float64(v * 1e6)))
	}
	sort.Slice(elems, func(i, j int) bool {
		a, b := elems[i], elems[j]
		if qa, qb := quantKey(float64(a.keyDist*invCR)), quantKey(float64(b.keyDist*invCR)); qa != qb {
			return qa < qb
		}
		if qa, qb := quantKey(float64(a.area*invAreaKey)), quantKey(float64(b.area*invAreaKey)); qa != qb {
			return qa < qb
		}
		if qa, qb := quantKey(a.keyRad), quantKey(b.keyRad); qa != qb {
			return qa < qb
		}
		if qa, qb := quantKey(float64(a.keyPeri*invCR)), quantKey(float64(b.keyPeri*invCR)); qa != qb {
			return qa < qb
		}
		return a.keyDist < b.keyDist
	})

	// Build deterministic area-weighted interior surface samples (up to 96 points).
	type surfSample struct {
		pos    Vec
		normal Vec
		weight float64
	}
	const maxSamples = 96
	samples := make([]surfSample, 0, maxSamples)

	// Deterministic 4-point symmetric barycentric quadrature for large triangles
	// so coarse meshes (like 12-tri cubes) sample interiors evenly and independently
	// of diagonal triangulation or vertex ordering.
	bary4 := [4][3]float64{
		{1.0 / 3.0, 1.0 / 3.0, 1.0 / 3.0},
		{0.6, 0.2, 0.2},
		{0.2, 0.6, 0.2},
		{0.2, 0.2, 0.6},
	}
	if len(elems)*4 <= maxSamples {
		for _, e := range elems {
			w := e.area / 4.0
			for _, b := range bary4 {
				p := Vec{
					float64(e.tr[0][0]*b[0]) + float64(e.tr[1][0]*b[1]) + float64(e.tr[2][0]*b[2]),
					float64(e.tr[0][1]*b[0]) + float64(e.tr[1][1]*b[1]) + float64(e.tr[2][1]*b[2]),
					float64(e.tr[0][2]*b[0]) + float64(e.tr[1][2]*b[1]) + float64(e.tr[2][2]*b[2]),
				}
				samples = append(samples, surfSample{pos: p, normal: e.normal, weight: w})
			}
		}
	} else {
		step := totalArea / float64(maxSamples)
		acc := 0.0
		nextTarget := float64(step * 0.5)
		for _, e := range elems {
			prevAcc := acc
			acc += e.area
			subIdx := 0
			for len(samples) < maxSamples && acc >= nextTarget {
				b := bary4[subIdx%4]
				if subIdx == 0 && acc-prevAcc < float64(step*1.5) {
					b = bary4[0]
				}
				p := Vec{
					float64(e.tr[0][0]*b[0]) + float64(e.tr[1][0]*b[1]) + float64(e.tr[2][0]*b[2]),
					float64(e.tr[0][1]*b[0]) + float64(e.tr[1][1]*b[1]) + float64(e.tr[2][1]*b[2]),
					float64(e.tr[0][2]*b[0]) + float64(e.tr[1][2]*b[1]) + float64(e.tr[2][2]*b[2]),
				}
				samples = append(samples, surfSample{pos: p, normal: e.normal, weight: step})
				nextTarget += step
				subIdx++
			}
		}
	}

	var raw [FingerprintDim]float64

	// [0..5]: Dimensionless principal inertia / covariance invariants + compactness.
	raw[0] = eigs[0] / trace
	raw[1] = eigs[1] / trace
	raw[2] = eigs[2] / trace
	if eigs[0] > 1e-18 {
		raw[3] = det.Sqrt(max(0, eigs[1]/eigs[0]))
		raw[4] = det.Sqrt(max(0, eigs[2]/eigs[0]))
	}
	// Isoperimetric sphericity / compactness: 36*pi*V^2 / A^3 in [0, 1] (closed solids only).
	if watertight && totalArea > areaEps && out.VolumeM3 > 0 {
		a3 := float64(float64(totalArea*totalArea) * totalArea)
		if a3 > 0 && !math.IsInf(a3, 0) {
			comp := float64(36.0*math.Pi*float64(out.VolumeM3*out.VolumeM3)) / a3
			if comp > 1.0 {
				comp = 1.0
			}
			if !math.IsNaN(comp) && !math.IsInf(comp, 0) {
				out.Compactness = comp
				raw[5] = comp
			}
		}
	}

	// [6..21]: 16-bin rotation-invariant pairwise normal-angle histogram over [0, pi]
	//          using linear soft-binning so right-angle faces never flicker across bin boundaries.
	// [22..53]: 32-bin rotation/scale-invariant D2 pairwise distance histogram normalized by 4*charRadius.
	var angBins [16]float64
	var d2Bins [32]float64
	var pairWeight float64
	invD2Scale := 1.0 / float64(4.0*charRadius)
	invPi := 1.0 / math.Pi
	addSoft := func(bins []float64, t, w float64) {
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		pos := float64(t * float64(len(bins)-1))
		lo := int(pos)
		if lo >= len(bins)-1 {
			bins[len(bins)-1] += w
			return
		}
		frac := pos - float64(lo)
		bins[lo] += float64(w * (1.0 - frac))
		bins[lo+1] += float64(w * frac)
	}
	for i := 0; i < len(samples); i++ {
		for j := i + 1; j < len(samples); j++ {
			w := float64(samples[i].weight * samples[j].weight)
			pairWeight += w

			// Pairwise normal angle (strictly rotation-invariant).
			dot := mesh.Dot(samples[i].normal, samples[j].normal)
			if dot < -1 {
				dot = -1
			} else if dot > 1 {
				dot = 1
			}
			ang := det.Acos(dot)
			addSoft(angBins[:], float64(ang*invPi), w)

			// Pairwise Euclidean distance normalized by characteristic radius.
			d := vecLen3(mesh.Sub(samples[i].pos, samples[j].pos))
			addSoft(d2Bins[:], float64(d*invD2Scale), w)
		}
	}
	if pairWeight > 0 && !math.IsNaN(pairWeight) && !math.IsInf(pairWeight, 0) {
		invPW := 1.0 / pairWeight
		for i := 0; i < 16; i++ {
			raw[6+i] = float64(angBins[i] * invPW)
		}
		for i := 0; i < 32; i++ {
			raw[22+i] = float64(d2Bins[i] * invPW)
		}
	}

	// [54..61]: 8-bin rotation/scale-invariant D1 radial distance-to-centroid histogram.
	var d1Bins [8]float64
	var wSum float64
	invD1Scale := 1.0 / float64(2.5*charRadius)
	for _, s := range samples {
		r := vecLen3(mesh.Sub(s.pos, centroid))
		addSoft(d1Bins[:], float64(r*invD1Scale), s.weight)
		wSum += s.weight
	}
	if wSum > 0 && !math.IsNaN(wSum) && !math.IsInf(wSum, 0) {
		invW := 1.0 / wSum
		for i := 0; i < 8; i++ {
			raw[54+i] = float64(d1Bins[i] * invW)
		}
	}

	// [62..63]: Strictly SO(3) rotation- & scale-invariant volumetric fill and
	// surface-to-bounding-sphere ratios (derived purely from eigenvalues & maxR,
	// so repeated eigenvalues like a rotated cube remain 100% invariant!).
	if watertight && maxR > 0 {
		sphVol := float64((4.0 / 3.0) * math.Pi * float64(float64(maxR*maxR)*maxR))
		if sphVol > 0 && !math.IsInf(sphVol, 0) {
			fill := out.VolumeM3 / sphVol
			if fill > 1 {
				fill = 1
			}
			if !math.IsNaN(fill) {
				raw[62] = fill
			}
		}
	}
	if maxR > 0 {
		sphArea := float64(4.0 * math.Pi * float64(maxR*maxR))
		if sphArea > 0 && !math.IsInf(sphArea, 0) {
			ar := totalArea / sphArea
			if ar > 4 {
				ar = 4
			}
			if !math.IsNaN(ar) {
				raw[63] = float64(ar * 0.25)
			}
		}
	}

	// L2-normalize into float32 vector.
	var normSq float64
	for i := 0; i < FingerprintDim; i++ {
		if math.IsNaN(raw[i]) || math.IsInf(raw[i], 0) {
			raw[i] = 0
		}
		normSq += float64(raw[i] * raw[i])
	}
	norm := det.Sqrt(normSq)
	if norm > 1e-12 {
		for i := 0; i < FingerprintDim; i++ {
			out.Vector[i] = det.Round32(raw[i] / norm)
		}
	}
	return out
}

func vecLen3(v Vec) float64 {
	return det.Sqrt(float64(v[0]*v[0]) + float64(v[1]*v[1]) + float64(v[2]*v[2]))
}

// symEigen3x3 computes eigenvalues (sorted descending) and corresponding unit
// eigenvectors of a 3x3 real symmetric matrix using deterministic Jacobi
// rotations (no FMA fusion, bit-identical across amd64 and arm64).
func symEigen3x3(a [3][3]float64) ([3]float64, [3][3]float64) {
	// Normalize by max absolute entry so nanometre-scale covariances (L^2 ~ 1e-18)
	// diagonalize cleanly instead of hitting an absolute off-diagonal cutoff.
	scale := 0.0
	for r := 0; r < 3; r++ {
		for col := 0; col < 3; col++ {
			if v := math.Abs(a[r][col]); v > scale {
				scale = v
			}
		}
	}
	v := [3][3]float64{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}
	if !(scale > 0) || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return [3]float64{}, v
	}
	invScale := 1.0 / scale
	for r := 0; r < 3; r++ {
		for col := 0; col < 3; col++ {
			a[r][col] = float64(a[r][col] * invScale)
		}
	}
	for sweep := 0; sweep < 24; sweep++ {
		// Find largest off-diagonal element deterministically.
		p, q := 0, 1
		maxOff := math.Abs(a[0][1])
		if o := math.Abs(a[0][2]); o > maxOff {
			maxOff, p, q = o, 0, 2
		}
		if o := math.Abs(a[1][2]); o > maxOff {
			maxOff, p, q = o, 1, 2
		}
		if maxOff < 1e-15 {
			break
		}
		apq := a[p][q]
		tau := (a[q][q] - a[p][p]) / float64(2.0*apq)
		var t float64
		if tau >= 0 {
			t = 1.0 / (tau + det.Sqrt(1.0+float64(tau*tau)))
		} else {
			t = -1.0 / (-tau + det.Sqrt(1.0+float64(tau*tau)))
		}
		c := 1.0 / det.Sqrt(1.0+float64(t*t))
		s := float64(t * c)

		app, aqq := a[p][p], a[q][q]
		a[p][p] = app - float64(t*apq)
		a[q][q] = aqq + float64(t*apq)
		a[p][q], a[q][p] = 0, 0
		for r := 0; r < 3; r++ {
			if r == p || r == q {
				continue
			}
			arp, arq := a[r][p], a[r][q]
			a[r][p] = float64(c*arp) - float64(s*arq)
			a[p][r] = a[r][p]
			a[r][q] = float64(s*arp) + float64(c*arq)
			a[q][r] = a[r][q]
		}
		for r := 0; r < 3; r++ {
			vrp, vrq := v[r][p], v[r][q]
			v[r][p] = float64(c*vrp) - float64(s*vrq)
			v[r][q] = float64(s*vrp) + float64(c*vrq)
		}
	}

	eigs := [3]float64{a[0][0], a[1][1], a[2][2]}
	// Transpose columns of v into row eigenvectors.
	axes := [3][3]float64{
		{v[0][0], v[1][0], v[2][0]},
		{v[0][1], v[1][1], v[2][1]},
		{v[0][2], v[1][2], v[2][2]},
	}
	// Clamp tiny negative roundoff and sort descending by eigenvalue.
	for i := 0; i < 3; i++ {
		if eigs[i] < 0 {
			eigs[i] = 0
		}
		eigs[i] = float64(eigs[i] * scale)
	}
	for i := 0; i < 3; i++ {
		for j := i + 1; j < 3; j++ {
			if eigs[j] > eigs[i] {
				eigs[i], eigs[j] = eigs[j], eigs[i]
				axes[i], axes[j] = axes[j], axes[i]
			}
		}
	}
	return eigs, axes
}

// FingerprintMesh computes Fingerprint directly from a kernel mesh after
// bounds-checking every triangle corner and position index safely. Volume and
// compactness are exposed ONLY for meshes satisfying ValidVolume (closed,
// outward-oriented, zero self-intersections, zero inter-shell overlaps).
func FingerprintMesh(m *mesh.Mesh, socketCount int) FingerprintSummary {
	if m == nil {
		return FingerprintSummary{Schema: FingerprintSchemaV2}
	}
	tris := make([]Tri, 0, len(m.Tris))
	nCorners := len(m.Corners)
	nPos := len(m.Positions)
	for _, t := range m.Tris {
		if t[0] < 0 || int(t[0]) >= nCorners || t[1] < 0 || int(t[1]) >= nCorners || t[2] < 0 || int(t[2]) >= nCorners {
			continue
		}
		pa, pb, pc := m.Corners[t[0]].Pos, m.Corners[t[1]].Pos, m.Corners[t[2]].Pos
		if pa < 0 || int(pa) >= nPos || pb < 0 || int(pb) >= nPos || pc < 0 || int(pc) >= nPos {
			continue
		}
		tris = append(tris, Tri{m.Positions[pa], m.Positions[pb], m.Positions[pc]})
	}
	rep := mesh.AnalyzeManufacturability(m)
	fp := Fingerprint(tris, socketCount, rep.ValidVolume)
	fp.Watertight = rep.Watertight
	fp.ValidVolume = rep.ValidVolume
	return fp
}
