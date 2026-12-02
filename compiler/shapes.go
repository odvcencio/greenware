package compiler

import (
	"errors"
	"math"

	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/resolve"
	"m31labs.dev/greenware/units"
)

const twoPi = 2 * math.Pi

// radial repeats m around an axis; a kernel error becomes a diagnostic.
func radial(m *mesh.Mesh, count int, axis rune, centre mesh.Vec3, radius float64, e *elab, n *resolve.Node) *mesh.Mesh {
	out, err := build.RadialArray(m, count, buildAxis(axis), centre, radius)
	if err != nil {
		e.fail(n.Name, err)
		return nil
	}
	return out
}

func buildAxis(a rune) build.Axis {
	switch a {
	case 'x':
		return build.AxisX
	case 'z':
		return build.AxisZ
	}
	return build.AxisY
}

// shape builds one shape at the current level and hands it to the walk.
func (e *elab) shape(n *resolve.Node, c wctx) {
	if e.ctx != nil && e.ctx.Err() != nil {
		e.report(diag.CodeUnsupported, e.spanOfShape(n), "build cancelled: %v", e.ctx.Err())
		return
	}
	name := effName(n, c.refl)
	if c.dropped || (name != "" && e.drop[name]) || (n.Name != "" && e.drop[n.Name]) {
		return
	}
	if !e.noFrameFields(n, "a shape "+n.Kind) {
		return
	}
	mat := c.mat
	if f, ok := n.Get("material"); ok && f.Valid() {
		mat = f.Str
	}
	if !e.uvOK(n) {
		return
	}
	var m *mesh.Mesh
	var ok bool
	var err error
	// A shape the level keeps is tessellated as at level 0.
	if saved := e.maxErr; saved > 0 && e.kept(n, name, c) {
		e.maxErr = 0
		defer func() { e.maxErr = saved }()
	}

	var cacheKey string
	canCache := false
	if e.cache != nil {
		cacheKey, canCache = shapeCacheKey(n, e.maxErr, e.lengthScale(), e.drop, e.keep)
	}
	if canCache {
		if cachedM, cachedErr, hit := e.cache.get(cacheKey); hit {
			m = cachedM
			if cachedErr > e.lodErr {
				e.lodErr = cachedErr
			}
			goto cachedDone
		}
	}
	{
		prevLodErr := e.lodErr
		e.lodErr = 0
		switch n.Kind {
		case "cylinder":
			m, err = e.cylinder(n)
		case "cone":
			m, err = e.cone(n)
		case "sphere":
			m, err = e.sphere(n)
		case "capsule":
			m, err = e.capsule(n)
		case "torus":
			m, err = e.torus(n)
		case "extrude":
			m, err = e.extrude(n)
		case "nurbs_surface":
			m, err = e.nurbsSurface(n)
		case "mesh":
			m, err = e.meshImport(n)
		case "boolean":
			m, err = e.booleanShape(n, c)
		case "sdf":
			m, err = e.sdfShape(n)
		case "sweep":
			m, err = e.sweep(n)
		case "lathe":
			m, err = e.lathe(n)
		case "loft":
			m, err = e.loft(n)
		case "ellipsoid":
			m, err = e.ellipsoid(n)
		case "tube":
			m, err = e.tube(n)
		case "box":
			m, err = e.box(n)
		default:
			e.lodErr = prevLodErr
			e.report(diag.CodeUnsupported, e.spanOfShape(n), "the shape `%s` is not supported yet by the compiler", n.Kind)
			return
		}
		shapeLodErr := e.lodErr
		if prevLodErr > e.lodErr {
			e.lodErr = prevLodErr
		}
		if err != nil {
			e.fail(n.Name, err)
			return
		}
		if sub := child(n, "subdivide"); sub != nil {
			m, err = build.Subdivide(m, build.SubdivideOptions{
				Levels:      int(num(sub, "levels")),
				CreaseAngle: num(sub, "crease"),
			})
			if err != nil {
				e.fail(n.Name, err)
				return
			}
		}
		if canCache && m != nil && !e.failed() {
			e.cache.put(cacheKey, m, shapeLodErr)
		}
	}
cachedDone:
	if rest, has := n.Get("rest_on"); has && rest.Valid() {
		if lo, _, okB := m.Bounds(); okB {
			m = m.Translate(mesh.Vec3{0, rest.Num - lo[1], 0})
		}
	}
	if label(n, "normals") == "faces" {
		faceNormals(m)
	}
	cell := c.cell
	if f, ok := n.Get("cell"); ok && f.Valid() {
		cell = f.Str
	}
	if c.refl {
		if f, ok := n.Get("mirror_cell"); ok && f.Valid() {
			cell = f.Str
		}
		if c.uvTurn {
			m = turnU(n, m)
		}
	}
	if m, ok = e.finishUV(n, m, mat, cell); !ok {
		return
	}
	if e.rigged() {
		c.meta = e.shapeMeta(n, c, name)
		c.meta.faces = label(n, "normals") == "faces"
	}
	c.shape = name
	if name == "" {
		c.shape = n.Kind
	}
	e.emit(c, mat, m)
}

