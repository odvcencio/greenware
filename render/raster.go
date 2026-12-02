package render

import (
	"math"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/internal/pbrcolor"
	kimage "m31labs.dev/greenware/kernel/image"
	"m31labs.dev/greenware/kernel/mesh"
)

type clipVert struct {
	clip  [4]float64 // clip-space (x, y, z, w)
	world mesh.Vec3
	nrm   mesh.Vec3
	uv    mesh.Vec2
	bary  [3]float64 // vertex barycentric tag for wireframe
}

type viewProj struct {
	view mat4
	proj mat4
	vp   mat4
	eye  mesh.Vec3
	near float64
	far  float64
}

func makeViewProj(cam Camera, width, height int, lo, hi mesh.Vec3) viewProj {
	f := unitOr(mesh.Sub(cam.Target, cam.Eye), mesh.Vec3{0, 0, -1})
	up := unitOr(cam.Up, mesh.Vec3{0, 1, 0})
	r := unitOr(mesh.Cross(f, up), mesh.Vec3{1, 0, 0})
	u := mesh.Cross(r, f)

	// Column-major lookAt matrix.
	view := mat4{
		r[0], u[0], -f[0], 0,
		r[1], u[1], -f[1], 0,
		r[2], u[2], -f[2], 0,
		-mesh.Dot(r, cam.Eye), -mesh.Dot(u, cam.Eye), mesh.Dot(f, cam.Eye), 1,
	}

	// Compute tight near/far from bounding box corners.
	near, far := math.Inf(1), 0.0
	for ix := 0; ix < 2; ix++ {
		for iy := 0; iy < 2; iy++ {
			for iz := 0; iz < 2; iz++ {
				cx, cy, cz := lo[0], lo[1], lo[2]
				if ix == 1 {
					cx = hi[0]
				}
				if iy == 1 {
					cy = hi[1]
				}
				if iz == 1 {
					cz = hi[2]
				}
				vp := mat4Point(view, mesh.Vec3{cx, cy, cz})
				d := -vp[2]
				if d < near {
					near = d
				}
				if d > far {
					far = d
				}
			}
		}
	}
	if math.IsInf(near, 1) || far <= 0 {
		near, far = 0.05, 100.0
	}
	span := far - near
	if span < 1e-3 {
		span = 1.0
	}
	near = max(near-float64(span*0.15), float64(far*1e-4))
	if near < 1e-4 {
		near = 1e-4
	}
	far = far + float64(span*0.25)
	if far <= near+1e-3 {
		far = near + 1.0
	}

	fovDeg := cam.FOVDeg
	if fovDeg <= 1 || fovDeg >= 175 {
		fovDeg = 38.0
	}
	fovRad := float64(fovDeg * math.Pi / 180.0)
	fy := det.Cos(float64(fovRad*0.5)) / det.Sin(float64(fovRad*0.5))
	aspect := float64(width) / float64(height)
	fx := fy / aspect
	invNF := 1.0 / (near - far)
	proj := mat4{
		fx, 0, 0, 0,
		0, fy, 0, 0,
		0, 0, float64((far + near) * invNF), -1,
		0, 0, float64(2 * far * near * invNF), 0,
	}
	return viewProj{view: view, proj: proj, vp: mat4Mul(proj, view), eye: cam.Eye, near: near, far: far}
}

func projectClip(vp mat4, p mesh.Vec3) [4]float64 {
	return [4]float64{
		float64(vp[0]*p[0]) + float64(vp[4]*p[1]) + float64(vp[8]*p[2]) + vp[12],
		float64(vp[1]*p[0]) + float64(vp[5]*p[1]) + float64(vp[9]*p[2]) + vp[13],
		float64(vp[2]*p[0]) + float64(vp[6]*p[1]) + float64(vp[10]*p[2]) + vp[14],
		float64(vp[3]*p[0]) + float64(vp[7]*p[1]) + float64(vp[11]*p[2]) + vp[15],
	}
}

