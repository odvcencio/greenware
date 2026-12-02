package accept

import (
	"bytes"
	"encoding/json"

	"m31labs.dev/greenware/datapkg"
	"m31labs.dev/greenware/diag"
)

// Schema names the layout of the JSON that Report.JSON writes.
const Schema = "greenware.accept/1"

// CodeAccept is the diagnostic code of a failed, refused or unavailable
// expectation. The catalogue in package diag holds it.
const CodeAccept = diag.CodeAccept

// Verdict is the result of one expect at one output and level.
type Verdict string

const (
	// Pass: the condition held.
	Pass Verdict = "pass"
	// Fail: the condition was false, or a level's file was missing.
	Fail Verdict = "fail"
	// Refused: a measurement could not be taken (a ray missed, a node was
	// absent, an expression was ill-typed). The spec treats a failed
	// measurement as a failed expectation, so Refused counts as a failure.
	Refused Verdict = "refused"
	// Unavailable: this evaluator cannot take the measurement at all (for
	// example outline, which needs a reference mask). It never counts as a
	// pass and it has its own exit status.
	Unavailable Verdict = "unavailable"
)

// Measure is one number or fact read from the decoded mesh while evaluating an
// expect. Value is text with the unit ("5.64m", "true", "12 edges"). Number is
// set for numeric values, in metres or plain units, with nine significant
// digits.
type Measure struct {
	Name   string      `json:"name"`
	Value  string      `json:"value"`
	Number json.Number `json:"number,omitempty"`
}

// Span is a half-open byte range of the acceptance source.
type Span struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Witness carries typed 3D geometric provenance for CAD assertions (clearance,
// interference, min_wall_thickness, overhang_area, socket_aligned, com_margin)
// so Studio, Recall, and the parametric repair solver share one exact model.
type Witness struct {
	Kind         string      `json:"kind"`
	PartA        string      `json:"part_a,omitempty"`
	PartB        string      `json:"part_b,omitempty"`
	PointA       *[3]float64 `json:"point_a,omitempty"`
	PointB       *[3]float64 `json:"point_b,omitempty"`
	Measured     float64     `json:"measured"`
	Threshold    *float64    `json:"threshold,omitempty"`
	Op           string      `json:"op,omitempty"`
	Margin       *float64    `json:"margin,omitempty"`
	Units        string      `json:"units,omitempty"`
	Valid        bool        `json:"valid"`
	Sampled      bool        `json:"sampled,omitempty"`
	Conservative bool        `json:"conservative,omitempty"`
}

// ReferenceInput records an external reference file (e.g. outline mask + view
// camera JSON) read during acceptance so dependency hashes and preview->apply
// conflict checks can detect edits to external reference assets.
type ReferenceInput struct {
	Path       string `json:"path"`
	MaskSHA256 string `json:"mask_sha256,omitempty"`
	ViewSHA256 string `json:"view_sha256,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ExpectationKey returns the stable deterministic identity of an expectation
// across candidate builds of the same pinned `.accept.gw` contract.
func ExpectationKey(block, output string, lod int, sp Span) string {
	return block + "/" + output + "/lod" + strconvItoa(lod) + "/" + strconvItoa(sp.Start) + ":" + strconvItoa(sp.End)
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ExpectReport is the result of one expect at one output and level.
type ExpectReport struct {
	ID      string   `json:"id,omitempty"`
	Span    Span     `json:"span"`
	Message string   `json:"message"`
	Verdict Verdict  `json:"verdict"`
	Detail  string   `json:"detail,omitempty"`
	// Code is the diagnostic code of a refusal that has its own, GW-UNIT; it is
	// empty otherwise and the diagnostic is GW-ACCEPT.
	Code     string    `json:"code,omitempty"`
	Measures []Measure `json:"measures"`
	Witness  *Witness  `json:"witness,omitempty"`
}

// LevelReport holds the expects of one output at one level. Problem is set
// instead of Expects when the level's decoded file is not available.
type LevelReport struct {
	Block            string         `json:"block,omitempty"`
	Output           string         `json:"output"`
	LOD              int            `json:"lod"`
	File             string         `json:"file,omitempty"`
	LODError         json.Number    `json:"lod_error,omitempty"`
	Distance         json.Number    `json:"distance,omitempty"`
	Problem          string         `json:"problem,omitempty"`
	FailureImage     string         `json:"failure_image,omitempty"`
	FailureImageSHA  string         `json:"failure_image_sha256,omitempty"`
	Expects          []ExpectReport `json:"expects"`
}

// Totals counts verdicts. Missing counts levels with no usable file.
type Totals struct {
	Pass        int `json:"pass"`
	Fail        int `json:"fail"`
	Refused     int `json:"refused"`
	Unavailable int `json:"unavailable"`
	Missing     int `json:"missing"`
}

// Report is the outcome of one acceptance document.
type Report struct {
	Schema string `json:"schema"`
	Accept string `json:"accept"`
	Of     string `json:"of,omitempty"`
	// Inputs lists the data packages the acceptance file imported and read:
	// contract, profile and sha256 as a build records them. Absent when the
	// file imports none.
	Inputs []datapkg.Input `json:"inputs,omitempty"`
	// ReferenceInputs lists external files (e.g. outline masks/cameras) read
	// during evaluation so callers can pin all contract dependencies.
	ReferenceInputs []ReferenceInput `json:"reference_inputs,omitempty"`
	Totals          Totals           `json:"totals"`
	Levels          []LevelReport    `json:"levels"`
}

func (r *Report) tally() {
	r.Totals = Totals{}
	for _, l := range r.Levels {
		if l.Problem != "" {
			r.Totals.Missing++
		}
		for _, e := range l.Expects {
			switch e.Verdict {
			case Pass:
				r.Totals.Pass++
			case Fail:
				r.Totals.Fail++
			case Refused:
				r.Totals.Refused++
			case Unavailable:
				r.Totals.Unavailable++
			}
		}
	}
}

// ExitCode is 0 when every expect passed, 1 when any failed, was refused or
// had no file, 3 when none failed but some were unavailable.
func (r *Report) ExitCode() int {
	t := r.Totals
	switch {
	case t.Fail > 0 || t.Refused > 0 || t.Missing > 0:
		return 1
	case t.Unavailable > 0:
		return 3
	}
	return 0
}

// JSON encodes the report with a fixed key order (struct order), two-space
// indent and a trailing newline. The same report gives the same bytes.
func (r *Report) JSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func newDiag(sev diag.Severity, sp Span, msg string) diag.Diagnostic {
	return newCodeDiag(CodeAccept, sev, sp, msg)
}

func newCodeDiag(code string, sev diag.Severity, sp Span, msg string) diag.Diagnostic {
	d := diag.New(code, diag.Span{Start: sp.Start, End: sp.End}, "%s", msg)
	d.Severity = sev // the code is an error; an expect that cannot be measured is a warning
	return d
}

func jsonNum(x float64) json.Number { return json.Number(fmtNum(x)) }