// kept reports whether the level's `keep` list names the shape or a part that
// holds it.
func (e *elab) kept(n *resolve.Node, name string, c wctx) bool {
	if len(e.keep) == 0 {
		return false
	}
	if e.keep[name] || (n.Name != "" && e.keep[n.Name]) {
		return true
	}
	for _, h := range c.chain {
		if e.keep[h] {
			return true
		}
	}
	return false
}

func (e *elab) spanOfShape(n *resolve.Node) diag.Span { return e.spanOf(n.Name) }

// uvOK accepts the projections the kernel builds: its own chart ("auto"),
// and the explicit planar, box, cylindrical and spherical projections of
// language reference 4.5. A cylindrical projection on a lathe is the chart the
// lathe writes.
func (e *elab) uvOK(n *resolve.Node) bool {
	v := label(n, "uv")
	if v == "" || v == "auto" {
		return true
	}
	if _, ok := mesh.ProjectionOf(v); ok {
		return true
	}
	e.unsupported(n.Name, "`uv = %s` on a %s is not supported yet", v, n.Kind)
	return false
}

// uvEps is the slack in the test that a chart lies inside the unit square.
const uvEps = 1e-9

// finishUV applies the shape's explicit projection and then its atlas cell.
// A projection replaces the builder's chart; a cell maps the unit square of
// the chart into the cell's inset rectangle (language reference 4.5, 4.8) and
// refuses a chart that leaves the unit square rather than add triangles.
func (e *elab) finishUV(n *resolve.Node, m *mesh.Mesh, mat, cell string) (*mesh.Mesh, bool) {
	if v := label(n, "uv"); v != "" && v != "auto" && !(n.Kind == "lathe" && v == "cylindrical") {
		proj, _ := mesh.ProjectionOf(v)
		opt := mesh.ProjectOptions{Axis: 1}
		if ax, has := n.Get("axis"); has && ax.Valid() {
			a, ok := axisOf(ax)
			if !ok {
				e.unsupported(n.Name, "`uv = %s` about a negative axis is not supported yet", v)
				return nil, false
			}
			opt.Axis = map[rune]int{'x': 0, 'y': 1, 'z': 2}[a]
		}
		switch n.Kind {
		case "sphere":
			opt.Centre, opt.HasCentre = vec3(n, "at"), true
		case "ellipsoid":
			opt.Centre, opt.HasCentre = mesh.Add(vec3(n, "centre"), vec3(n, "at")), true
		}
		out, err := m.ProjectUV(proj, opt)
		if err != nil {
			e.fail(n.Name, err)
			return nil, false
		}
		m = out
	}
	if cell == "" {
		return m, true
	}
	a := e.primaryAtlas(mat)
	if a == nil {
		e.unsupported(n.Name, "`cell = %s` needs an atlas in the material `%s`", cell, mat)
		return nil, false
	}
	idx, ok := a.CellIndex(cell)
	if !ok {
		e.unsupported(n.Name, "the atlas `%s` has no cell `%s`", a.Name, cell)
		return nil, false
	}
	out := m.Clone()
	for i, c := range out.Corners {
		u, v := c.UV[0], c.UV[1]
		if !(u >= -uvEps && u <= 1+uvEps && v >= -uvEps && v <= 1+uvEps) {
			u0, v0, u1, v1 := a.Layout.Rect(idx)
			e.report(diag.CodeUVCell, e.spanOf(n.Name), "the chart of `%s` has the coordinate (%.6g, %.6g), outside the unit square, so it cannot lie in the inset rectangle [%.6g, %.6g] x [%.6g, %.6g] of cell `%s`: use an aligned chart or another projection", nameOr(n), u, v, u0, u1, v0, v1, cell)
			return nil, false
		}
		u, v = min(max(u, 0), 1), min(max(v, 0), 1)
		U, V := a.Layout.MapUV(idx, u, v)
		out.Corners[i].UV = mesh.Vec2{U, V}
	}
	return out, true
}

