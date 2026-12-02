package tools

import (
	"fmt"
	"io"
	"math"
	"os"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/geom"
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
	Name       string     `json:"name"`
	Change     string     `json:"change"` // "added", "removed", "moved"
	OldOrigin  [3]float64 `json:"old_origin,omitempty"`
	NewOrigin  [3]float64 `json:"new_origin,omitempty"`
	DistanceM  float64    `json:"distance_m,omitempty"`
}

// GLBDiffReport is the deterministic geometric and visual diff of two GLBs.
type GLBDiffReport struct {
	Schema                string        `json:"schema"`
	OldFile               string        `json:"old_file"`
	NewFile               string        `json:"new_file"`
	IdenticalBytes        bool          `json:"identical_bytes"`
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
			if dist > 1e-6 {
				rep.SocketChanges = append(rep.SocketChanges, SocketDelta{
					Name: name, Change: "moved",
					OldOrigin: [3]float64(sa.Transform.T), NewOrigin: [3]float64(sb.Transform.T),
					DistanceM: dist,
				})
			}
		}
	}

	// Bidirectional Hausdorff & mean surface distance via BVH.
	if len(trisA) > 0 && len(trisB) > 0 {
		treeA := geom.NewBVH(trisA)
		treeB := geom.NewBVH(trisB)
		maxAB, sumAB, cntAB := directedSurfaceDistance(trisA, treeB)
		maxBA, sumBA, cntBA := directedSurfaceDistance(trisB, treeA)
		rep.MaxOldToNewM = maxAB
		rep.MaxNewToOldM = maxBA
		rep.HausdorffM = max(maxAB, maxBA)
		if cntAB+cntBA > 0 {
			rep.MeanSurfaceDistM = (sumAB + sumBA) / float64(cntAB+cntBA)
		}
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
	return rep, diffRes.PNG, nil
}

// directedSurfaceDistance computes max and sum of point-to-surface distances
// from deterministic vertices of srcTris to target.
func directedSurfaceDistance(srcTris []geom.Tri, target *geom.BVH) (maxD, sumD float64, count int) {
	// Cap total queried points deterministically at 4096 via strided sampling so
	// huge meshes remain interactive while small meshes check every single vertex.
	step := 1
	if len(srcTris)*3 > 4096 {
		step = (len(srcTris)*3 + 4095) / 4096
	}
	for i := 0; i < len(srcTris); i += step {
		tr := srcTris[i]
		for k := 0; k < 3; k++ {
			d := target.PointDistance(tr[k])
			if d > maxD {
				maxD = d
			}
			sumD += d
			count++
		}
	}
	return maxD, sumD, count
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

	// Compute world transforms for all nodes.
	nNodes := len(doc.Nodes)
	parent := make([]int, nNodes)
	for i := range parent {
		parent[i] = -1
	}
	for i, nd := range doc.Nodes {
		for _, ch := range nd.Children {
			if ch >= 0 && ch < nNodes && parent[ch] < 0 && ch != i {
				parent[ch] = i
			}
		}
	}
	world := make([]mesh.Affine, nNodes)
	done := make([]bool, nNodes)
	var getW func(i, d int) mesh.Affine
	getW = func(i, d int) mesh.Affine {
		if done[i] {
			return world[i]
		}
		loc := nodeAffine(&doc.Nodes[i])
		w := loc
		if p := parent[i]; p >= 0 && d < nNodes {
			w = loc.Then(getW(p, d+1))
		}
		world[i] = w
		done[i] = true
		return w
	}
	for i := 0; i < nNodes; i++ {
		getW(i, 0)
	}

	var tris []geom.Tri
	hasB := false
	var lo, hi mesh.Vec3
	for i, nd := range doc.Nodes {
		if nd.Mesh == nil || *nd.Mesh < 0 || *nd.Mesh >= len(doc.Meshes) {
			continue
		}
		w := world[i]
		m := doc.Meshes[*nd.Mesh]
		for _, pr := range m.Primitives {
			c.Draws++
			nv := len(pr.Positions) / 3
			c.Vertices += nv
			pos := make([]mesh.Vec3, nv)
			for v := 0; v < nv; v++ {
				raw := mesh.Vec3{float64(pr.Positions[3*v]), float64(pr.Positions[3*v+1]), float64(pr.Positions[3*v+2])}
				p := mesh.Add(w.M.MulVec(raw), w.T)
				pos[v] = p
				if !hasB {
					lo, hi, hasB = p, p, true
				} else {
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
			if len(pr.Indices) > 0 {
				for k := 0; k+2 < len(pr.Indices); k += 3 {
					ia, ib, ic := int(pr.Indices[k]), int(pr.Indices[k+1]), int(pr.Indices[k+2])
					if ia < nv && ib < nv && ic < nv {
						tris = append(tris, geom.Tri{pos[ia], pos[ib], pos[ic]})
					}
				}
			} else {
				for k := 0; k+2 < nv; k += 3 {
					tris = append(tris, geom.Tri{pos[k], pos[k+1], pos[k+2]})
				}
			}
		}
	}
	c.Triangles = len(tris)
	c.BoundsMin = [3]float64(lo)
	c.BoundsMax = [3]float64(hi)
	return tris, c, socks
}

func nodeAffine(n *gltf.Node) mesh.Affine {
	f := mesh.IdentityAffine
	if n.Scale != nil {
		f = mesh.ScaleAffine(mesh.Vec3{float64(n.Scale[0]), float64(n.Scale[1]), float64(n.Scale[2])})
	}
	if n.Rotation != nil {
		x, y, z, w := float64(n.Rotation[0]), float64(n.Rotation[1]), float64(n.Rotation[2]), float64(n.Rotation[3])
		l := det.Sqrt(float64(x*x) + float64(y*y) + float64(z*z) + float64(w*w))
		if l > 0 {
			x, y, z, w = x/l, y/l, z/l, w/l
		}
		xx, yy, zz := float64(x*x), float64(y*y), float64(z*z)
		xy, xz, yz := float64(x*y), float64(x*z), float64(y*z)
		wx, wy, wz := float64(w*x), float64(w*y), float64(w*z)
		r := mesh.Mat3{
			{1 - float64(2*(yy+zz)), float64(2 * (xy - wz)), float64(2 * (xz + wy))},
			{float64(2 * (xy + wz)), 1 - float64(2*(xx+zz)), float64(2 * (yz - wx))},
			{float64(2 * (xz - wy)), float64(2 * (yz + wx)), 1 - float64(2*(xx+yy))},
		}
		f.M = r.Mul(f.M)
	}
	if n.Translation != nil {
		f.T = mesh.Vec3{float64(n.Translation[0]), float64(n.Translation[1]), float64(n.Translation[2])}
	}
	return f
}
