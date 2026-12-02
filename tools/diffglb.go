package tools

import (
	"fmt"
	"io"
	"math"
	"os"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/geom"
	kimg "m31labs.dev/greenware/kernel/image"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/render"
	"m31labs.dev/greenware/socket"
)

const diffGLBUsage = "greenware diff-glb <old.glb> <new.glb> [--image diff.png] [--view three-quarter|front|side|top|sheet] [--width 256] [--height 256] [--json]"

// GLBCensus holds summary counts of a decoded GLB.
type GLBCensus struct {
	Bytes      int        `json:"bytes"`
	Nodes      int        `json:"nodes"`
	Meshes     int        `json:"meshes"`
	Triangles  int        `json:"triangles"`
	Vertices   int        `json:"vertices"`
	Draws      int        `json:"draws"`
	Materials  int        `json:"materials"`
	Joints     int        `json:"joints"`
	Morphs     int        `json:"morphs"`
	Animations int        `json:"animations"`
	Sockets    int        `json:"sockets"`
	BoundsMin  [3]float64 `json:"bounds_min"`
	BoundsMax  [3]float64 `json:"bounds_max"`
}

// SocketDelta reports how a named socket changed between two GLBs.
type SocketDelta struct {
	Name          string     `json:"name"`
	Change        string     `json:"change"` // "added", "removed", "moved", "rotated"
	OldOrigin     [3]float64 `json:"old_origin,omitempty"`
	NewOrigin     [3]float64 `json:"new_origin,omitempty"`
	DistanceM     float64    `json:"distance_m,omitempty"`
	AngleDeltaDeg float64    `json:"angle_delta_deg,omitempty"`
}

// GLBDiffReport is the deterministic geometric and visual diff of two GLBs.
type GLBDiffReport struct {
	Schema                string        `json:"schema"`
	OldFile               string        `json:"old_file"`
	NewFile               string        `json:"new_file"`
	IdenticalBytes        bool          `json:"identical_bytes"`
	SurfaceComparable     bool          `json:"surface_comparable"`
	EmptyMismatch         bool          `json:"empty_mismatch,omitempty"`
	Old                   GLBCensus     `json:"old"`
	New                   GLBCensus     `json:"new"`
	DeltaTriangles        int           `json:"delta_triangles"`
	DeltaVertices         int           `json:"delta_vertices"`
	DeltaDraws            int           `json:"delta_draws"`
	DeltaBytes            int           `json:"delta_bytes"`
	BoundsMaxDeltaM       float64       `json:"bounds_max_delta_m"`
	HausdorffM            float64       `json:"hausdorff_m"`
	MaxOldToNewM          float64       `json:"max_old_to_new_m"`
	MaxNewToOldM          float64       `json:"max_new_to_old_m"`
	MeanSurfaceDistM      float64       `json:"mean_surface_dist_m"`
	SurfaceRMSM           float64       `json:"surface_rms_m"`
	SurfaceP95M           float64       `json:"surface_p95_m"`
	MeanNormalDeg         float64       `json:"mean_normal_deg"`
	MaxNormalDeg          float64       `json:"max_normal_deg"`
	SilhouetteIoU         float64       `json:"silhouette_iou"`
	NodesAdded            []string      `json:"nodes_added"`
	NodesRemoved          []string      `json:"nodes_removed"`
	SocketChanges         []SocketDelta `json:"socket_changes"`
	VisualChangedPixels   int           `json:"visual_changed_pixels"`
	VisualTotalPixels     int           `json:"visual_total_pixels"`
	VisualChangedFraction float64       `json:"visual_changed_fraction"`
	DiffImagePath         string        `json:"diff_image_path,omitempty"`
	DiffImageSHA256       string        `json:"diff_image_sha256,omitempty"`
}

