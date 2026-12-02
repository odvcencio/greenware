# Command reference

`greenware` is one static, pure-Go executable. This page lists every command, its flags and its exit status. The examples run against the files in `testdata/tools/`: a test (`cmd/greenware/tools_doc_test.go`) runs each `$ greenware ...` line from the repository root and compares standard output with the text shown. A line may end with `# exit N` when the command exits with a status other than 0. A final `...` line means the real output goes on. Examples change nothing on disk.

## Shared rules

1. A flag can come before or after the operands. `--flag value` and `--flag=value` both work. `--` ends the flags.
2. `--json` makes a command write exactly one JSON value to standard output, with a `schema` key first and the keys in a fixed order. Text for people goes to standard output in plain mode and diagnostics go to standard error.
3. Exit status: 0 success; 1 findings (an error diagnostic, a refused or failed gate, a drift, a conflict); 2 a usage or read error (a bad flag, a missing file, an unknown diagnostic code).
4. `build`, `watch`, `view` and `print` build geometry. `accept` measures existing GLBs and `sockets` lists their attachments.
5. Positions are one-based lines and columns. Byte offsets are zero-based and count UTF-8 bytes.

## greenware verify

`greenware verify <asset.build.json> [--strict] [--json]` reads the published `greenware.build/1` record. It compares each listed GLB's size and SHA-256 with the recorded values. Use `--strict` to flag additional GLBs beside the record. Reports list files in record order.

JSON (`greenware.verify/1`) has `ok`, `files`, `unexpected` and `record_changed`. Each file reports its output, level, name, expected size and SHA-256, and a status. Observed size is included for regular files and the observed digest is included when hashing completes. A missing file, a mismatch, an unreadable artifact, an unlisted GLB in strict mode or a record that changes during the check fails verification.

Exit 0 on a match, 1 for findings or an invalid record, and 2 for usage or read errors that prevent verification. Report JSON is written when verification runs against a parsed record.

## greenware sockets

`greenware sockets <file.glb> [--json]` lists the named attachment frames in the GLB's default scene. If the default is unspecified it uses the first scene. It reports frames in model coordinates in metres, including parent transforms. For rigs, these are the initial node transforms.

JSON (`greenware.sockets/1`) has a `sockets` array ordered by name and node index. Each entry has `name`, `node`, `translation` and `linear` (a row-major 3×3 matrix). `kind` and `joint` appear when present. Repeated names keep separate entries. Exit 0 on success, including an empty list, 1 for invalid GLB or socket data, and 2 for usage and file read errors.

## greenware check

`greenware check <file> [--project DIR] [--geometry-only] [--json]` lists the diagnostics of a file. Exit 0 when there is no error, 1 when there is one.

```text
$ greenware check testdata/tools/post_a.gw
testdata/tools/post_a.gw: ok
```

## greenware fix

`greenware fix <file> [--write] [--code GW-...] [--choose N] [--revision SHA256] [--project DIR] [--json]`

Applies the edits that diagnostics carry. Without `--write` it prints a unified diff and changes nothing.

1. A diagnostic with one edit contributes it.
2. A diagnostic with several alternative edits (for example `deg` or `rad`) contributes none unless `--choose N` names one, numbered from 1. The skipped alternatives are listed on standard error, or under `skipped` in JSON.
3. `--code` limits the fix to a diagnostic code. It can repeat.
4. Edits are chosen in span order. An edit that overlaps an earlier one is skipped, and applied edits are applied from the end of the file backwards.
5. The result is checked again. If it has more errors than the source had, nothing is written and the status is 1 (`refused` in JSON). A fix may show a second fault, so the command repeats up to 8 passes until no edit is left; running it again applies nothing.
6. `--revision` binds the edits to the file's SHA-256 (`input_revision` in the report). If the file differs, the fix is refused.

Exit 0 when the resulting source has no error, 1 when errors remain or the fix is refused, 2 on usage or read errors.

JSON (`greenware.fix/1`): `schema, file, input_revision, output_revision, ok, changed, written, refused, refusal, errors_before, errors_after, applied, skipped, diff`.

