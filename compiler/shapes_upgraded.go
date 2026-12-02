package compiler

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"strings"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/resolve"
)

func (e *elab) cone(n *resolve.Node) (*mesh.Mesh, error) {
	ax, ok := axisOf(unitsField(n, "axis"))
	if !ok {
		return nil, errors.New("a cone along a negative axis is not supported yet")
	}
	p := build.ConeParams{
		Centre:    vec3(n, "at"),
		Axis:      buildAxis(ax),
		Radius:    num(n, "radius"),
		TopRadius: num(n, "top_radius"),
		Height:    num(n, "height"),
		Segments:  int(num(n, "segments")),
		Caps:      flag(n, "caps"),
	}
	p = build.RetessellateCone(p, e.maxErr)
	e.noteChord(max(p.Radius, p.TopRadius), twoPi, p.Segments)
	return build.Cone(p)
}

func (e *elab) capsule(n *resolve.Node) (*mesh.Mesh, error) {
	ax, ok := axisOf(unitsField(n, "axis"))
	if !ok {
		return nil, errors.New("a capsule along a negative axis is not supported yet")
	}
	p := build.CapsuleParams{
		Centre:   vec3(n, "at"),
		Axis:     buildAxis(ax),
		Radius:   num(n, "radius"),
		Height:   num(n, "height"),
		Segments: int(num(n, "segments")),
		Rings:    int(num(n, "rings")),
	}
	p = build.RetessellateCapsule(p, e.maxErr)
	e.noteChord(p.Radius, twoPi, p.Segments)
	e.noteChord(p.Radius, math.Pi/2, p.Rings)
	return build.Capsule(p)
}

func (e *elab) torus(n *resolve.Node) (*mesh.Mesh, error) {
	ax, ok := axisOf(unitsField(n, "axis"))
	if !ok {
		return nil, errors.New("a torus along a negative axis is not supported yet")
	}
	var arcStart, arc float64
	if a, ok := n.Get("arc"); ok && len(a.Elems) == 2 {
		arcStart = a.Elems[0].Num
		arc = a.Elems[1].Num - a.Elems[0].Num
	}
	p := build.TorusParams{
		Centre:        vec3(n, "at"),
		Axis:          buildAxis(ax),
		MajorRadius:   num(n, "major_radius"),
		MinorRadius:   num(n, "minor_radius"),
		MajorSegments: int(num(n, "major_segments")),
		MinorSegments: int(num(n, "minor_segments")),
		ArcStart:      arcStart,
		Arc:           arc,
	}
	p = build.RetessellateTorus(p, e.maxErr)
	e.noteChord(p.MajorRadius+p.MinorRadius, twoPi, p.MajorSegments)
	e.noteChord(p.MinorRadius, twoPi, p.MinorSegments)
	return build.Torus(p)
}

func (e *elab) extrude(n *resolve.Node) (*mesh.Mesh, error) {
	ax, ok := axisOf(unitsField(n, "axis"))
	if !ok {
		return nil, errors.New("an extrude along a negative axis is not supported yet")
	}
	prof := make([][2]float64, 0, len(n.Rows))
	for _, r := range n.Rows {
		if len(r.Values) < 2 {
			return nil, errors.New("extrude point row needs (x, z)")
		}
		prof = append(prof, [2]float64{r.Values[0].Num, r.Values[1].Num})
	}
	p := build.ExtrudeParams{
		Centre:   vec3(n, "at"),
		Axis:     buildAxis(ax),
		Profile:  prof,
		Depth:    num(n, "depth"),
		Segments: int(num(n, "segments")),
		Twist:    num(n, "twist"),
		EndScale: num(n, "end_scale"),
		Bevel:    num(n, "bevel"),
		Caps:     flag(n, "caps"),
	}
	return build.Extrude(p)
}

func (e *elab) nurbsSurface(n *resolve.Node) (*mesh.Mesh, error) {
	pu := int(num(n, "points_u"))
	pv := int(num(n, "points_v"))
	pts := make([]build.NURBSPoint, 0, len(n.Rows))
	for _, r := range n.Rows {
		if len(r.Values) < 4 {
			return nil, errors.New("nurbs_surface point row needs (x, y, z, weight)")
		}
		pts = append(pts, build.NURBSPoint{
			Pos:    mesh.Vec3{r.Values[0].Num, r.Values[1].Num, r.Values[2].Num},
			Weight: r.Values[3].Num,
		})
	}
	segU := int(num(n, "seg_u"))
	segV := int(num(n, "seg_v"))
	if e.maxErr > 0 && len(pts) > 0 {
		// Scale segment count from actual geometric max_error relative to
		// control-net diagonal rather than halving blindly on any max_error > 0.
		lo, hi := pts[0].Pos, pts[0].Pos
		for _, pt := range pts[1:] {
			for a := 0; a < 3; a++ {
				if pt.Pos[a] < lo[a] {
					lo[a] = pt.Pos[a]
				}
				if pt.Pos[a] > hi[a] {
					hi[a] = pt.Pos[a]
				}
			}
		}
		d := mesh.Sub(hi, lo)
		diag := mesh.Len(d)
		if diag > 0 {
			// For a smooth patch of span diag, chord error ~ diag / (8 * seg^2).
			needed := int(math.Ceil(det.Sqrt(diag / float64(8.0*e.maxErr))))
			if needed < 4 {
				needed = 4
			}
			if segU > needed {
				segU = needed
			}
			if segV > needed {
				segV = needed
			}
		}
	}
	var cancelFn func() bool
	if e.ctx != nil {
		cancelFn = func() bool { return e.ctx.Err() != nil }
	}
	return build.NURBSSurface(build.NURBSSurfaceParams{
		Centre:    vec3(n, "at"),
		DegreeU:   int(num(n, "degree_u")),
		DegreeV:   int(num(n, "degree_v")),
		PointsU:   pu,
		PointsV:   pv,
		Points:    pts,
		SegU:      segU,
		SegV:      segV,
		Thickness: num(n, "thickness"),
		Cancel:    cancelFn,
	})
}