func lerpClipVert(a, b clipVert, t float64) clipVert {
	lerp := func(x, y float64) float64 { return x + float64(t*(y-x)) }
	return clipVert{
		clip: [4]float64{lerp(a.clip[0], b.clip[0]), lerp(a.clip[1], b.clip[1]), lerp(a.clip[2], b.clip[2]), lerp(a.clip[3], b.clip[3])},
		world: mesh.Vec3{lerp(a.world[0], b.world[0]), lerp(a.world[1], b.world[1]), lerp(a.world[2], b.world[2])},
		nrm:   mesh.Vec3{lerp(a.nrm[0], b.nrm[0]), lerp(a.nrm[1], b.nrm[1]), lerp(a.nrm[2], b.nrm[2])},
		uv:    mesh.Vec2{lerp(a.uv[0], b.uv[0]), lerp(a.uv[1], b.uv[1])},
		bary:  [3]float64{lerp(a.bary[0], b.bary[0]), lerp(a.bary[1], b.bary[1]), lerp(a.bary[2], b.bary[2])},
	}
}

func clipNearPlane(poly []clipVert) []clipVert {
	if len(poly) == 0 {
		return nil
	}
	// Clip against near plane: z + w >= 0 and w >= 1e-6.
	dist := func(v clipVert) float64 { return v.clip[2] + v.clip[3] }
	out := make([]clipVert, 0, len(poly)+1)
	prev := poly[len(poly)-1]
	pd := dist(prev)
	for _, cur := range poly {
		cd := dist(cur)
		if (pd < 0) != (cd < 0) {
			t := pd / (pd - cd)
			out = append(out, lerpClipVert(prev, cur, t))
		}
		if cd >= 0 {
			out = append(out, cur)
		}
		prev, pd = cur, cd
	}
	return out
}

func renderSingle(sc *evaledScene, w, h int, mode Mode, cam Camera, showSockets bool, badge string) (*kimage.RGBA8, int, int, []ProjectedSocket) {
	img := kimage.New(w, h)
	zbuf := make([]float64, w*h)
	for i := range zbuf {
		zbuf[i] = math.Inf(1)
	}

	// Fill background.
	switch mode {
	case ModeSilhouette:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				setPix(img, x, y, 0, 0, 0, 255)
			}
		}
	case ModeDepth, ModeNormal:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				setPix(img, x, y, 16, 18, 22, 255)
			}
		}
	default:
		// Clean vertical studio backdrop gradient (dark charcoal-slate).
		for y := 0; y < h; y++ {
			f := float64(y) / float64(max(1, h-1))
			r := uint8(34 - int(float64(f*12)))
			g := uint8(39 - int(float64(f*13)))
			b := uint8(48 - int(float64(f*15)))
			for x := 0; x < w; x++ {
				setPix(img, x, y, r, g, b, 255)
			}
		}
	}

	vp := makeViewProj(cam, w, h, sc.minB, sc.maxB)

	// Compute deterministic 3-point studio light directions in world space
	// relative to the camera so every canonical view is well-lit.
	camFwd := unitOr(mesh.Sub(cam.Target, cam.Eye), mesh.Vec3{0, 0, -1})
	camRight := unitOr(mesh.Cross(camFwd, unitOr(cam.Up, mesh.Vec3{0, 1, 0})), mesh.Vec3{1, 0, 0})
	camUp := mesh.Cross(camRight, camFwd)
	keyDir := unitOr(mesh.Add(mesh.Add(mesh.Scale(camRight, 0.55), mesh.Scale(camUp, 0.72)), mesh.Scale(camFwd, -0.42)), mesh.Vec3{0.4, 0.8, 0.4})
	fillDir := unitOr(mesh.Add(mesh.Add(mesh.Scale(camRight, -0.75), mesh.Scale(camUp, 0.25)), mesh.Scale(camFwd, -0.60)), mesh.Vec3{-0.7, 0.3, 0.5})
	rimDir := unitOr(mesh.Add(mesh.Scale(camUp, 0.55), mesh.Scale(camFwd, 0.83)), mesh.Vec3{0, 0.6, -0.8})

	drawn := 0
	var polyBuf [3]clipVert

	for _, tr := range sc.tris {
		mat := sc.materials[tr.mat]
		polyBuf[0] = clipVert{clip: projectClip(vp.vp, tr.p[0]), world: tr.p[0], nrm: tr.n[0], uv: tr.uv[0], bary: [3]float64{1, 0, 0}}
		polyBuf[1] = clipVert{clip: projectClip(vp.vp, tr.p[1]), world: tr.p[1], nrm: tr.n[1], uv: tr.uv[1], bary: [3]float64{0, 1, 0}}
		polyBuf[2] = clipVert{clip: projectClip(vp.vp, tr.p[2]), world: tr.p[2], nrm: tr.n[2], uv: tr.uv[2], bary: [3]float64{0, 0, 1}}
		clipped := clipNearPlane(polyBuf[:])
		if len(clipped) < 3 {
			continue
		}
		drawn++
		for k := 1; k+1 < len(clipped); k++ {
			rasterizeTri(img, zbuf, w, h, clipped[0], clipped[k], clipped[k+1], mat, mode, vp, keyDir, fillDir, rimDir)
		}
	}

	covered := 0
	for _, z := range zbuf {
		if !math.IsInf(z, 1) {
			covered++
		}
	}

	var projSockets []ProjectedSocket
	if showSockets || len(sc.sockets) > 0 {
		for _, sk := range sc.sockets {
			c := projectClip(vp.vp, sk.pos)
			inView := false
			sx, sy := 0, 0
			if c[3] > 1e-6 {
				nx := c[0] / c[3]
				ny := c[1] / c[3]
				nz := c[2] / c[3]
				sx = int(math.RoundToEven(float64((nx + 1) * 0.5 * float64(w))))
				sy = int(math.RoundToEven(float64((1 - ny) * 0.5 * float64(h))))
				inView = nz >= -1 && nz <= 1 && sx >= 0 && sx < w && sy >= 0 && sy < h
			}
			projSockets = append(projSockets, ProjectedSocket{
				Name:   sk.name,
				Kind:   sk.kind,
				World:  [3]float64(sk.pos),
				Screen: [2]int{sx, sy},
				InView: inView,
			})
			if showSockets && inView {
				drawSocketMarker(img, sx, sy, sk.name)
			}
		}
	}

	if badge != "" {
		drawBadge(img, 6, 6, badge)
	}
	return img, drawn, covered, projSockets
}