```text
$ greenware fix testdata/tools/unit.gw --choose 2
--- a/testdata/tools/unit.gw
+++ b/testdata/tools/unit.gw
@@ -6,7 +6,7 @@
 
 param height : length = 1m in 0.5m..3m
 
-let lift = sin(30) * 1m
+let lift = sin(30deg) * 1m
 
 part unit {
   cylinder {
```

Without `--choose` the two alternatives stay unapplied, so the error remains and the status is 1:

```text
$ greenware fix testdata/tools/unit.gw  # exit 1
```

## greenware diff

`greenware diff <old.gw> <new.gw> [--fail-on breaking|change] [--project DIR] [--json]`

Compares two files by meaning and by name. It reports parameters (type, default, range, runtime or bake), parts (added, removed, renamed, changed), materials, sockets, plugs, mounts, colliders, rig declarations, levels, budgets and outputs. Layout, comments and spelling of a unit (`1200mm` for `1.2m` in a default) are not changes. A part, socket or other entity that disappears while another of the same kind with the same content appears is one `renamed` change.

Breaking changes are marked: a runtime parameter, socket, joint, clip or output removed or renamed; a parameter's type changed, a runtime parameter made a bake parameter, or a parameter's range narrowed. Moves of a socket are reported as a change to its `at` and are not judged against a tolerance.

Changes are sorted by kind (asset, meta, import, parameter, material, part, socket, and so on), then name. Exit 0 unless a gate is requested: `--fail-on breaking` exits 1 when a breaking change is present and `--fail-on change` when there is any change.

JSON (`greenware.diff/1`): `schema, old, new, changed, breaking, fail_on, failed, changes`. A change has `kind, name, change, from, fields, breaking, reason`; each field has `field, old, new`.

```text
$ greenware diff testdata/tools/post_a.gw testdata/tools/post_b.gw
~ param height
    default: 1.2m -> 1.5m
~ param radius  BREAKING
    range: 0.02m..0.1m -> 0.03m..0.1m
+ param slope
- param tint  BREAKING
~ material paint
    base: tint -> #aa3322
~ material wood
    roughness: 0.8 -> 0.9
> part top -> finial
+ part rail
~ socket flag
    part: top -> finial
~ budget
    triangles: 600 -> 800
+ output practice
```

A reformatted copy of the same asset has no change:

```text
$ greenware diff testdata/tools/post_a.gw testdata/tools/post_a_reformatted.gw
no semantic changes
```

A gate turns a breaking change into a failing status:

```text
$ greenware diff testdata/tools/post_a.gw testdata/tools/post_b.gw --fail-on breaking --json  # exit 1
{
  "schema": "greenware.diff/1",
  "old": "testdata/tools/post_a.gw",
  "new": "testdata/tools/post_b.gw",
  "changed": true,
  "breaking": true,
  "fail_on": "breaking",
  "failed": true,
...
```

## greenware describe

`greenware describe <file> [--project DIR] [--json]`

Prints a structured summary: the asset block, parameters (type, unit, default as written and evaluated, range, `bake` or `runtime`), outputs with their levels, the part tree, materials, sockets, plugs, mounts, colliders, rig declarations (skeletons, clips, morphs), tables, budgets and the imports. For each imported data package it lists the contract, the profile and the pin, and each field the source reads with its dimension, its value as written and the meaning the schema gives it (`data` in the JSON). Values come from the source and the evaluated defaults; no geometry is built. Exit 1 when the file has an error diagnostic (the summary is still printed), 2 on a read error.

JSON (`greenware.describe/1`): `schema, file, ok`, then `asset, meta, imports, params, outputs, levels, parts, materials, sockets, plugs, mounts, colliders, rigs, tables, templates, painters, textures, budget, evaluated, unresolved`, then `diagnostics`. Setting values are the source text with layout and comments removed. A part has `body`, the first 12 hex digits of the SHA-256 of its own text.