func nameOr(n *resolve.Node) string {
	if n.Name != "" {
		return n.Name
	}
	return n.Kind
}

func child(n *resolve.Node, kind string) *resolve.Node {
	for _, c := range n.Children {
		if c.Kind == kind {
			return c
		}
	}
	return nil
}

func (e *elab) cylinder(n *resolve.Node) (*mesh.Mesh, error) {
	ax, ok := axisOf(unitsField(n, "axis"))
	if !ok {
		return nil, errors.New("a cylinder along a negative axis is not supported yet")
	}
	p := build.CylinderParams{
		Centre: vec3(n, "at"), Axis: buildAxis(ax),
		Radius: num(n, "radius"), Height: num(n, "height"),
		Segments: int(num(n, "segments")), Caps: flag(n, "caps"),
	}
	if b := child(n, "bevel"); b != nil {
		bv := &build.Bevel{Width: num(b, "width"), Segments: int(num(b, "segments"))}
		switch label(b, "edges") {
		case "top":
			bv.Edges = build.BevelTop
		case "bottom":
			bv.Edges = build.BevelBottom
		default: // "caps" and "all"
			bv.Edges = build.BevelCaps
		}
		p.Bevel = bv
	}
	p = build.RetessellateCylinder(p, e.maxErr)
	e.noteChord(p.Radius, twoPi, p.Segments)
	return build.Cylinder(p)
}

func (e *elab) sphere(n *resolve.Node) (*mesh.Mesh, error) {
	p := build.SphereParams{
		Centre: vec3(n, "at"), Radius: num(n, "radius"),
		Segments: int(num(n, "segments")), Rings: int(num(n, "rings")),
	}
	p = build.RetessellateSphere(p, e.maxErr)
	e.noteChord(p.Radius, twoPi, p.Segments)
	e.noteChord(p.Radius, math.Pi, p.Rings)
	return build.Sphere(p)
}

func (e *elab) sweep(n *resolve.Node) (*mesh.Mesh, error) {
	if !isTuple1(n, "end_scale", 1) || num(n, "twist") != 0 {
		return nil, errors.New("`twist` and `end_scale` on a sweep are not supported yet")
	}
	prof, _ := n.Get("profile")
	if prof.Kind != units.KProfile || prof.Str != "circle" || len(prof.Elems) != 2 {
		return nil, errors.New("a sweep needs a circle profile")
	}
	path := child(n, "path")
	if path == nil {
		return nil, errors.New("a sweep needs a path")
	}
	at := vec3(n, "at")
	var pts []mesh.Vec3
	for _, r := range path.Rows {
		if len(r.Values) != 3 {
			return nil, errors.New("a path point needs three coordinates")
		}
		pt := mesh.Vec3{r.Values[0].Num, r.Values[1].Num, r.Values[2].Num}
		pts = append(pts, mesh.Add(pt, at))
	}
	caps := build.CapsOff
	switch label(n, "caps") {
	case "both":
		caps = build.CapsBoth
	case "start":
		caps = build.CapsStart
	case "end":
		caps = build.CapsEnd
	}
	frame := build.FrameMinimal
	if label(n, "frame") == "tube" {
		frame = build.FrameTube
	}
	p := build.SweepParams{
		Radius: prof.Elems[0].Num, Segments: int(prof.Elems[1].Num),
		Path: pts, Caps: caps, Frame: frame,
	}
	p = build.RetessellateSweep(p, e.maxErr)
	e.noteChord(p.Radius, twoPi, p.Segments)
	return build.Sweep(p)
}