// DiffGLBCommand implements `greenware diff-glb`.
func DiffGLBCommand(args []string, stdout, stderr io.Writer) int {
	p, err := parseArgs(args, flagSet{
		"image":  true,
		"view":   true,
		"width":  true,
		"height": true,
		"json":   false,
	})
	if err != nil || len(p.pos) != 2 {
		if err == nil {
			err = fmt.Errorf("two GLB files are required")
		}
		return usageError(stderr, "diff-glb", diffGLBUsage, err)
	}
	oldBytes, err := os.ReadFile(p.pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "greenware diff-glb: %v\n", err)
		return ExitUsage
	}
	newBytes, err := os.ReadFile(p.pos[1])
	if err != nil {
		fmt.Fprintf(stderr, "greenware diff-glb: %v\n", err)
		return ExitUsage
	}

	view, err := render.ParseView(p.get("view"))
	if err != nil {
		return usageError(stderr, "diff-glb", diffGLBUsage, err)
	}
	w, h := 256, 256
	if p.get("width") != "" {
		if _, err := fmt.Sscanf(p.get("width"), "%d", &w); err != nil || w < 16 || w > 2048 {
			return usageError(stderr, "diff-glb", diffGLBUsage, fmt.Errorf("invalid --width %q", p.get("width")))
		}
	}
	if p.get("height") != "" {
		if _, err := fmt.Sscanf(p.get("height"), "%d", &h); err != nil || h < 16 || h > 2048 {
			return usageError(stderr, "diff-glb", diffGLBUsage, fmt.Errorf("invalid --height %q", p.get("height")))
		}
	}

	rep, diffPNG, err := CompareGLB(p.pos[0], oldBytes, p.pos[1], newBytes, view, w, h)
	if err != nil {
		fmt.Fprintf(stderr, "greenware diff-glb: %v\n", err)
		return ExitUsage
	}
	if imgPath := p.get("image"); imgPath != "" && len(diffPNG) > 0 {
		if err := os.WriteFile(imgPath, diffPNG, 0o644); err != nil {
			fmt.Fprintf(stderr, "greenware diff-glb: %v\n", err)
			return ExitUsage
		}
		rep.DiffImagePath = imgPath
	}

	if p.has("json") {
		writeJSON(stdout, rep)
		return ExitOK
	}
	fmt.Fprintf(stdout, "diff-glb %s -> %s\n", rep.OldFile, rep.NewFile)
	fmt.Fprintf(stdout, "  bytes:     %d -> %d (%+d)\n", rep.Old.Bytes, rep.New.Bytes, rep.DeltaBytes)
	fmt.Fprintf(stdout, "  triangles: %d -> %d (%+d)\n", rep.Old.Triangles, rep.New.Triangles, rep.DeltaTriangles)
	fmt.Fprintf(stdout, "  vertices:  %d -> %d (%+d)\n", rep.Old.Vertices, rep.New.Vertices, rep.DeltaVertices)
	fmt.Fprintf(stdout, "  draws:     %d -> %d (%+d)\n", rep.Old.Draws, rep.New.Draws, rep.DeltaDraws)
	fmt.Fprintf(stdout, "  surface:   hausdorff %.6fm (old->new %.6fm, new->old %.6fm, mean %.6fm)\n",
		rep.HausdorffM, rep.MaxOldToNewM, rep.MaxNewToOldM, rep.MeanSurfaceDistM)
	fmt.Fprintf(stdout, "  visual:    %d / %d pixels changed (%.2f%%)\n",
		rep.VisualChangedPixels, rep.VisualTotalPixels, rep.VisualChangedFraction*100)
	if rep.DiffImagePath != "" {
		fmt.Fprintf(stdout, "  image:     %s (sha256 %s)\n", rep.DiffImagePath, rep.DiffImageSHA256)
	}
	for _, sc := range rep.SocketChanges {
		fmt.Fprintf(stdout, "  socket %-7s %s (%.6fm)\n", sc.Change, sc.Name, sc.DistanceM)
	}
	return ExitOK
}