```text
$ greenware describe testdata/tools/post_a.gw
asset testdata/tools/post_a.gw (Fence post)
  title = "Fence post"
  root = post
  length = m
  angle = deg
  up = y
  forward = -z
parameters (4):
  height : length [m] = 1.2m in 0.5m..2m  bake
  radius : length [m] = 0.04m in 0.02m..0.1m  bake
  cap : switch = on  bake
  tint : color = #aa3322  runtime
outputs (1):
  stadium file=post.glb lods=files levels=[0]
parts:
  post [root] shapes: cylinder shaft
    top [part] shapes: sphere ball
    lid [part] when cap shapes: cylinder disc
materials (2):
  wood = pbr { base = #8b5a2b; roughness = 0.8; metallic = 0 }
  paint = pbr { base = tint; roughness = 0.5; metallic = 0 }
sockets:
  flag on top kind=anchor at=(0,height+cap_height,0)
budget: triangles = 600; draw_calls = 3
```

## greenware ir

`greenware ir <file> [--output NAME] [--project DIR] [--json]`

Dumps the resolved model: every value after evaluation (lengths in metres, angles in radians), for the file's defaults or for one output (a table-driven output is `name[key]`). Without `--json` it prints the model alone, as `resolve.Resolved` marshals it. With `--json` the model sits in an envelope with the schema, the stage (`evaluated`), the output and the diagnostics. A file with an error has no model (`null`) and exits 1. The model is not editable source.

JSON (`greenware.ir/1`): `schema, stage, file, output, ok, model, diagnostics`.

```text
$ greenware ir testdata/tools/post_a.gw --output stadium --json
{
  "schema": "greenware.ir/1",
  "stage": "evaluated",
  "file": "testdata/tools/post_a.gw",
  "output": "stadium",
  "ok": true,
  "model": {
    "output": "stadium",
    "asset": [
      {
        "name": "title",
        "value": "Fence post"
      },
      {
...
```

## greenware init

`greenware init <dir> [--name NAME] [--author TEXT] [--license SPDX] [--dry-run] [--json]`

Creates a project in `<dir>` (made if needed): `greenware.mod`, one example asset `<name>.gw` that passes `check` and `build`, and `greenware.sum`. The name defaults to the directory's name, lower-cased with `-`, `.` and spaces turned into `_`. It never overwrites: if any of the three files exists, nothing is written and the status is 1. It does not guess the artwork's licence: the example has a `meta` block only when both `--author` and `--license` are given. No README is created.

JSON (`greenware.init/1`): `schema, project, edition, dir, files, dry_run, ok, conflicts`; each file has `path, action` (`create`, `would create`, `conflict`, `skip`).

```text
$ greenware init testdata/tools/new_project --name crate --dry-run
would create testdata/tools/new_project/greenware.mod
would create testdata/tools/new_project/crate.gw
would create testdata/tools/new_project/greenware.sum
```

## greenware lock

`greenware lock [<dir>] [--check] [--dry-run] [--json]`

`greenware lock --data <name@N> [<dir>] [--schema-file F --data-file F] [--check] [--dry-run] [--json]`

Writes `greenware.sum` in the project at `<dir>` (default `.`, which needs a `greenware.mod`). The file pins every input by SHA-256, one line per pin, sorted by kind and then name:

```text
compiler greenware 0.1
lib std/finish std sha256:<64 hex digits> -
selena materials/painted_metal.sel project sha256:<64 hex digits> -
source goalpost.gw project sha256:<64 hex digits> CC0-1.0
```

1. `compiler <identity>`: the compiler's generator string, the one it writes into every GLB.
2. `lib <import> std sha256:<digest> <license>`: each embedded standard library file a source imports.
3. `source <path> project sha256:<digest> <license>`: every `.gw` file under the directory (directories that start with `.` are skipped). This includes project imports. The licence is the file's `meta` licence, or `-`.
4. `table <path> project ...` and `selena <path> project ...`: each file that a `table` path or a Selena material `source` names. A missing file, or a path that leaves the project, stops the command with status 1.
5. `data <name@N> contract <id> sha256:<digest>`: each data package a source imports (`import "football/world@1" as world`), with the digest of its canonical schema and data (`docs/reference/data-package.md`). A package that does not load, or whose lock file is missing or stale, stops the command with status 1; repin it first with `greenware lock --data`. After a repin, `greenware lock --check` shows the `data` line as drifted until the project lock is written again.

