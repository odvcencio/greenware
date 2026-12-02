package tools

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/units"
)

// ScalarDelta describes a numeric change to a scalar expression (preserving
// existing parametric dependencies like `thickness + 0.072m` whenever possible).
type ScalarDelta struct {
	Old  float64 // prior evaluated value in SI (metres or degrees for angles)
	New  float64 // target value in SI (metres or degrees for angles)
	Unit string  // preferred formatting unit when emitting a literal ("m", "deg", "")
}

// applyNonOverlappingPatches validates that no two bytePatches overlap and
// applies them in strictly descending byte order against one source buffer
// (zero UTF-8 byte-offset drift).
func applyNonOverlappingPatches(src []byte, patches []bytePatch) ([]byte, error) {
	if len(patches) == 0 {
		return append([]byte(nil), src...), nil
	}
	sorted := append([]bytePatch(nil), patches...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].start != sorted[j].start {
			return sorted[i].start > sorted[j].start
		}
		return sorted[i].end > sorted[j].end
	})
	for i := 0; i+1 < len(sorted); i++ {
		hi := sorted[i]
		lo := sorted[i+1]
		if lo.end > hi.start {
			return nil, fmt.Errorf("overlapping edit spans [%d,%d) and [%d,%d)", lo.start, lo.end, hi.start, hi.end)
		}
	}
	cur := append([]byte(nil), src...)
	for _, p := range sorted {
		if p.start < 0 || p.end < p.start || p.end > len(cur) {
			return nil, fmt.Errorf("patch span [%d,%d) out of range [0,%d]", p.start, p.end, len(cur))
		}
		next := make([]byte, 0, len(cur)-(p.end-p.start)+len(p.text))
		next = append(next, cur[:p.start]...)
		next = append(next, p.text...)
		next = append(next, cur[p.end:]...)
		cur = next
	}
	return cur, nil
}

// DeleteSpan surgically removes the exact CST declaration, block, or template
// call row whose span equals [start, end], preserving surrounding comments and
// untouched sibling blocks/calls.
func DeleteSpan(src []byte, start, end int) ([]byte, error) {
	if start < 0 || end <= start || end > len(src) {
		return nil, fmt.Errorf("invalid delete span [%d,%d)", start, end)
	}
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, fmt.Errorf("source has syntax errors before DeleteSpan")
	}
	node := findNodeByExactSpan(tree.Root(), start, end)
	if node == nil {
		return nil, fmt.Errorf("no AST/CST node matches exact span [%d,%d)", start, end)
	}
	switch node.Kind() {
	case "block", "part_decl", "row", "material_decl", "param_decl", "let_decl", "setting", "when_block":
	default:
		return nil, fmt.Errorf("span [%d,%d) points to non-deletable node %q", start, end, node.Kind())
	}
	delStart, delEnd := expandLineSpan(src, node.Span().Start, node.Span().End)
	return applyNonOverlappingPatches(src, []bytePatch{{start: delStart, end: delEnd, text: ""}})
}

// EditSpanField sets or inserts fieldName = newVal inside the exact block or
// part_decl at [start, end] without name-based disambiguation.
func EditSpanField(src []byte, start, end int, fieldName, newVal string) ([]byte, EditOp, error) {
	if start < 0 || end <= start || end > len(src) {
		return nil, EditOp{}, fmt.Errorf("invalid edit span [%d,%d)", start, end)
	}
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, EditOp{}, fmt.Errorf("source has syntax errors before EditSpanField")
	}
	node := findNodeByExactSpan(tree.Root(), start, end)
	if node == nil {
		return nil, EditOp{}, fmt.Errorf("no CST node matches span [%d,%d)", start, end)
	}
	body := node.Field("body")
	if body == nil {
		body = findFirstBody(node)
	}
	if body == nil {
		return nil, EditOp{}, fmt.Errorf("node %q at [%d,%d) has no body", node.Kind(), start, end)
	}
	patch, op, err := patchBodySetting(body, src, fmt.Sprintf("@span:%d:%d.%s", start, end, fieldName), fieldName, newVal)
	if err != nil {
		return nil, EditOp{}, err
	}
	out, err := applyNonOverlappingPatches(src, []bytePatch{patch})
	return out, op, err
}