// CompareGLB performs a deterministic structural, BVH geometric, and rendered
// pixel diff between two GLB byte slices.
func CompareGLB(oldName string, oldBytes []byte, newName string, newBytes []byte, view render.View, w, h int) (*GLBDiffReport, []byte, error) {
	docA, err := gltf.Decode(oldBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("decode %s: %w", oldName, err)
	}
	docB, err := gltf.Decode(newBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("decode %s: %w", newName, err)
	}

	trisA, censusA, socksA := extractGLBGeometry(docA, len(oldBytes))
	trisB, censusB, socksB := extractGLBGeometry(docB, len(newBytes))

	rep := &GLBDiffReport{
		Schema:         "greenware.diff-glb/1",
		OldFile:        oldName,
		NewFile:        newName,
		IdenticalBytes: string(oldBytes) == string(newBytes),
		Old:            censusA,
		New:            censusB,
		DeltaTriangles: censusB.Triangles - censusA.Triangles,
		DeltaVertices:  censusB.Vertices - censusA.Vertices,
		DeltaDraws:     censusB.Draws - censusA.Draws,
		DeltaBytes:     censusB.Bytes - censusA.Bytes,
		NodesAdded:     []string{},
		NodesRemoved:   []string{},
		SocketChanges:  []SocketDelta{},
	}

	// Bounds delta.
	for k := 0; k < 3; k++ {
		d1 := math.Abs(censusB.BoundsMin[k] - censusA.BoundsMin[k])
		d2 := math.Abs(censusB.BoundsMax[k] - censusA.BoundsMax[k])
		if d1 > rep.BoundsMaxDeltaM {
			rep.BoundsMaxDeltaM = d1
		}
		if d2 > rep.BoundsMaxDeltaM {
			rep.BoundsMaxDeltaM = d2
		}
	}

	// Node name diffs.
	nodesA, nodesB := map[string]bool{}, map[string]bool{}
	for _, n := range docA.Nodes {
		if n.Name != "" {
			nodesA[n.Name] = true
		}
	}
	for _, n := range docB.Nodes {
		if n.Name != "" {
			nodesB[n.Name] = true
		}
	}
	for name := range nodesB {
		if !nodesA[name] {
			rep.NodesAdded = append(rep.NodesAdded, name)
		}
	}
	for name := range nodesA {
		if !nodesB[name] {
			rep.NodesRemoved = append(rep.NodesRemoved, name)
		}
	}
	sort.Strings(rep.NodesAdded)
	sort.Strings(rep.NodesRemoved)

	// Socket diffs.
	smapA := map[string]socket.Socket{}
	smapB := map[string]socket.Socket{}
	for _, s := range socksA {
		smapA[s.Name] = s
	}
	for _, s := range socksB {
		smapB[s.Name] = s
	}
	seenS := map[string]bool{}
	var allS []string
	for name := range smapA {
		if !seenS[name] {
			seenS[name] = true
			allS = append(allS, name)
		}
	}
	for name := range smapB {
		if !seenS[name] {
			seenS[name] = true
			allS = append(allS, name)
		}
	}
	sort.Strings(allS)
	for _, name := range allS {
		sa, okA := smapA[name]
		sb, okB := smapB[name]
		switch {
		case !okA && okB:
			rep.SocketChanges = append(rep.SocketChanges, SocketDelta{Name: name, Change: "added", NewOrigin: [3]float64(sb.Transform.T)})
		case okA && !okB:
			rep.SocketChanges = append(rep.SocketChanges, SocketDelta{Name: name, Change: "removed", OldOrigin: [3]float64(sa.Transform.T)})
		default:
			d := mesh.Sub(sb.Transform.T, sa.Transform.T)
			dist := det.Sqrt(float64(d[0]*d[0]) + float64(d[1]*d[1]) + float64(d[2]*d[2]))
			angDeg := socketOrientationDeltaDeg(sa.Transform.M, sb.Transform.M)
			if dist > 1e-6 || angDeg > 1e-3 {
				change := "moved"
				if dist <= 1e-6 {
					change = "rotated"
				}
				rep.SocketChanges = append(rep.SocketChanges, SocketDelta{
					Name: name, Change: change,
					OldOrigin: [3]float64(sa.Transform.T), NewOrigin: [3]float64(sb.Transform.T),
					DistanceM: dist, AngleDeltaDeg: angDeg,
				})
			}
		}
	}

	// Bidirectional area-weighted interior surface distance, RMS, p95, and normal deviation via BVH.
	if len(trisA) == 0 && len(trisB) == 0 {
		rep.SurfaceComparable = true
	} else if len(trisA) == 0 || len(trisB) == 0 {
		rep.SurfaceComparable = false
		rep.EmptyMismatch = true
	} else {
		rep.SurfaceComparable = true
		treeA := geom.NewBVH(trisA)
		treeB := geom.NewBVH(trisB)
		stAB := directedSurfaceStats(trisA, treeB)
		stBA := directedSurfaceStats(trisB, treeA)
		rep.MaxOldToNewM = stAB.maxD
		rep.MaxNewToOldM = stBA.maxD
		rep.HausdorffM = max(stAB.maxD, stBA.maxD)
		totW := stAB.totalW + stBA.totalW
		if totW > 1e-18 {
			rep.MeanSurfaceDistM = (stAB.sumWDist + stBA.sumWDist) / totW
			rep.SurfaceRMSM = det.Sqrt((stAB.sumWDist2 + stBA.sumWDist2) / totW)
			rep.MeanNormalDeg = (stAB.sumWAng + stBA.sumWAng) / totW
		}
		rep.MaxNormalDeg = max(stAB.maxAng, stBA.maxAng)
		combined := append(stAB.samples, stBA.samples...)
		rep.SurfaceP95M = weightedQuantile(combined, 0.95)
	}

	// Visual comparison using union bounds so both models share identical framing.
	unionMin := mesh.Vec3{
		min(censusA.BoundsMin[0], censusB.BoundsMin[0]),
		min(censusA.BoundsMin[1], censusB.BoundsMin[1]),
		min(censusA.BoundsMin[2], censusB.BoundsMin[2]),
	}
	unionMax := mesh.Vec3{
		max(censusA.BoundsMax[0], censusB.BoundsMax[0]),
		max(censusA.BoundsMax[1], censusB.BoundsMax[1]),
		max(censusA.BoundsMax[2], censusB.BoundsMax[2]),
	}
	if view == "" {
		view = render.ViewThreeQuarter
	}
	ropts := render.Options{
		Width: w, Height: h, View: view, Mode: render.ModeShaded,
		FrameMin: &unionMin, FrameMax: &unionMax,
	}
	rA, err := render.RenderDocument(docA, ropts)
	if err != nil {
		return nil, nil, err
	}
	rB, err := render.RenderDocument(docB, ropts)
	if err != nil {
		return nil, nil, err
	}
	diffRes, err := render.DiffImages(rA.Image, rB.Image, 4, true)
	if err != nil {
		return nil, nil, err
	}
	rep.VisualChangedPixels = diffRes.ChangedPixels
	rep.VisualTotalPixels = diffRes.TotalPixels
	rep.VisualChangedFraction = diffRes.ChangedFraction
	rep.DiffImageSHA256 = diffRes.SHA256
	if len(rA.ObjectIDs) == w*h && len(rB.ObjectIDs) == w*h {
		rep.SilhouetteIoU = computeCoverageIoU(rA.ObjectIDs, rB.ObjectIDs)
	} else {
		rep.SilhouetteIoU = computeSilhouetteIoU(rA.Image, rB.Image)
	}
	return rep, diffRes.PNG, nil
}