Fields that hold white space are quoted. The write goes through a temporary file and a rename. `--check` writes nothing and exits 1 when the file is missing or differs; `--dry-run` shows the changes without writing. Changes print as `+` (new pin), `-` (gone) and `~` (changed digest). The format follows the pin lines of the language reference, section 7.2; `solver` lines and the library closure digest are not written yet.

JSON (`greenware.lock/1`): `schema, dir, mode, before_sha256, after_sha256, changes, drift, written, ok`; each change has `kind, name, old, new`.

### lock --data

`greenware lock --data <name@N> [<dir>]` checks one data package and rewrites its lock file, `<dir>/<name>.lock` (`football/world@1` is `football/world.lock`). `<dir>` is the project root and needs a `greenware.mod`. It reads the schema and data file names from the existing lock; `--schema-file` and `--data-file` (project-relative, slash-separated) name them for the first lock of a package or to point it at another data file. It parses both files strictly and checks the data against the schema first, and writes nothing (status 1) when they do not hold together. Then it writes the lock with the new `sha256` pin. This is the only command that changes a pin: a build never does, and never fetches anything. `--check` writes nothing and exits 1 when the lock is missing or its pin is out of date; `--dry-run` shows the change. Changes print as `+` (new lock) or `~` (changed pin). The JSON report has the same fields as the project lock, with one change of kind `data`.

```text
$ greenware lock --data example/world@1 testdata/world --check
testdata/world/example/world.lock: up to date
```

```text
$ greenware lock testdata/tools/proj --dry-run
+ compiler
+ source a.gw
+ source sub/b.gw
testdata/tools/proj/greenware.sum: would be written (3 pins)
```

```text
$ greenware lock testdata/tools/proj --check  # exit 1
+ compiler
+ source a.gw
+ source sub/b.gw
```

## greenware explain

`greenware explain <GW-CODE> [--json]`

Prints the catalogue entry of a diagnostic code: its severity, what it means and what to do, the fixture that makes the compiler report it, and whether it can carry an edit. The code is not case sensitive. An unknown code lists the known ones on standard error and exits 2.

JSON (`greenware.explain/1`): `schema, code, severity, doc, fixture, fix`.

```text
$ greenware explain GW-UNIT
GW-UNIT (error)
Two numbers have dimensions that cannot combine (a length plus an angle), a slot got a number of another dimension, or a trigonometric function got a number with no angle unit. For a bare angle argument the edits offer deg and rad as alternatives.
fixture: testdata/diag/GW-UNIT.gw
fix: a diagnostic of this code can carry an edit (greenware fix)
```

## greenware search

`greenware search <query> [dir] [--kind KIND] [--json]`

Finds names in the `.gw` files under `dir` (default `.`; directories that start with `.` are skipped). A name matches when it contains the query, ignoring case. The names searched are parameters, lets, materials, parts, shapes, sockets, outputs, clips and the other declarations, and the codes of the diagnostics a file reports (kind `diagnostic`). `--kind` keeps one kind. Each result is `path:line:col kind name`, sorted by path, line, column, kind and name. No match is a success (exit 0 with no output). Exit 2 when `dir` is not a directory.

JSON (`greenware.search/1`): `schema, query, dir, kind, files, matches`; each match has `path, line, column, kind, name, parent`.

```text
$ greenware search latch testdata/tools/proj
testdata/tools/proj/a.gw:18:7 param latch_height
testdata/tools/proj/a.gw:24:12 shape latch
```

## greenware trace

`greenware trace <file> <name> [--project DIR] [--json]`