// ApplyVec3Delta updates a 3-tuple setting (such as `at = (x, y, z)`) while
// preserving parametric expressions (`thickness + 0.072m` -> `thickness + 0.102m`),
// untouched axes, and inline comments byte-for-byte.
func ApplyVec3Delta(src []byte, targetPath string, spanStart, spanEnd int, fieldName string, oldVal, newVal [3]float64, unit string) ([]byte, []EditOp, error) {
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, nil, fmt.Errorf("source has syntax errors before ApplyVec3Delta")
	}
	var body *lang.Node
	if spanEnd > spanStart && spanStart >= 0 && spanEnd <= len(src) {
		if nd := findNodeByExactSpan(tree.Root(), spanStart, spanEnd); nd != nil {
			body = nd.Field("body")
			if body == nil {
				body = findFirstBody(nd)
			}
		}
	}
	if body == nil && targetPath != "" {
		var segs []string
		if strings.Contains(targetPath, "/") {
			segs = strings.Split(targetPath, "/")
		} else {
			segs = strings.Split(targetPath, ".")
		}
		var err error
		body, err = findTargetBody(tree.Root(), segs)
		if err != nil {
			return nil, nil, fmt.Errorf("vec3 delta %q: %w", targetPath, err)
		}
	}
	if body == nil {
		return nil, nil, fmt.Errorf("target block not found for %q [%d,%d)", targetPath, spanStart, spanEnd)
	}

	// Find existing setting in body.
	var settingVal *lang.Node
	for _, ch := range body.Children() {
		if ch.Kind() == "setting" && ch.Field("name") != nil && ch.Field("name").Text() == fieldName {
			settingVal = ch.Field("value")
			break
		}
	}
	if settingVal == nil {
		// Setting absent: insert fresh tuple.
		formatted := fmt.Sprintf("(%s, %s, %s)", formatScalarUnit(newVal[0], unit), formatScalarUnit(newVal[1], unit), formatScalarUnit(newVal[2], unit))
		patch, op, err := patchBodySetting(body, src, targetPath+"."+fieldName, fieldName, formatted)
		if err != nil {
			return nil, nil, err
		}
		out, err := applyNonOverlappingPatches(src, []bytePatch{patch})
		return out, []EditOp{op}, err
	}

	assetScale := detectAssetLengthScale(tree)
	angleScale := detectAssetAngleDegScale(tree)
	patchTuple := func(tup *lang.Node, isAffineRHS bool, sign float64) ([]byte, []EditOp, error, bool) {
		elems := tupleElements(tup)
		if len(elems) != 3 {
			return nil, nil, nil, false
		}
		var patches []bytePatch
		var ops []EditOp
		axisNames := [3]string{"x", "y", "z"}
		for k := 0; k < 3; k++ {
			delta := newVal[k] - oldVal[k]
			if math.Abs(delta) < 1e-7 {
				continue
			}
			// When patching a standalone tuple `at = (x, y, z)`, oldVal/newVal
			// are the element values directly. When patching the RHS offset of
			// `expr + (a, b, c)` or `expr - (a, b, c)`, apply `sign * delta` to
			// the existing offset term instead of overwriting with absolute coords.
			effOld, effNew := oldVal[k], newVal[k]
			if isAffineRHS {
				signedDelta := sign * delta
				effOld, effNew = 0, signedDelta
				if curLit, ok := parseNumericLiteralSI(elems[k], unit, assetScale, angleScale); ok {
					effOld = curLit
					effNew = curLit + signedDelta
				}
			}
			p, op, changed := computeScalarDeltaPatch(elems[k], src, fmt.Sprintf("%s.%s.%s", targetPath, fieldName, axisNames[k]), ScalarDelta{
				Old:  effOld,
				New:  effNew,
				Unit: unit,
			}, assetScale, angleScale)
			if changed {
				patches = append(patches, p)
				ops = append(ops, op)
			}
		}
		if len(patches) == 0 {
			return append([]byte(nil), src...), nil, nil, true
		}
		out, err := applyNonOverlappingPatches(src, patches)
		return out, ops, err, true
	}

	if settingVal.Kind() == "tuple" {
		if out, ops, err, ok := patchTuple(settingVal, false, 1.0); ok {
			return out, ops, err
		}
	}

	// Preserve affine vector expressions of the form `<expr> + (a, b, c)` or `<expr> - (a, b, c)`.
	if settingVal.Kind() == "binary_expr" {
		opNode := settingVal.Field("operator")
		rightNode := settingVal.Field("right")
		if opNode != nil && rightNode != nil && rightNode.Kind() == "tuple" && (opNode.Text() == "+" || opNode.Text() == "-") {
			sgn := 1.0
			if opNode.Text() == "-" {
				sgn = -1.0
			}
			if out, ops, err, ok := patchTuple(rightNode, true, sgn); ok {
				return out, ops, err
			}
		}
	}

	// Non-literal vector expression (e.g. `at = anchor_pos`): preserve the
	// controlling parametric expression by appending a typed tuple delta!
	dx, dy, dz := newVal[0]-oldVal[0], newVal[1]-oldVal[1], newVal[2]-oldVal[2]
	if math.Abs(dx) < 1e-7 && math.Abs(dy) < 1e-7 && math.Abs(dz) < 1e-7 {
		return append([]byte(nil), src...), nil, nil
	}
	origExpr := strings.TrimSpace(settingVal.Text())
	deltaTuple := fmt.Sprintf("(%s, %s, %s)", formatScalarUnit(dx, unit), formatScalarUnit(dy, unit), formatScalarUnit(dz, unit))
	formatted := fmt.Sprintf("(%s) + %s", origExpr, deltaTuple)
	patch := bytePatch{start: settingVal.Span().Start, end: settingVal.Span().End, text: formatted}
	out, err := applyNonOverlappingPatches(src, []bytePatch{patch})
	return out, []EditOp{{Path: targetPath + "." + fieldName, Value: formatted, Action: "replace", Old: origExpr}}, err
}