func (e *elab) meshImport(n *resolve.Node) (*mesh.Mesh, error) {
	rel := label(n, "file")
	wantHash := strings.ToLower(strings.TrimSpace(label(n, "sha256")))
	if rel == "" {
		return nil, errors.New("mesh import requires `file`")
	}
	var data []byte
	var err error
	if e.file != nil && e.file.Project != nil && e.file.Project.FS != nil {
		cleaned := path.Clean(path.Join(e.file.Project.Dir, rel))
		if strings.HasPrefix(cleaned, "..") || strings.HasPrefix(cleaned, "/") {
			return nil, fmt.Errorf("mesh %q escapes project root", rel)
		}
		data, err = fs.ReadFile(e.file.Project.FS, cleaned)
	} else {
		data, err = os.ReadFile(rel)
	}
	if err != nil {
		return nil, fmt.Errorf("mesh %q: %w", rel, err)
	}
	sum := sha256.Sum256(data)
	gotHash := hex.EncodeToString(sum[:])
	if wantHash == "" || gotHash != wantHash {
		e.report(diag.CodeLock, e.spanOf(n.Name),
			"mesh %q sha256 mismatch: pinned %q, file has %s", rel, wantHash, gotHash)
		return nil, fmt.Errorf("mesh %q failed sha256 lock verification", rel)
	}
	return build.ImportGLB(data, build.ImportGLBOptions{
		Centre:          vec3(n, "at"),
		Scale:           num(n, "scale"),
		NormalizeHeight: num(n, "normalize_height"),
		CenterOrigin:    flag(n, "center"),
	})
}

func (e *elab) booleanShape(n *resolve.Node, c wctx) (*mesh.Mesh, error) {
	var op build.BooleanOp
	switch label(n, "op") {
	case "union":
		op = build.BoolUnion
	case "subtract":
		op = build.BoolSubtract
	case "intersect":
		op = build.BoolIntersect
	default:
		return nil, fmt.Errorf("unknown boolean op %q", label(n, "op"))
	}
	res := int(num(n, "resolution"))

	// Collect each operand child into its own merged mesh in local space.
	var operands []*mesh.Mesh
	for _, ch := range n.Children {
		if ch.Kind == "subdivide" {
			continue
		}
		var pieces []piece
		subCtx := wctx{
			collect: &pieces,
			a:       mesh.IdentityAffine,
			mat:     c.mat,
			cell:    c.cell,
			depth:   c.depth + 1,
		}
		e.walk(ch, subCtx)
		if len(pieces) == 0 {
			continue
		}
		var combined *mesh.Mesh
		if len(pieces) == 1 {
			combined = pieces[0].m
		} else {
			ms := make([]*mesh.Mesh, len(pieces))
			for i, p := range pieces {
				ms[i] = p.m
			}
			combined = mesh.Merge(ms...)
		}
		operands = append(operands, combined)
	}
	if len(operands) < 2 {
		return nil, fmt.Errorf("boolean requires at least 2 child shapes, got %d", len(operands))
	}
	var acc *mesh.Mesh
	var err error
	var cancelFn func() bool
	if e.ctx != nil {
		cancelFn = func() bool { return e.ctx.Err() != nil }
	}
	if res > 0 {
		// Compose all volumetric operands in a single SDF extraction pass.
		acc, err = build.BooleanVolumetricMultiCancel(op, operands, res, cancelFn)
		if err != nil {
			return nil, err
		}
	} else {
		acc = operands[0]
		for i := 1; i < len(operands); i++ {
			next, err := build.Boolean(op, acc, operands[i], build.BooleanOptions{Resolution: 0})
			if err != nil {
				return nil, err
			}
			acc = next
		}
	}
	if at := vec3(n, "at"); at != (mesh.Vec3{}) {
		acc = acc.Translate(at)
	}
	return acc, nil
}