func rasterizeTri(
	img *kimage.RGBA8,
	zbuf []float64,
	w, h int,
	a, b, c clipVert,
	mat materialState,
	mode Mode,
	vp viewProj,
	keyDir, fillDir, rimDir mesh.Vec3,
) {
	if a.clip[3] <= 1e-6 || b.clip[3] <= 1e-6 || c.clip[3] <= 1e-6 {
		return
	}
	invWa, invWb, invWc := 1.0/a.clip[3], 1.0/b.clip[3], 1.0/c.clip[3]
	ax := float64((float64(a.clip[0]*invWa) + 1) * 0.5 * float64(w))
	ay := float64((1 - float64(a.clip[1]*invWa)) * 0.5 * float64(h))
	bx := float64((float64(b.clip[0]*invWb) + 1) * 0.5 * float64(w))
	by := float64((1 - float64(b.clip[1]*invWb)) * 0.5 * float64(h))
	cx := float64((float64(c.clip[0]*invWc) + 1) * 0.5 * float64(w))
	cy := float64((1 - float64(c.clip[1]*invWc)) * 0.5 * float64(h))

	// Signed screen area (Y goes downward, so CCW in NDC has area < 0).
	area := float64((bx-ax)*(cy-ay)) - float64((by-ay)*(cx-ax))
	if math.Abs(area) < 1e-9 {
		return
	}
	backFacing := area > 0
	if backFacing && !mat.doubleSided {
		return
	}
	if backFacing {
		b, c = c, b
		bx, cx = cx, bx
		by, cy = cy, by
		invWb, invWc = invWc, invWb
		area = -area
	}
	invArea := 1.0 / area // negative, matching edge sign

	minX := max(0, int(math.Floor(min(ax, min(bx, cx)))))
	maxX := min(w-1, int(math.Ceil(max(ax, max(bx, cx)))))
	minY := max(0, int(math.Floor(min(ay, min(by, cy)))))
	maxY := min(h-1, int(math.Ceil(max(ay, max(by, cy)))))
	if minX > maxX || minY > maxY {
		return
	}

	// Linear eye-depth values for perspective-correct depth interpolation.
	za := -mat4Point(vp.view, a.world)[2]
	zb := -mat4Point(vp.view, b.world)[2]
	zc := -mat4Point(vp.view, c.world)[2]
	depthSpan := vp.far - vp.near
	if depthSpan < 1e-6 {
		depthSpan = 1.0
	}

	for py := minY; py <= maxY; py++ {
		sy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			sx := float64(px) + 0.5
			e0 := float64((cx-bx)*(sy-by)) - float64((cy-by)*(sx-bx))
			e1 := float64((ax-cx)*(sy-cy)) - float64((ay-cy)*(sx-cx))
			e2 := float64((bx-ax)*(sy-ay)) - float64((by-ay)*(sx-ax))
			if e0 > 0 || e1 > 0 || e2 > 0 {
				continue
			}
			l0 := float64(e0 * invArea)
			l1 := float64(e1 * invArea)
			l2 := float64(e2 * invArea)

			invW := float64(l0*invWa) + float64(l1*invWb) + float64(l2*invWc)
			if invW <= 1e-12 {
				continue
			}
			wCorr := 1.0 / invW
			w0 := float64(float64(l0*invWa) * wCorr)
			w1 := float64(float64(l1*invWb) * wCorr)
			w2 := float64(float64(l2*invWc) * wCorr)

			eyeZ := float64(w0*za) + float64(w1*zb) + float64(w2*zc)
			if eyeZ <= 0 {
				continue
			}
			idx := py*w + px
			if eyeZ >= zbuf[idx] {
				continue
			}

			if mode == ModeSilhouette {
				zbuf[idx] = eyeZ
				setPix(img, px, py, 255, 255, 255, 255)
				continue
			}

			if mode == ModeDepth {
				zbuf[idx] = eyeZ
				t := 1.0 - (eyeZ-vp.near)/depthSpan
				if t < 0 {
					t = 0
				} else if t > 1 {
					t = 1
				}
				v := uint8(math.RoundToEven(float64(t * 255)))
				setPix(img, px, py, v, v, v, 255)
				continue
			}

			n := unitOr(mesh.Vec3{
				float64(w0*a.nrm[0]) + float64(w1*b.nrm[0]) + float64(w2*c.nrm[0]),
				float64(w0*a.nrm[1]) + float64(w1*b.nrm[1]) + float64(w2*c.nrm[1]),
				float64(w0*a.nrm[2]) + float64(w1*b.nrm[2]) + float64(w2*c.nrm[2]),
			}, mesh.Vec3{0, 1, 0})
			if backFacing {
				n = mesh.Scale(n, -1)
			}

			if mode == ModeNormal {
				zbuf[idx] = eyeZ
				r := uint8(math.RoundToEven(float64((float64(n[0]*0.5) + 0.5) * 255)))
				g := uint8(math.RoundToEven(float64((float64(n[1]*0.5) + 0.5) * 255)))
				bl := uint8(math.RoundToEven(float64((float64(n[2]*0.5) + 0.5) * 255)))
				setPix(img, px, py, r, g, bl, 255)
				continue
			}

			// Sample albedo (factor * optional texture).
			albedo := mat.baseColor
			if mat.tex != nil {
				u := float64(w0*a.uv[0]) + float64(w1*b.uv[0]) + float64(w2*c.uv[0])
				v := float64(w0*a.uv[1]) + float64(w1*b.uv[1]) + float64(w2*c.uv[1])
				ts := mat.tex.sampleLinear(u, v)
				albedo[0] = float64(albedo[0] * ts[0])
				albedo[1] = float64(albedo[1] * ts[1])
				albedo[2] = float64(albedo[2] * ts[2])
				albedo[3] = float64(albedo[3] * ts[3])
			}

			wp := mesh.Vec3{
				float64(w0*a.world[0]) + float64(w1*b.world[0]) + float64(w2*c.world[0]),
				float64(w0*a.world[1]) + float64(w1*b.world[1]) + float64(w2*c.world[1]),
				float64(w0*a.world[2]) + float64(w1*b.world[2]) + float64(w2*c.world[2]),
			}
			viewDir := unitOr(mesh.Sub(vp.eye, wp), mesh.Vec3{0, 0, 1})

			// Studio lighting in linear light.
			ndKey := max(0.0, mesh.Dot(n, keyDir))
			ndFill := max(0.0, mesh.Dot(n, fillDir))
			ndRim := max(0.0, mesh.Dot(n, rimDir))
			hemi := float64(n[1]*0.5) + 0.5
			amb := 0.16 + float64(hemi*0.18)

			diffScale := 1.0 - float64(mat.metallic*0.75)
			diffLight := amb + float64(ndKey*0.88) + float64(ndFill*0.32) + float64(ndRim*0.16)

			// Blinn-Phong specular weighted by metallic and roughness.
			halfV := unitOr(mesh.Add(keyDir, viewDir), keyDir)
			ndh := max(0.0, mesh.Dot(n, halfV))
			rough := min(max(mat.roughness, 0.08), 1.0)
			specPow := 2.0 + float64(float64((1.0-rough)*(1.0-rough))*96.0)
			specTerm := detPow(ndh, specPow)
			specAmt := float64(specTerm * (0.04 + float64(mat.metallic*0.75)) * (1.1 - float64(rough*0.85)))

			// Specular tint shifts toward baseColor for metals.
			var lin [3]float64
			for ch := 0; ch < 3; ch++ {
				specColor := (1.0 - mat.metallic) + float64(mat.metallic*albedo[ch])
				lin[ch] = float64(float64(albedo[ch]*diffScale)*diffLight) + float64(specColor*specAmt) + mat.emissive[ch]
			}

			// Wireframe edge darkening.
			if mode == ModeWireframe {
				b0 := float64(w0*a.bary[0]) + float64(w1*b.bary[0]) + float64(w2*c.bary[0])
				b1 := float64(w0*a.bary[1]) + float64(w1*b.bary[1]) + float64(w2*c.bary[1])
				b2 := float64(w0*a.bary[2]) + float64(w1*b.bary[2]) + float64(w2*c.bary[2])
				if min(b0, min(b1, b2)) < 0.045 {
					lin[0] = float64(lin[0] * 0.18)
					lin[1] = float64(lin[1] * 0.18)
					lin[2] = float64(lin[2] * 0.18)
				}
			}

			// Reinhard-like gentle highlight rolloff + sRGB encode.
			r8 := linearToSRGB8(lin[0] / (1.0 + float64(lin[0]*0.25)))
			g8 := linearToSRGB8(lin[1] / (1.0 + float64(lin[1]*0.25)))
			b8 := linearToSRGB8(lin[2] / (1.0 + float64(lin[2]*0.25)))

			if mat.alphaBlend && albedo[3] < 0.99 {
				off := 4 * idx
				al := min(max(albedo[3], 0.0), 1.0)
				invAl := 1.0 - al
				r8 = uint8(math.RoundToEven(float64(float64(r8)*al) + float64(float64(img.Pix[off])*invAl)))
				g8 = uint8(math.RoundToEven(float64(float64(g8)*al) + float64(float64(img.Pix[off+1])*invAl)))
				b8 = uint8(math.RoundToEven(float64(float64(b8)*al) + float64(float64(img.Pix[off+2])*invAl)))
			}
			zbuf[idx] = eyeZ
			setPix(img, px, py, r8, g8, b8, 255)
		}
	}
}