// EditTemplateCallArgsDelta surgically updates named scalar arguments (e.g. x, y, z)
// on the exact template call `row` node at [callStart, callEnd], preserving
// expressions, untouched arguments, and sibling calls.
func EditTemplateCallArgsDelta(src []byte, callStart, callEnd int, deltas map[string]ScalarDelta) ([]byte, []EditOp, error) {
	if callStart < 0 || callEnd <= callStart || callEnd > len(src) {
		return nil, nil, fmt.Errorf("invalid template call span [%d,%d)", callStart, callEnd)
	}
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, nil, fmt.Errorf("source has syntax errors before EditTemplateCallArgsDelta")
	}
	callNode := findNodeByExactSpan(tree.Root(), callStart, callEnd)
	if callNode == nil || callNode.Kind() != "row" {
		return nil, nil, fmt.Errorf("no template call row at exact span [%d,%d)", callStart, callEnd)
	}

	// Deterministic argument key order.
	keys := make([]string, 0, len(deltas))
	for k := range deltas {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	existingArgs := map[string]*lang.Node{}
	argCount := 0
	for _, ch := range callNode.Children() {
		if ch.Kind() == "argument" {
			argCount++
			if nm := ch.Field("name"); nm != nil {
				existingArgs[nm.Text()] = ch
			}
		}
	}

	assetScale := detectAssetLengthScale(tree)
	angleScale := detectAssetAngleDegScale(tree)
	var patches []bytePatch
	var ops []EditOp
	var inserts []string

	for _, k := range keys {
		d := deltas[k]
		if math.Abs(d.New-d.Old) < 1e-7 {
			continue
		}
		if argNode, ok := existingArgs[k]; ok {
			valNode := argNode.Field("value")
			if valNode == nil {
				continue
			}
			p, op, changed := computeScalarDeltaPatch(valNode, src, fmt.Sprintf("@call:%d:%d.%s", callStart, callEnd, k), d, assetScale, angleScale)
			if changed {
				patches = append(patches, p)
				ops = append(ops, op)
			}
		} else {
			formatted := formatScalarUnit(d.New, d.Unit)
			inserts = append(inserts, fmt.Sprintf("%s = %s", k, formatted))
			ops = append(ops, EditOp{Path: fmt.Sprintf("@call:%d:%d.%s", callStart, callEnd, k), Value: formatted, Action: "insert"})
		}
	}

	if len(inserts) > 0 {
		// Insert before the closing ')' of the template call row.
		closeParen := callNode.Span().End - 1
		for closeParen > callNode.Span().Start && src[closeParen] != ')' {
			closeParen--
		}
		if src[closeParen] != ')' {
			return nil, nil, fmt.Errorf("template call at [%d,%d) has no closing ')'", callStart, callEnd)
		}
		sep := ""
		if argCount > 0 {
			sep = ", "
		}
		patches = append(patches, bytePatch{
			start: closeParen,
			end:   closeParen,
			text:  sep + strings.Join(inserts, ", "),
		})
	}

	if len(patches) == 0 {
		return append([]byte(nil), src...), nil, nil
	}
	out, err := applyNonOverlappingPatches(src, patches)
	return out, ops, err
}

