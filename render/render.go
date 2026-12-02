// Package render draws deterministic, zero-GPU software images of decoded glTF
// scenes. It supports rigid and skinned/animated GLBs, five shading modes
// (shaded, normal, depth, wireframe, silhouette), auto-framed canonical views,
// 2x2 contact sheets, socket markers, and pixel diffs.
//
// All scalar math uses package det and explicit float64(...) multiplication
// barriers so amd64 and arm64 produce bit-identical PNGs via kernel/image.
package render

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/gltf"
	kimage "m31labs.dev/greenware/kernel/image"
	"m31labs.dev/greenware/kernel/mesh"
)

// Mode selects what each pixel encodes.
type Mode string

const (
	ModeShaded     Mode = "shaded"
	ModeNormal     Mode = "normal"
	ModeDepth      Mode = "depth"
	ModeWireframe  Mode = "wireframe"
	ModeCrease     Mode = "crease"
	ModeObjectID   Mode = "object_id"
	ModeSilhouette Mode = "silhouette"
)

// View selects a camera preset or a 2x2 contact sheet.
type View string

const (
	ViewThreeQuarter View = "three-quarter"
	ViewFront        View = "front"
	ViewBack         View = "back"
	ViewLeft         View = "left"
	ViewRight        View = "right"
	ViewTop          View = "top"
	ViewBottom       View = "bottom"
	ViewSheet        View = "sheet"
)

// Camera defines an explicit pinhole or orthographic camera in model metres.
type Camera struct {
	Eye    mesh.Vec3 `json:"eye"`
	Target mesh.Vec3 `json:"target"`
	Up     mesh.Vec3 `json:"up"`
	FOVDeg float64   `json:"fov_deg"`
}

// Options configures a software render. Zero values choose sensible defaults:
// 512x512, three-quarter view, shaded mode, rest pose.
type Options struct {
	Width       int
	Height      int
	View        View
	Mode        Mode
	Clip        string
	Time        float64
	ShowSockets bool
	// SSAA enables deterministic 2x2 fixed-pattern supersampling resolved in
	// linear light for crisp silhouette and crease anti-aliasing.
	SSAA   bool
	Camera *Camera
	// FrameBounds, when non-nil, overrides the scene's own bounding box for
	// auto-camera framing. Useful when rendering two models from the exact same
	// camera for pixel diffs.
	FrameMin *mesh.Vec3
	FrameMax *mesh.Vec3
}

// ProjectedSocket records where an exported attachment frame lands on screen.
type ProjectedSocket struct {
	Name   string     `json:"name"`
	Kind   string     `json:"kind,omitempty"`
	World  [3]float64 `json:"world"`
	Screen [2]int     `json:"screen"`
	InView bool       `json:"in_view"`
}