Shows where a parameter, let, material, part or other declaration is used. A use inside a `let` or in a parameter's default or range leads on to the uses of that let, so the trace follows a value to the parts, shapes and outputs that read it. A `set` block of an output counts as a use of the parameter it sets. Each use has its line and column, the declaration it sits in (`in`), the field, and `via`, the chain of lets between the name and the use (empty for a direct use). `reaches` lists the holders that end the chains. Scope is not tracked: a local let or sample variable with the same name counts as a use. Exit 1 when the file declares no such name.

JSON (`greenware.trace/1`): `schema, file, name, definition, uses, reaches`.

```text
$ greenware trace testdata/tools/post_a.gw cap_height
let cap_height  testdata/tools/post_a.gw:19:5
  testdata/tools/post_a.gw:37:16 in shape ball: radius = cap_height
  testdata/tools/post_a.gw:42:25 in socket flag: at = (0, height + cap_height, 0)
```

## greenware edit

`greenware edit <file> [--set path=value] [--insert part=block] [--delete path] [--import path=alias] [--write] [--dry-run] [--force] [--project DIR] [--json]`

Applies targeted tree-sitter edits to a `.gw` file while preserving comments and surrounding formatting. Each `--set` targets `param.<name>`, `let.<name>`, a top-level block field (`asset.*`, `meta.*`, `budget.*`, `material.<name>.*`, `output.<name>.*`), or a nested part/shape field (`part/sub/shape.field`), replacing an existing setting or inserting a new one cleanly inside the block. `--insert` appends a new shape/part/socket/template call inside a part block, `--delete` removes a named block by path, and `--import` idempotently adds a `std/` library import. The edited source is re-checked through the compiler front end before writing; use `--write` to update the file in place, `--dry-run` to preview only, `--force` to write despite errors, and `--project` to specify the project root.

JSON (`greenware.edit/1`): `schema, path, ok, changed, written, edits, diff, diagnostics`.

```text
$ greenware edit testdata/tools/post_a.gw --set param.height=1.8m --dry-run
--- testdata/tools/post_a.gw
+++ testdata/tools/post_a.gw
@@ -11,7 +11,7 @@
   forward = -z
 }
 
-param height : length = 1.2m in 0.5m..2m
+param height : length = 1.8m in 0.5m..2m
 param radius : length = 0.04m in 0.02m..0.1m
 param cap : switch = on
 param tint : color = #aa3322 runtime { doc = "Paint colour" }
```

## greenware diff-glb

`greenware diff-glb <old.glb> <new.glb> [--image FILE.png] [--view VIEW] [--width N] [--height N] [--json]`

Compares two compiled GLB files across triangle/vertex/draw census, bounding boxes, sockets, bidirectional BVH Hausdorff surface distance, and a shared-camera deterministic software render diff. `--image` writes a side-by-side `[OLD | NEW | DIFF]` PNG using `--view`, `--width`, and `--height`.

JSON (`greenware.diff-glb/1`): `schema, old, new, old_census, new_census, hausdorff_m, mean_surface_dist_m, visual_changed_pixels, visual_total_pixels, visual_changed_fraction, diff_image_sha256, socket_changes`.

```text
$ greenware diff-glb dist/field-beacon/amber.glb dist/field-beacon/mint.glb
diff-glb dist/field-beacon/amber.glb -> dist/field-beacon/mint.glb
  bytes:     52692 -> 57200 (+4508)
  triangles: 3540 -> 6452 (+2912)
  vertices:  2693 -> 5087 (+2394)
  draws:     24 -> 52 (+28)
  surface:   hausdorff 0.330000m (old->new 0.115063m, new->old 0.330000m, mean 0.060642m)
  visual:    6811 / 65536 pixels changed (10.39%)
...
```

## greenware fingerprint

`greenware fingerprint <file.glb> [--json]`

Computes a deterministic 64-dimensional pure-Go geometric shape fingerprint and watertight/manifold manufacturability report for any GLB file.

JSON (`greenware.fingerprint/1`): `schema, path, bytes, fingerprint, manufacturability`.