func (e *elab) sdfShape(n *resolve.Node) (*mesh.Mesh, error) {
	root, err := e.buildSDFNode(n)
	if err != nil {
		return nil, err
	}
	res := int(num(n, "resolution"))
	if res == 0 {
		res = 32
	}
	if e.maxErr > 0 {
		if lo, hi, ok := root.EstimateBounds(); ok {
			sp := mesh.Sub(hi, lo)
			maxSpan := max(sp[0], max(sp[1], sp[2]))
			if maxSpan > 0 {
				// QEF/Dual Contouring error is bounded by ~h/2 = maxSpan/(2*res).
				needed := int(math.Ceil(maxSpan / (2.0 * e.maxErr)))
				if needed < 10 {
					needed = 10
				}
				if res > needed {
					res = needed
				}
			}
		}
	}
	var cancelFn func() bool
	if e.ctx != nil {
		cancelFn = func() bool { return e.ctx.Err() != nil }
	}
	// Root `at` is already encoded in root.Centre via buildSDFNode.
	return build.BuildSDF(build.SDFParams{
		Root:       root,
		Resolution: res,
		Cancel:     cancelFn,
	})
}

func (e *elab) buildSDFNode(n *resolve.Node) (build.SDFNode, error) {
	switch n.Kind {
	case "sdf":
		var kind build.SDFKind
		switch label(n, "op") {
		case "", "union":
			kind = build.SDFUnion
		case "subtract":
			kind = build.SDFSubtract
		case "intersect":
			kind = build.SDFIntersect
		case "smooth_union":
			kind = build.SDFSmoothUnion
		case "smooth_subtract":
			kind = build.SDFSmoothSubtract
		case "smooth_intersect":
			kind = build.SDFSmoothIntersect
		case "shell":
			kind = build.SDFShell
		case "round":
			kind = build.SDFRound
		default:
			return build.SDFNode{}, fmt.Errorf("unknown sdf op %q", label(n, "op"))
		}
		node := build.SDFNode{
			Kind:      kind,
			Centre:    vec3(n, "at"),
			Smooth:    num(n, "smooth"),
			Thickness: num(n, "thickness"),
			Round:     num(n, "round"),
		}
		for _, ch := range n.Children {
			if ch.Kind == "subdivide" {
				continue
			}
			cn, err := e.buildSDFNode(ch)
			if err != nil {
				return build.SDFNode{}, err
			}
			node.Children = append(node.Children, cn)
		}
		if len(node.Children) == 0 {
			return build.SDFNode{}, errors.New("sdf block requires at least one child shape or nested sdf")
		}
		if (kind == build.SDFShell || kind == build.SDFRound) && len(node.Children) != 1 {
			return build.SDFNode{}, fmt.Errorf("sdf %q requires exactly 1 child, got %d", label(n, "op"), len(node.Children))
		}
		return node, nil

	case "box":
		var r float64
		if b := child(n, "bevel"); b != nil {
			r = num(b, "width")
		}
		return build.SDFNode{Kind: build.SDFBox, Centre: vec3(n, "at"), Size: vec3(n, "size"), Round: r}, nil

	case "sphere":
		return build.SDFNode{Kind: build.SDFSphere, Centre: vec3(n, "at"), Radius: num(n, "radius")}, nil

	case "cylinder":
		ax, _ := axisOf(unitsField(n, "axis"))
		return build.SDFNode{
			Kind: build.SDFCylinder, Centre: vec3(n, "at"), Axis: buildAxis(ax),
			Radius: num(n, "radius"), Height: num(n, "height"),
		}, nil

	case "capsule":
		ax, _ := axisOf(unitsField(n, "axis"))
		return build.SDFNode{
			Kind: build.SDFCapsule, Centre: vec3(n, "at"), Axis: buildAxis(ax),
			Radius: num(n, "radius"), Height: num(n, "height"),
		}, nil

	case "torus":
		ax, _ := axisOf(unitsField(n, "axis"))
		return build.SDFNode{
			Kind: build.SDFTorus, Centre: vec3(n, "at"), Axis: buildAxis(ax),
			MajorRadius: num(n, "major_radius"), MinorRadius: num(n, "minor_radius"),
		}, nil

	case "cone":
		ax, _ := axisOf(unitsField(n, "axis"))
		return build.SDFNode{
			Kind: build.SDFCone, Centre: vec3(n, "at"), Axis: buildAxis(ax),
			Radius: num(n, "radius"), TopRadius: num(n, "top_radius"), Height: num(n, "height"),
		}, nil

	case "ellipsoid":
		return build.SDFNode{
			Kind: build.SDFEllipsoid, Centre: mesh.Add(vec3(n, "centre"), vec3(n, "at")),
			Size: vec3(n, "radii"),
		}, nil

	default:
		return build.SDFNode{}, fmt.Errorf("shape %q cannot be used directly inside an sdf block", n.Kind)
	}
}