// computeScalarDeltaPatch computes a lossless byte patch for a single scalar
// expression node:
//   - If unchanged (|New-Old| < 1e-6): returns changed=false (0 bytes touched).
//   - If `lhs + constLit` or `lhs - constLit`: patches ONLY the constant term,
//     preserving `lhs` (e.g. `thickness + 0.072m` -> `thickness + 0.102m`).
//   - If plain numeric literal (optional unary minus): replaces the literal.
//   - If bare symbolic expression (e.g. `thickness`): appends `+ delta` / `- delta`
//     so the parametric relationship is STILL preserved!
func computeScalarDeltaPatch(expr *lang.Node, src []byte, path string, d ScalarDelta, assetScale, angleScale float64) (bytePatch, EditOp, bool) {
	delta := d.New - d.Old
	if math.Abs(delta) < 1e-7 {
		return bytePatch{}, EditOp{}, false
	}

	// 1. Plain numeric literal (e.g. `0`, `0.072m`, `-0.05m`, or bare `2` in a mm/rad asset).
	if _, ok := parseNumericLiteralSI(expr, d.Unit, assetScale, angleScale); ok {
		rep := formatScalarUnit(d.New, d.Unit)
		return bytePatch{start: expr.Span().Start, end: expr.Span().End, text: rep},
			EditOp{Path: path, Value: rep, Action: "replace", Old: expr.Text()}, true
	}

	// 2. Affine binary expression `<expr> + <const>` or `<expr> - <const>`.
	if expr.Kind() == "binary_expr" {
		opNode := expr.Field("operator")
		rightNode := expr.Field("right")
		if opNode != nil && rightNode != nil && (opNode.Text() == "+" || opNode.Text() == "-") {
			if rhsVal, ok := parseNumericLiteralSI(rightNode, d.Unit, assetScale, angleScale); ok {
				signed := rhsVal
				if opNode.Text() == "-" {
					signed = -rhsVal
				}
				updated := signed + delta
				var replacement string
				if math.Abs(updated) < 1e-6 {
					// Offset cancelled out cleanly: keep `+ 0m` or remove? Remove trailing ` + const` cleanly!
					leftNode := expr.Field("left")
					if leftNode != nil {
						return bytePatch{start: leftNode.Span().End, end: rightNode.Span().End, text: ""},
							EditOp{Path: path, Value: leftNode.Text(), Action: "replace", Old: expr.Text()}, true
					}
				}
				if updated >= 0 {
					replacement = "+ " + formatScalarUnit(updated, d.Unit)
				} else {
					replacement = "- " + formatScalarUnit(-updated, d.Unit)
				}
				return bytePatch{start: opNode.Span().Start, end: rightNode.Span().End, text: replacement},
					EditOp{Path: path, Value: replacement, Action: "replace", Old: string(src[opNode.Span().Start:rightNode.Span().End])}, true
			}
		}
	}

	// 3. Bare symbolic expression (e.g. `thickness` or `width / 2`): preserve it
	//    by appending `+ delta` or `- (-delta)`.
	var suffix string
	if delta >= 0 {
		suffix = " + " + formatScalarUnit(delta, d.Unit)
	} else {
		suffix = " - " + formatScalarUnit(-delta, d.Unit)
	}
	return bytePatch{start: expr.Span().End, end: expr.Span().End, text: suffix},
		EditOp{Path: path, Value: expr.Text() + suffix, Action: "replace", Old: expr.Text()}, true
}