type weightedSample struct {
	dist   float64
	weight float64
}

type surfaceStats struct {
	maxD      float64
	sumWDist  float64
	sumWDist2 float64
	sumWAng   float64
	maxAng    float64
	totalW    float64
	samples   []weightedSample
}

func triNormalUnit(tr geom.Tri) (mesh.Vec3, float64) {
	cr := mesh.Cross(mesh.Sub(tr[1], tr[0]), mesh.Sub(tr[2], tr[0]))
	cl := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
	if cl < 1e-14 {
		return mesh.Vec3{0, 1, 0}, 0
	}
	return mesh.Vec3{cr[0] / cl, cr[1] / cl, cr[2] / cl}, float64(0.5 * cl)
}

// directedSurfaceStats evaluates area-weighted strictly interior surface
// distances and closest-triangle normal-angle deviation from srcTris to target.
// Using strictly interior barycentric points guarantees 0.000deg self-diff
// normal deviation even across sharp 90deg CAD creases while still catching
// folded-quad diagonal flips that share identical vertex sets.
func directedSurfaceStats(srcTris []geom.Tri, target *geom.BVH) surfaceStats {
	var st surfaceStats
	targetTris := target.Tris()
	bary4 := [4][3]float64{
		{1.0 / 3.0, 1.0 / 3.0, 1.0 / 3.0},
		{0.65, 0.175, 0.175},
		{0.175, 0.65, 0.175},
		{0.175, 0.175, 0.65},
	}
	bary4W := [4]float64{0.25, 0.25, 0.25, 0.25}
	bary1 := [1][3]float64{{1.0 / 3.0, 1.0 / 3.0, 1.0 / 3.0}}
	bary1W := [1]float64{1.0}

	// Cover EVERY triangle at least at its centroid up to 16384 triangles so
	// small changed components are never skipped by coarse index striding!
	use4 := len(srcTris) <= 2048
	step := 1
	if !use4 && len(srcTris) > 16384 {
		step = (len(srcTris) + 16383) / 16384
	}
	ptsPerTri := 1
	if use4 {
		ptsPerTri = 4
	}
	st.samples = make([]weightedSample, 0, (len(srcTris)/step+1)*ptsPerTri)

	for i := 0; i < len(srcTris); i += step {
		tr := srcTris[i]
		srcN, area := triNormalUnit(tr)
		if !(area > 1e-14) {
			continue
		}
		var bPts [][3]float64
		var bWts []float64
		if use4 {
			bPts = bary4[:]
			bWts = bary4W[:]
		} else {
			bPts = bary1[:]
			bWts = bary1W[:]
		}
		for k, b := range bPts {
			p := mesh.Vec3{
				float64(tr[0][0]*b[0]) + float64(tr[1][0]*b[1]) + float64(tr[2][0]*b[2]),
				float64(tr[0][1]*b[0]) + float64(tr[1][1]*b[1]) + float64(tr[2][1]*b[2]),
				float64(tr[0][2]*b[0]) + float64(tr[1][2]*b[1]) + float64(tr[2][2]*b[2]),
			}
			_, d, hitIdx := target.ClosestPoint(p)
			w := float64(area * bWts[k])
			if d > st.maxD {
				st.maxD = d
			}
			st.sumWDist += float64(w * d)
			st.sumWDist2 += float64(w * float64(d*d))
			st.totalW += w
			st.samples = append(st.samples, weightedSample{dist: d, weight: w})

			if hitIdx >= 0 && hitIdx < len(targetTris) {
				tgtN, _ := triNormalUnit(targetTris[hitIdx])
				dot := mesh.Dot(srcN, tgtN)
				if dot < -1 {
					dot = -1
				} else if dot >= 1.0-1e-12 {
					dot = 1
				}
				angDeg := float64(det.Acos(dot) * (180.0 / math.Pi))
				if angDeg > st.maxAng {
					st.maxAng = angDeg
				}
				st.sumWAng += float64(w * angDeg)
			}
		}
	}
	return st
}