// Result is one rendered image and its summary statistics.
type Result struct {
	Image          *kimage.RGBA8     `json:"-"`
	PNG            []byte            `json:"-"`
	DepthBuffer    []float64         `json:"-"` // metric eye-Z in metres (+Inf for background), single views
	ObjectIDs      []int32           `json:"-"` // glTF node index per pixel (-1 for background), single views
	SHA256         string            `json:"sha256"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	View           View              `json:"view"`
	Mode           Mode              `json:"mode"`
	Clip           string            `json:"clip,omitempty"`
	Time           float64           `json:"time,omitempty"`
	TrianglesDrawn int               `json:"triangles_drawn"`
	CoveredPixels  int               `json:"covered_pixels"`
	BoundsMin      [3]float64        `json:"bounds_min"`
	BoundsMax      [3]float64        `json:"bounds_max"`
	Sockets        []ProjectedSocket `json:"sockets,omitempty"`
}

// DiffResult summarizes a pixel comparison between two images.
type DiffResult struct {
	Image           *kimage.RGBA8 `json:"-"`
	PNG             []byte        `json:"-"`
	SHA256          string        `json:"sha256"`
	Width           int           `json:"width"`
	Height          int           `json:"height"`
	ChangedPixels   int           `json:"changed_pixels"`
	TotalPixels     int           `json:"total_pixels"`
	ChangedFraction float64       `json:"changed_fraction"`
	MaxChannelDiff  uint8         `json:"max_channel_diff"`
}

// ParseMode validates a mode string.
func ParseMode(s string) (Mode, error) {
	if s == "" {
		return ModeShaded, nil
	}
	switch m := Mode(strings.ToLower(strings.TrimSpace(s))); m {
	case ModeShaded, ModeNormal, ModeDepth, ModeWireframe, ModeCrease, ModeObjectID, ModeSilhouette:
		return m, nil
	default:
		return "", fmt.Errorf("render: unknown mode %q (use shaded, normal, depth, wireframe, crease, object_id or silhouette)", s)
	}
}

// ParseView validates a view string.
func ParseView(s string) (View, error) {
	if s == "" {
		return ViewThreeQuarter, nil
	}
	switch v := View(strings.ToLower(strings.TrimSpace(s))); v {
	case ViewThreeQuarter, ViewFront, ViewBack, ViewLeft, ViewRight, ViewTop, ViewBottom, ViewSheet:
		return v, nil
	case "side":
		return ViewRight, nil
	case "3/4":
		return ViewThreeQuarter, nil
	default:
		return "", fmt.Errorf("render: unknown view %q (use three-quarter, front, back, left, right, side, top, bottom or sheet)", s)
	}
}

const (
	defaultWidth  = 512
	defaultHeight = 512
	maxSide       = 2048
)

func normalizeOptions(o Options) (Options, error) {
	if o.Width == 0 {
		o.Width = defaultWidth
	}
	if o.Height == 0 {
		o.Height = defaultHeight
	}
	if o.Width < 16 || o.Height < 16 || o.Width > maxSide || o.Height > maxSide {
		return o, fmt.Errorf("render: image size %dx%d must be within 16..%d", o.Width, o.Height, maxSide)
	}
	if o.View == "" {
		o.View = ViewThreeQuarter
	} else {
		v, err := ParseView(string(o.View))
		if err != nil {
			return o, err
		}
		o.View = v
	}
	if o.Mode == "" {
		o.Mode = ModeShaded
	} else {
		m, err := ParseMode(string(o.Mode))
		if err != nil {
			return o, err
		}
		o.Mode = m
	}
	if math.IsNaN(o.Time) || math.IsInf(o.Time, 0) {
		return o, errors.New("render: time must be finite")
	}
	return o, nil
}

// RenderGLB decodes glb bytes and renders them according to opts.
func RenderGLB(glb []byte, opts Options) (*Result, error) {
	doc, err := gltf.Decode(glb)
	if err != nil {
		return nil, fmt.Errorf("render: decode GLB: %w", err)
	}
	return RenderDocument(doc, opts)
}

// RenderDocument renders a decoded glTF document deterministically to PNG.
func RenderDocument(doc *gltf.Document, opts Options) (*Result, error) {
	if doc == nil {
		return nil, errors.New("render: nil glTF document")
	}
	var err error
	opts, err = normalizeOptions(opts)
	if err != nil {
		return nil, err
	}
	sc, err := evalScene(doc, opts.Clip, opts.Time)
	if err != nil {
		return nil, err
	}
	res := &Result{
		Width:     opts.Width,
		Height:    opts.Height,
		View:      opts.View,
		Mode:      opts.Mode,
		Clip:      opts.Clip,
		Time:      opts.Time,
		BoundsMin: [3]float64(sc.minB),
		BoundsMax: [3]float64(sc.maxB),
	}
	frameMin, frameMax := sc.minB, sc.maxB
	if opts.FrameMin != nil && opts.FrameMax != nil {
		frameMin, frameMax = *opts.FrameMin, *opts.FrameMax
	}

	if opts.View == ViewSheet {
		img, drawn, covered := renderSheet(sc, opts, frameMin, frameMax)
		res.Image = img
		res.TrianglesDrawn = drawn
		res.CoveredPixels = covered
	} else {
		cam := opts.Camera
		if cam == nil {
			c := autoCamera(opts.View, frameMin, frameMax, float64(opts.Width)/float64(opts.Height))
			cam = &c
		}
		img, zbuf, idbuf, drawn, covered, socks := renderSingleFull(sc, opts.Width, opts.Height, opts.Mode, *cam, opts.ShowSockets, "", opts.SSAA)
		res.Image = img
		res.DepthBuffer = zbuf
		res.ObjectIDs = idbuf
		res.TrianglesDrawn = drawn
		res.CoveredPixels = covered
		res.Sockets = socks
	}

	pngBytes, err := kimage.EncodePNG(res.Image)
	if err != nil {
		return nil, fmt.Errorf("render: encode PNG: %w", err)
	}
	sum := sha256.Sum256(pngBytes)
	res.PNG = pngBytes
	res.SHA256 = hex.EncodeToString(sum[:])
	return res, nil
}

// SceneBounds evaluates the visible world bounds of doc at clip/time.
func SceneBounds(doc *gltf.Document, clip string, t float64) (lo, hi mesh.Vec3, ok bool, err error) {
	sc, err := evalScene(doc, clip, t)
	if err != nil {
		return mesh.Vec3{}, mesh.Vec3{}, false, err
	}
	return sc.minB, sc.maxB, sc.hasBounds, nil
}

// autoCamera computes a deterministic camera framing [lo, hi] from view.
func autoCamera(view View, lo, hi mesh.Vec3, aspect float64) Camera {
	if aspect <= 0 {
		aspect = 1
	}
	center := mesh.Vec3{
		float64((lo[0] + hi[0]) * 0.5),
		float64((lo[1] + hi[1]) * 0.5),
		float64((lo[2] + hi[2]) * 0.5),
	}
	ext := mesh.Vec3{
		float64((hi[0] - lo[0]) * 0.5),
		float64((hi[1] - lo[1]) * 0.5),
		float64((hi[2] - lo[2]) * 0.5),
	}
	radius := det.Sqrt(float64(ext[0]*ext[0]) + float64(ext[1]*ext[1]) + float64(ext[2]*ext[2]))
	if radius < 1e-4 {
		radius = 1.0
	}
	fovDeg := 38.0
	fovRad := float64(fovDeg * math.Pi / 180.0)
	halfTanV := det.Sin(float64(fovRad*0.5)) / det.Cos(float64(fovRad*0.5))
	halfTanH := float64(halfTanV * aspect)
	minTan := halfTanV
	if halfTanH < minTan {
		minTan = halfTanH
	}
	dist := (radius / minTan) * 1.28

	var dir, up mesh.Vec3
	up = mesh.Vec3{0, 1, 0}
	switch view {
	case ViewFront:
		dir = mesh.Vec3{0, 0, 1}
	case ViewBack:
		dir = mesh.Vec3{0, 0, -1}
	case ViewRight:
		dir = mesh.Vec3{1, 0, 0}
	case ViewLeft:
		dir = mesh.Vec3{-1, 0, 0}
	case ViewTop:
		dir = mesh.Vec3{0, 1, 0}
		up = mesh.Vec3{0, 0, -1}
	case ViewBottom:
		dir = mesh.Vec3{0, -1, 0}
		up = mesh.Vec3{0, 0, 1}
	default: // ViewThreeQuarter
		// Azimuth 35 deg around Y from +Z toward +X, elevation 22 deg.
		az := float64(35.0 * math.Pi / 180.0)
		el := float64(22.0 * math.Pi / 180.0)
		ce := det.Cos(el)
		dir = mesh.Vec3{float64(ce * det.Sin(az)), det.Sin(el), float64(ce * det.Cos(az))}
	}
	eye := mesh.Add(center, mesh.Scale(dir, dist))
	return Camera{Eye: eye, Target: center, Up: up, FOVDeg: fovDeg}
}

func renderSheet(sc *evaledScene, opts Options, frameMin, frameMax mesh.Vec3) (*kimage.RGBA8, int, int) {
	w, h := opts.Width, opts.Height
	out := kimage.New(w, h)
	// Fill divider background.
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			setPix(out, x, y, 22, 26, 34, 255)
		}
	}
	gap := 2
	tw := (w - gap) / 2
	th := (h - gap) / 2
	if tw < 8 {
		tw = 8
	}
	if th < 8 {
		th = 8
	}
	panels := []struct {
		view  View
		label string
		ox    int
		oy    int
	}{
		{ViewThreeQuarter, "3/4", 0, 0},
		{ViewFront, "FRONT", tw + gap, 0},
		{ViewRight, "SIDE", 0, th + gap},
		{ViewTop, "TOP", tw + gap, th + gap},
	}
	totalDrawn := 0
	totalCovered := 0
	aspect := float64(tw) / float64(th)
	for _, p := range panels {
		cam := autoCamera(p.view, frameMin, frameMax, aspect)
		tile, _, _, drawn, covered, _ := renderSingleFull(sc, tw, th, opts.Mode, cam, opts.ShowSockets, p.label, opts.SSAA)
		totalDrawn += drawn
		totalCovered += covered
		blit(out, tile, p.ox, p.oy)
	}
	return out, totalDrawn, totalCovered
}

// DiffImages compares two equal-sized RGBA8 images pixel-by-pixel and builds
// a 3-panel [OLD | NEW | DIFF] visual comparison PNG (or overlay when sideBySide
// is false).
func DiffImages(a, b *kimage.RGBA8, threshold uint8, sideBySide bool) (*DiffResult, error) {
	if a == nil || b == nil {
		return nil, errors.New("render: both images must be non-nil")
	}
	if a.W != b.W || a.H != b.H {
		return nil, fmt.Errorf("render: image sizes differ (%dx%d vs %dx%d)", a.W, a.H, b.W, b.H)
	}
	w, h := a.W, a.H
	diffTile := kimage.New(w, h)
	changed := 0
	var maxDiff uint8
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := 4 * (y*w + x)
			dr := absDiffU8(a.Pix[off], b.Pix[off])
			dg := absDiffU8(a.Pix[off+1], b.Pix[off+1])
			db := absDiffU8(a.Pix[off+2], b.Pix[off+2])
			da := absDiffU8(a.Pix[off+3], b.Pix[off+3])
			m := dr
			if dg > m {
				m = dg
			}
			if db > m {
				m = db
			}
			if da > m {
				m = da
			}
			if m > maxDiff {
				maxDiff = m
			}
			if m > threshold {
				changed++
				// High-visibility magenta heat scaled by difference magnitude.
				boost := uint8(min(255, int(m)*3+80))
				setPix(diffTile, x, y, boost, 40, boost, 255)
			} else {
				// Dimmed grayscale of B for spatial context.
				lum := uint8((int(b.Pix[off])*3 + int(b.Pix[off+1])*6 + int(b.Pix[off+2])) / 20)
				setPix(diffTile, x, y, lum, lum, lum, 255)
			}
		}
	}

	var out *kimage.RGBA8
	if sideBySide {
		gap := 2
		out = kimage.New(3*w+2*gap, h)
		for y := 0; y < out.H; y++ {
			for x := 0; x < out.W; x++ {
				setPix(out, x, y, 22, 26, 34, 255)
			}
		}
		blit(out, a, 0, 0)
		blit(out, b, w+gap, 0)
		blit(out, diffTile, 2*(w+gap), 0)
		drawBadge(out, 6, 6, "OLD")
		drawBadge(out, w+gap+6, 6, "NEW")
		drawBadge(out, 2*(w+gap)+6, 6, "DIFF")
	} else {
		out = diffTile
	}

	pngBytes, err := kimage.EncodePNG(out)
	if err != nil {
		return nil, fmt.Errorf("render: encode diff PNG: %w", err)
	}
	sum := sha256.Sum256(pngBytes)
	total := w * h
	frac := 0.0
	if total > 0 {
		frac = float64(changed) / float64(total)
	}
	return &DiffResult{
		Image:           out,
		PNG:             pngBytes,
		SHA256:          hex.EncodeToString(sum[:]),
		Width:           out.W,
		Height:          out.H,
		ChangedPixels:   changed,
		TotalPixels:     total,
		ChangedFraction: frac,
		MaxChannelDiff:  maxDiff,
	}, nil
}

func absDiffU8(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func blit(dst, src *kimage.RGBA8, ox, oy int) {
	for y := 0; y < src.H; y++ {
		dy := oy + y
		if dy < 0 || dy >= dst.H {
			continue
		}
		for x := 0; x < src.W; x++ {
			dx := ox + x
			if dx < 0 || dx >= dst.W {
				continue
			}
			so := 4 * (y*src.W + x)
			do := 4 * (dy*dst.W + dx)
			dst.Pix[do] = src.Pix[so]
			dst.Pix[do+1] = src.Pix[so+1]
			dst.Pix[do+2] = src.Pix[so+2]
			dst.Pix[do+3] = src.Pix[so+3]
		}
	}
}