// parseNumericLiteralSI parses a numeric literal (with optional unary +/- and
// optional unit suffix) into SI metres (defaultUnit == "m") or degrees
// (defaultUnit == "deg"), honoring asset-declared default length & angle units.
func parseNumericLiteralSI(n *lang.Node, defaultUnit string, assetLengthScale, assetAngleDegScale float64) (float64, bool) {
	if n == nil {
		return 0, false
	}
	sign := 1.0
	cur := n
	if cur.Kind() == "unary_expr" {
		op := cur.Field("operator")
		if op == nil || (op.Text() != "-" && op.Text() != "+") {
			return 0, false
		}
		if op.Text() == "-" {
			sign = -1.0
		}
		cur = cur.Field("operand")
	}
	if cur == nil {
		return 0, false
	}
	raw := strings.TrimSpace(cur.Text())
	if raw == "" {
		return 0, false
	}
	// Separate numeric prefix from optional unit suffix.
	idx := 0
	for idx < len(raw) && (raw[idx] >= '0' && raw[idx] <= '9' || raw[idx] == '.' || raw[idx] == 'e' || raw[idx] == 'E' || (idx > 0 && (raw[idx-1] == 'e' || raw[idx-1] == 'E') && (raw[idx] == '+' || raw[idx] == '-'))) {
		idx++
	}
	if idx == 0 {
		return 0, false
	}
	num, err := strconv.ParseFloat(raw[:idx], 64)
	if err != nil {
		return 0, false
	}
	u := strings.TrimSpace(raw[idx:])
	if u == "" {
		if defaultUnit == "m" && assetLengthScale > 0 {
			return float64(sign * float64(num*assetLengthScale)), true
		}
		if defaultUnit == "deg" && assetAngleDegScale > 0 {
			return float64(sign * float64(num*assetAngleDegScale)), true
		}
		return float64(sign * num), true
	}
	if sc, ok := units.LengthUnit(u); ok {
		return float64(sign * float64(num*sc)), true
	}
	if u == "deg" {
		return float64(sign * num), true
	}
	if u == "rad" && defaultUnit == "deg" {
		return float64(sign * float64(num*(180.0/math.Pi))), true
	}
	return 0, false
}

func detectAssetAngleDegScale(tree *lang.Tree) float64 {
	if tree == nil || tree.Root() == nil {
		return 1.0
	}
	for _, ch := range tree.Root().Children() {
		if ch.Kind() == "asset_decl" || (ch.Kind() == "block" && ch.Field("kind") != nil && ch.Field("kind").Text() == "asset") {
			body := ch.Field("body")
			if body == nil {
				body = ch
			}
			for _, f := range body.Children() {
				if f.Kind() == "field" {
					nm := f.Field("name")
					val := f.Field("value")
					if nm != nil && val != nil && strings.TrimSpace(nm.Text()) == "angle" {
						if strings.TrimSpace(val.Text()) == "rad" {
							return 180.0 / math.Pi
						}
						return 1.0
					}
				}
			}
		}
	}
	return 1.0
}