func weightedQuantile(samples []weightedSample, q float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	cp := make([]weightedSample, len(samples))
	copy(cp, samples)
	sort.Slice(cp, func(i, j int) bool { return cp[i].dist < cp[j].dist })
	var tot float64
	for _, s := range cp {
		tot += s.weight
	}
	if tot <= 0 {
		return cp[len(cp)-1].dist
	}
	target := float64(tot * q)
	var acc float64
	for _, s := range cp {
		acc += s.weight
		if acc >= target {
			return s.dist
		}
	}
	return cp[len(cp)-1].dist
}

func socketOrientationDeltaDeg(a, b mesh.Mat3) float64 {
	// Compare maximum rotation angle across the three normalized orthonormal basis columns.
	maxRad := 0.0
	for col := 0; col < 3; col++ {
		va := mesh.Normalize(mesh.Vec3{a[0][col], a[1][col], a[2][col]})
		vb := mesh.Normalize(mesh.Vec3{b[0][col], b[1][col], b[2][col]})
		dot := mesh.Dot(va, vb)
		if dot < -1 {
			dot = -1
		} else if dot > 1 {
			dot = 1
		}
		rad := det.Acos(dot)
		if rad > maxRad {
			maxRad = rad
		}
	}
	return float64(maxRad * (180.0 / math.Pi))
}

