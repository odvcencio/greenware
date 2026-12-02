package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/render"
	"m31labs.dev/greenware/units"
)

const renderUsage = "  greenware render <file.glb|file.gw> [-o out.png] [--view three-quarter|front|back|left|right|side|top|bottom|sheet] [--mode shaded|normal|depth|wireframe|silhouette] [--width N] [--height N] [--clip NAME] [--time T] [--sockets] [--output NAME] [--level N] [--project DIR] [--json]\n"

func runRender(args []string, stdout, stderr io.Writer) int {
	var file, outPNG, viewStr, modeStr, clip, timeStr, outputName, project string
	width, height, level := 512, 512, 0
	showSockets, asJSON := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			if file != "" {
				return usageFailure(stderr, "render", fmt.Errorf("unexpected argument %q", a), "usage:\n"+renderUsage)
			}
			file = a
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		takes := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag --%s needs a value", name)
			}
			i++
			return args[i], nil
		}
		var err error
		switch name {
		case "o", "out":
			outPNG, err = takes()
		case "view":
			viewStr, err = takes()
		case "mode":
			modeStr, err = takes()
		case "width":
			var v string
			if v, err = takes(); err == nil {
				width, err = strconv.Atoi(v)
			}
		case "height":
			var v string
			if v, err = takes(); err == nil {
				height, err = strconv.Atoi(v)
			}
		case "clip":
			clip, err = takes()
		case "time":
			timeStr, err = takes()
		case "output":
			outputName, err = takes()
		case "level":
			var v string
			if v, err = takes(); err == nil {
				level, err = strconv.Atoi(v)
			}
		case "project":
			project, err = takes()
		case "sockets":
			showSockets = true
		case "json":
			asJSON = true
		default:
			flag, _, _ := strings.Cut(a, "=")
			return usageFailure(stderr, "render", &unknownFlag{flag}, "usage:\n"+renderUsage)
		}
		if err != nil {
			return usageFailure(stderr, "render", err, "usage:\n"+renderUsage)
		}
	}
	if file == "" {
		return usageFailure(stderr, "render", fmt.Errorf("a .glb or .gw file is needed"), "usage:\n"+renderUsage)
	}
	view, err := render.ParseView(viewStr)
	if err != nil {
		return usageFailure(stderr, "render", err, "usage:\n"+renderUsage)
	}
	mode, err := render.ParseMode(modeStr)
	if err != nil {
		return usageFailure(stderr, "render", err, "usage:\n"+renderUsage)
	}
	var clipTime float64
	if timeStr != "" {
		if u, uerr := units.ParseNumber(timeStr); uerr == nil && u.Kind == units.KNumber {
			clipTime = u.Num
		} else if f, ferr := strconv.ParseFloat(timeStr, 64); ferr == nil {
			clipTime = f
		} else {
			return usageFailure(stderr, "render", fmt.Errorf("invalid --time %q", timeStr), "usage:\n"+renderUsage)
		}
	}

	var glb []byte
	if strings.EqualFold(filepath.Ext(file), ".gw") {
		src, rerr := os.ReadFile(file)
		if rerr != nil {
			fmt.Fprintf(stderr, "greenware render: %v\n", rerr)
			return 2
		}
		f, ds, loc := front(file, project, src, false)
		prod, _, ds := buildChecked(f, ds, outputName, compiler.Options{})
		if prod == nil || diag.HasErrors(ds) {
			printText(stderr, file, ds, loc)
			return 1
		}
		var picked *compiler.File
		for _, op := range prod.Outputs {
			for _, fl := range op.Files {
				if fl.Level == level {
					picked = fl
					break
				}
			}
			if picked != nil {
				break
			}
		}
		if picked == nil {
			fmt.Fprintf(stderr, "greenware render: %s produced no LOD %d file\n", file, level)
			return 1
		}
		glb = picked.GLB
	} else {
		var rerr error
		glb, rerr = os.ReadFile(file)
		if rerr != nil {
			fmt.Fprintf(stderr, "greenware render: %v\n", rerr)
			return 2
		}
	}

	res, err := render.RenderGLB(glb, render.Options{
		Width:       width,
		Height:      height,
		View:        view,
		Mode:        mode,
		Clip:        clip,
		Time:        clipTime,
		ShowSockets: showSockets,
	})
	if err != nil {
		fmt.Fprintf(stderr, "greenware render: %v\n", err)
		return 1
	}

	if outPNG == "" {
		stem := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
		outPNG = fmt.Sprintf("%s-%s-%s.png", stem, view, mode)
	}
	if err := os.WriteFile(outPNG, res.PNG, 0o644); err != nil {
		fmt.Fprintf(stderr, "greenware render: %v\n", err)
		return 2
	}

	if asJSON {
		writeJSON(stdout, struct {
			Schema string `json:"schema"`
			File   string `json:"file"`
			OutPNG string `json:"out_png"`
			Bytes  int    `json:"bytes"`
			*render.Result
		}{"greenware.render/1", file, outPNG, len(res.PNG), res})
		return 0
	}
	fmt.Fprintf(stdout, "%s  %dx%d %s/%s (%d tris, %d px, %d bytes, sha256 %s)\n",
		outPNG, res.Width, res.Height, res.View, res.Mode, res.TrianglesDrawn, res.CoveredPixels, len(res.PNG), res.SHA256[:12])
	return 0
}