// detPow computes x^p for x in [0, 1] and p >= 0 deterministically without
// math.Pow by integer squaring plus linear interpolation on the fractional part.
func detPow(x, p float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 || p <= 0 {
		return 1
	}
	n := int(p)
	frac := p - float64(n)
	res := 1.0
	base := x
	k := n
	for k > 0 {
		if k&1 == 1 {
			res = float64(res * base)
		}
		base = float64(base * base)
		k >>= 1
	}
	if frac > 0 {
		// x^frac approximated cleanly by 1 + frac*(x-1) (exact at 0 and 1, monotonic).
		res = float64(res * (1.0 + float64(frac*(x-1.0))))
	}
	return res
}

// linearToSRGB8 converts a linear [0, 1] value to sRGB byte deterministically
// using binary search over pbrcolor.Linear (exact inverse of sRGB LUT, zero math.Pow).
func linearToSRGB8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 255
	}
	lo, hi := 0, 255
	for lo < hi {
		mid := (lo + hi) / 2
		if pbrcolor.Linear(uint8(mid)) < v {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo > 0 && v-pbrcolor.Linear(uint8(lo-1)) < pbrcolor.Linear(uint8(lo))-v {
		return uint8(lo - 1)
	}
	return uint8(lo)
}

func setPix(img *kimage.RGBA8, x, y int, r, g, b, a uint8) {
	if x < 0 || x >= img.W || y < 0 || y >= img.H {
		return
	}
	off := 4 * (y*img.W + x)
	img.Pix[off] = r
	img.Pix[off+1] = g
	img.Pix[off+2] = b
	img.Pix[off+3] = a
}