func detectAssetLengthScale(tree *lang.Tree) float64 {
	if tree == nil || tree.Root() == nil {
		return 1.0
	}
	for _, ch := range tree.Root().Children() {
		if ch.Kind() == "asset_decl" || (ch.Kind() == "block" && ch.Field("kind") != nil && ch.Field("kind").Text() == "asset") {
			body := ch.Field("body")
			if body == nil {
				body = ch
			}
			for _, f := range body.Children() {
				if f.Kind() == "field" {
					nm := f.Field("name")
					val := f.Field("value")
					if nm != nil && val != nil && strings.TrimSpace(nm.Text()) == "length" {
						if sc, ok := units.LengthUnit(strings.TrimSpace(val.Text())); ok {
							return sc
						}
					}
				}
			}
		}
	}
	return 1.0
}

func formatScalarUnit(v float64, unit string) string {
	if math.Abs(v) < 1e-7 {
		if unit == "" {
			return "0"
		}
		return "0" + unit
	}
	s := strconv.FormatFloat(v, 'f', 6, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "-0" || s == "" {
		s = "0"
	}
	return s + unit
}

func tupleElements(tup *lang.Node) []*lang.Node {
	var out []*lang.Node
	for _, ch := range tup.Children() {
		if !ch.IsNamed() || ch.Kind() == "comment" {
			continue
		}
		out = append(out, ch)
	}
	return out
}

func findNodeByExactSpan(n *lang.Node, start, end int) *lang.Node {
	if n == nil {
		return nil
	}
	sp := n.Span()
	if sp.End < start || sp.Start > end {
		return nil
	}
	// Prefer the most specific named node matching exact [start, end].
	for _, ch := range n.Children() {
		if ch.Span().Start <= start && ch.Span().End >= end {
			if found := findNodeByExactSpan(ch, start, end); found != nil {
				return found
			}
		}
	}
	if n.IsNamed() && sp.Start == start && sp.End == end {
		return n
	}
	return nil
}

func patchBodySetting(body *lang.Node, src []byte, path, fieldName, val string) (bytePatch, EditOp, error) {
	for _, ch := range body.Children() {
		if ch.Kind() == "setting" && ch.Field("name") != nil && ch.Field("name").Text() == fieldName {
			v := ch.Field("value")
			if v == nil {
				continue
			}
			return bytePatch{start: v.Span().Start, end: v.Span().End, text: val},
				EditOp{Path: path, Value: val, Action: "replace", Old: v.Text()}, nil
		}
	}
	closePos := body.Span().End - 1
	if closePos < body.Span().Start || src[closePos] != '}' {
		return bytePatch{}, EditOp{}, fmt.Errorf("target block for %q has unexpected closing delimiter", path)
	}
	indent := detectBodyIndent(src, body)
	prefix := ""
	if closePos > 0 && src[closePos-1] != '\n' {
		prefix = "\n"
	}
	lineStart := closePos
	for lineStart > body.Span().Start && (src[lineStart-1] == ' ' || src[lineStart-1] == '\t') {
		lineStart--
	}
	ins := prefix + indent + fieldName + " = " + val + "\n"
	return bytePatch{start: lineStart, end: lineStart, text: ins},
		EditOp{Path: path, Value: val, Action: "insert"}, nil
}

func expandLineSpan(src []byte, start, end int) (int, int) {
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t') {
		start--
	}
	if end < len(src) && src[end] == '\r' {
		end++
	}
	if end < len(src) && src[end] == '\n' {
		end++
	}
	return start, end
}