func isTuple1(n *resolve.Node, name string, want float64) bool {
	v, ok := n.Get(name)
	return !ok || v.Num == want
}

func (e *elab) lathe(n *resolve.Node) (*mesh.Mesh, error) {
	ax, ok := axisOf(unitsField(n, "axis"))
	if !ok {
		return nil, errors.New("a lathe about a negative axis is not supported yet")
	}
	if arc, ok := n.Get("arc"); ok && arc.Kind == units.KRange && len(arc.Elems) == 2 {
		if arc.Elems[0].Num != 0 || arc.Elems[1].Num != units.TwoPi {
			return nil, errors.New("a partial `arc` on a lathe is not supported yet")
		}
	}
	var rows []mesh.Vec2
	for _, r := range n.Rows {
		if len(r.Values) != 2 {
			return nil, errors.New("a lathe point needs a radius and a height")
		}
		rows = append(rows, mesh.Vec2{r.Values[0].Num, r.Values[1].Num})
	}
	p := build.LatheParams{
		Centre: vec3(n, "at"), Axis: buildAxis(ax), Rows: rows,
		Segments: int(num(n, "segments")), Closed: flag(n, "closed"),
	}
	p = build.RetessellateLathe(p, e.maxErr)
	widest := 0.0 // the radius RetessellateLathe measured
	for _, r := range p.Rows {
		widest = max(widest, r[0])
	}
	e.noteChord(widest, twoPi, p.Segments)
	return build.Lathe(p)
}

// faceNormals sets every corner's normal to the unit sum of the unnormalised
// normals of the triangles it belongs to, and then gives the corners that
// share one exact position (the columns a seam repeats) the unit sum of their
// normals, so a seam shows no crease.
func faceNormals(m *mesh.Mesh) {
	sum := make([]mesh.Vec3, len(m.Corners))
	for _, t := range m.Tris {
		p0, p1, p2 := m.Positions[m.Corners[t[0]].Pos], m.Positions[m.Corners[t[1]].Pos], m.Positions[m.Corners[t[2]].Pos]
		f := mesh.Cross(mesh.Sub(p1, p0), mesh.Sub(p2, p0))
		for _, c := range t {
			sum[c] = mesh.Add(sum[c], f)
		}
	}
	unit := make([]mesh.Vec3, len(m.Corners))
	for i := range m.Corners {
		unit[i] = mesh.Normalize(sum[i])
	}
	at := map[mesh.Vec3][]int{} // lookup only
	order := make([]mesh.Vec3, 0, len(m.Corners))
	for i, c := range m.Corners {
		p := m.Positions[c.Pos]
		if _, ok := at[p]; !ok {
			order = append(order, p)
		}
		at[p] = append(at[p], i)
	}
	for _, p := range order {
		g := at[p]
		var s mesh.Vec3
		for _, i := range g {
			s = mesh.Add(s, unit[i])
		}
		s = mesh.Normalize(s)
		for _, i := range g {
			m.Corners[i].Normal = s
		}
	}
}

// turnU runs a mirrored copy's texture u the other way round, as the shape
// built unreflected on the far side would have it: 1 - u on a ring stack
// (taken mod 1 when the stack has no repeated column) and 1/2 - u (mod 1) on a
// tube (its frame turns with the path).
func turnU(n *resolve.Node, m *mesh.Mesh) *mesh.Mesh {
	out := m.Clone()
	for i, c := range out.Corners {
		u := c.UV[0]
		switch {
		case n.Kind == "tube":
			u = math.Mod(1.5-u, 1)
		case seamOn(n):
			u = 1 - u
		default:
			u = math.Mod(1-u, 1)
		}
		out.Corners[i].UV[0] = u
	}
	return out
}

// recomputeNormals sets a piece's normals again after its vertices moved: the
// face rule for a shape that asked for it, the smooth rule otherwise.
func recomputeNormals(m *mesh.Mesh, faces bool) {
	if faces {
		faceNormals(m)
		return
	}
	m.ComputeNormals()
}