// computeCoverageIoU computes exact geometric foreground silhouette IoU from
// per-pixel ObjectID buffers (id >= 0 is geometry, id < 0 is backdrop), never
// confusing shaded background gradients with foreground pixels.
func computeCoverageIoU(idsA, idsB []int32) float64 {
	if len(idsA) != len(idsB) || len(idsA) == 0 {
		return 0
	}
	inter, union := 0, 0
	for i := range idsA {
		fa := idsA[i] >= 0
		fb := idsB[i] >= 0
		if fa && fb {
			inter++
		}
		if fa || fb {
			union++
		}
	}
	if union == 0 {
		return 1.0
	}
	return float64(inter) / float64(union)
}

// computeSilhouetteIoU computes intersection-over-union of foreground silhouette
// masks from two identically framed RGBA8 renders (treating pixel (0,0) as the
// background color, or alpha > 0 when transparent).
func computeSilhouetteIoU(imgA, imgB *kimg.RGBA8) float64 {
	if imgA == nil || imgB == nil || imgA.W != imgB.W || imgA.H != imgB.H || imgA.W <= 0 || imgA.H <= 0 {
		return 0
	}
	if len(imgA.Pix) < 4*imgA.W*imgA.H || len(imgB.Pix) < 4*imgB.W*imgB.H {
		return 0
	}
	bgA := [4]uint8{imgA.Pix[0], imgA.Pix[1], imgA.Pix[2], imgA.Pix[3]}
	bgB := [4]uint8{imgB.Pix[0], imgB.Pix[1], imgB.Pix[2], imgB.Pix[3]}
	isFg := func(pix []byte, off int, bg [4]uint8) bool {
		if bg[3] == 0 {
			return pix[off+3] > 0
		}
		dr := int(pix[off]) - int(bg[0])
		dg := int(pix[off+1]) - int(bg[1])
		db := int(pix[off+2]) - int(bg[2])
		if dr < 0 {
			dr = -dr
		}
		if dg < 0 {
			dg = -dg
		}
		if db < 0 {
			db = -db
		}
		return dr+dg+db > 6
	}
	inter, union := 0, 0
	n := imgA.W * imgA.H
	for i := 0; i < n; i++ {
		off := i * 4
		fa := isFg(imgA.Pix, off, bgA)
		fb := isFg(imgB.Pix, off, bgB)
		if fa && fb {
			inter++
		}
		if fa || fb {
			union++
		}
	}
	if union == 0 {
		return 1.0
	}
	return float64(inter) / float64(union)
}

func extractGLBGeometry(doc *gltf.Document, byteLen int) ([]geom.Tri, GLBCensus, socket.Set) {
	socks, _ := socket.FromDocument(doc)
	c := GLBCensus{
		Bytes:      byteLen,
		Nodes:      len(doc.Nodes),
		Meshes:     len(doc.Meshes),
		Materials:  len(doc.Materials),
		Animations: len(doc.Animations),
		Sockets:    len(socks),
	}
	for _, sk := range doc.Skins {
		c.Joints += len(sk.Joints)
	}
	for _, m := range doc.Meshes {
		if len(m.Primitives) > 0 {
			c.Morphs += len(m.Primitives[0].Targets)
		}
	}

	sc, err := build.ExtractGLBScene(doc, build.SceneExtractOptions{})
	if err != nil || sc == nil {
		return nil, c, socks
	}
	km := sc.Mesh
	tris := make([]geom.Tri, 0, len(km.Tris))
	for _, t := range km.Tris {
		tris = append(tris, geom.Tri{
			km.Positions[km.Corners[t[0]].Pos],
			km.Positions[km.Corners[t[1]].Pos],
			km.Positions[km.Corners[t[2]].Pos],
		})
	}
	c.Draws = sc.Draws
	c.Vertices = sc.Vertices
	c.Triangles = len(tris)
	if sc.HasBounds {
		c.BoundsMin = [3]float64(sc.BoundsMin)
		c.BoundsMax = [3]float64(sc.BoundsMax)
	}
	return tris, c, socks
}