```text
$ greenware fingerprint dist/field-beacon/amber.glb
fingerprint dist/field-beacon/amber.glb (52692 bytes)
  triangles:  3540 (watertight=true, boundary_edges=0, non_manifold=0)
  size:       0.8600m x 1.1840m x 0.8600m (diag 1.6974m)
  area/vol:   5.088819 m^2 / 0.191806 m^3 (sockets=8)
```

## greenware render

`greenware render <file.glb|file.gw> [-o out.png] [--view three-quarter|front|back|left|right|side|top|bottom|sheet] [--mode shaded|normal|depth|wireframe|silhouette] [--width N] [--height N] [--clip NAME] [--time T] [--sockets] [--output NAME] [--level N] [--project DIR] [--json]`

Renders a deterministic PNG preview or 2x2 contact sheet (`--view sheet`) of a compiled GLB or `.gw` source using Greenware's pure-Go CPU rasterizer with no GPU or headless browser dependency.

## greenware mcp

`greenware mcp`

Runs a stdio JSON-RPC 2.0 Model Context Protocol server exposing `greenware_check`, `greenware_build`, `greenware_render`, `greenware_accept`, `greenware_edit`, `greenware_diff_glb`, `greenware_registry`, `greenware_fingerprint`, `greenware_sockets`, `greenware_describe`, and `greenware_explain`.

## greenware print

`greenware print <file> [--output NAME] [--level N] [--scale S] [--out FILE] [--force] [--project DIR] [--json]`

Builds one level of one output as a 3MF file of solid bodies and writes it. `--output` defaults to the first output of the file and `--level` to 0. `--scale` multiplies every dimension (default 1; a 12 m goal post needs a scale below 1 to fit a printer). `--out` defaults to `<name>.3mf` in the current directory, where the name comes from the output's file (`goalpost.3mf`). The command refuses to replace an existing file unless `--force` is given, and exits 2 in that case. The model is in millimetres with +z up. The rules, the notes and the GW-PRINT gate are in `docs/reference/print.md`.

Plain mode prints one line for the file (path, bytes, objects, triangles, SHA-256), then one line per object (name, triangles, closed, volume in cm3, bounds in mm), then the notes: what the file does not carry or check. Exit 0 when the file is written, 1 when a diagnostic is an error (an open or non-manifold shape gives `GW-PRINT` and nothing is written), 2 on a usage or read error or when `--out` exists.

JSON (`greenware.print/1`): `schema, ok, written, output, level, scale, out, bytes, sha256, triangles, objects, notes, diagnostics`. Each object has `name, triangles, closed, volume_cm3, lo_mm, hi_mm`.

This command writes a file, so the test that runs the `$ greenware ...` examples cannot run its example; it is shown without the `$ ` prefix. `cmd/greenware/print_test.go` runs the command instead.

```text
greenware print examples/goalpost/goalpost.gw --output stadium --level 0 --out goalpost.3mf
goalpost.3mf  101981 bytes, 16 objects, 1340 triangles, sha256 2c4f1a0c...
goalpost/post/sweep  316 triangles, closed true, 124821.601 cm3, bounds (-100.00, -1930.00, 0.00) to (100.00, 9.80, 3149.52) mm
...
```

## greenware watch

`greenware watch <file> [--output NAME] [--out-dir DIR | -o DIR] [--project DIR]` builds once, then polls the source and any local inputs read during the build. This includes project imports, JSON tables, and data-package locks, schemas and payloads. A missing import is tracked so creating it can recover the preview. Edit the source or its inputs to retry a rejected build. Cancel with Ctrl+C. Watch defaults to `out/preview` and reports that acceptance and independent validation have not run.

A source or compiler error leaves the previous files untouched. The build record is written last. If publication fails partway, run `greenware verify` on the record to check whether the output set is complete.

```text
greenware watch examples/bollard/bollard.gw
```

## greenware view

`greenware view <file> [--output NAME] [--project DIR]` prints a loopback URL for an interactive preview. Open it in a browser with WebGL. It embeds its viewer and refreshes when the source or a local build input changes. Orbit or zoom in the viewport, choose an output and level, switch camera presets, and select an animation when the GLB has clips. The Download GLB link saves the displayed level.

A rejected edit keeps the last successful model visible and shows the diagnostics. Acceptance and independent validation are separate commands. Stop the preview with Ctrl+C.

Enable **Show sockets** and apply the selection to label attachment points. The overlay follows the selected output and level and refreshes when a source edit builds successfully. On rigged assets, select **Rest pose** to display the initial frames.


## Rigid silhouette acceptance

`outline(front, "ref/main.png", within = 3px)` measures what fraction of the locked reference boundary is within three pixels of the rendered boundary. The CLI resolves the PNG relative to the acceptance file's directory. `{output}` and `{lod}` can appear in its path. Use opaque black for background and opaque white for foreground. The image can be up to 2048 pixels on each side.

Set `schema` to `greenware.outline/1` and `view` to the requested view name in `ref/main.png.view.json`. The sidecar also contains `width` and `height` to match the PNG, and `model_to_eye` and `eye_to_clip` as 16-number column-major matrices. Use the same mask and camera for every level unless the acceptance path explicitly selects another pair. The geometric silhouette uses the active scene and rigid transforms. It supports opaque surfaces and blended surfaces with positive base alpha. A missing mask or camera reports unavailable. Invalid reference files and unsupported mesh or material modes refuse the check. The report includes the SHA-256 of both reference files.

## Material acceptance

Use `material(node).base`, `.alpha`, `.metallic` and `.roughness` to check portable PBR factors on the decoded GLB. See [material checks](go-authoring.md#check-decoded-material-factors) for an example and how mixed or hidden materials are handled.

## Other commands

`greenware build <file> [--output NAME] [--out-dir DIR | -o DIR] [--max-work N] [--accept FILE] [--project DIR] [--runtime-points N] [--geometry-only] [--json]` writes the GLB files and a build record. `greenware fmt <file> [--check] [--write] [--json]` formats a file. `greenware accept <source.gw> <accept.gw> --glb-dir DIR [--json] [--project DIR]` runs an acceptance file on built files; it exits 3 when no check failed but some could not be measured. The acceptance file may import a data package (`import "football/world@1" as world`) and read `world.goal_post.inside_width` in an expect; the lock is found from the project root (`--project`, else the nearest `greenware.mod`), a stale pin or a bad field is a diagnostic in the acceptance file and exits 2 with nothing evaluated, and the report lists the data under `inputs` (see data-package.md). Their exit status is 0 success, 1 an error diagnostic (or an unformatted file under `fmt --check`), 2 a usage or read error.

## greenware version

`greenware version [--json]`, also `greenware --version` and `greenware -v`, says which build of the tool this is. A game that pins the tool in its `go.mod` can print it, so a log says which compiler wrote a file. Exit 0.

Plain mode prints `greenware <version> (<go version>, <os>/<arch>)`. When the binary carries a version control stamp it prints a second line with the revision, and `(modified)` if the tree had uncommitted changes. `<version>` is the generator string that every GLB carries in `asset.generator`.

JSON (`greenware.version/1`): `schema, name, version, vcs_revision, vcs_modified, go, os, arch, module`. `vcs_revision` and `vcs_modified` are `null` when the binary has no stamp (built outside a checkout, or with `-buildvcs=false`). `module` is `{path, version}` of the main module as Go recorded it: `(devel)` for a build in the tree, a pseudo-version or a tag for a binary built through `go tool` or `go install`.

The output changes with the build, so this example is shown without the `$ ` prefix and the test that runs the other examples does not run it. `cmd/greenware/version_test.go` runs the command instead.

```text
greenware version
greenware 0.1 (go1.25.1, linux/amd64)
revision 0de72e7b450f507034099d2c07c2d6e790d97176 (modified)
```

## Flags and usage errors

`greenware help` prints every command's usage. `greenware help <command>` prints that command's lines. A flag that a command does not take stops it with exit status 2 and one line on standard error that names the flag and the help command:

```text
greenware build: unknown flag --foo (see greenware help build)
```

`build` also takes `-o DIR`, the short form of `--out-dir DIR`.
