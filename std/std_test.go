package std

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// finishDigest pins std/finish. Editing finish.gw changes every product that
// imports it, so the edit must change this line on purpose, in a reviewed
// commit. The build's input hash records the same digest.
const finishDigest = "09bc7367a35a3f76a2d01d7945f314c634041c204f1b5efcb380b62d0b3e661c"

func TestFinishIsPinned(t *testing.T) {
	d, ok := Digest("std/finish")
	if !ok || d != finishDigest {
		t.Fatalf("std/finish digest is %s, pinned %s: a changed library must be re-pinned on purpose", d, finishDigest)
	}
	b, _ := Source("std/finish")
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != d {
		t.Error("the digest is not the SHA-256 of the source bytes")
	}
}

func TestSourceLookup(t *testing.T) {
	want := []string{"architecture", "finish", "hardware", "organic"}
	got := Names()
	if len(got) != len(want) {
		t.Fatalf("names %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("names[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	for _, bad := range []string{"finish", "std/", "std/finish.gw", "std/a/b", "std/../finish", "lib/finish", ""} {
		if _, ok := Source(bad); ok {
			t.Errorf("Source(%q) found a file", bad)
		}
	}
	for _, lib := range want {
		b, ok := Source("std/" + lib)
		if !ok || !bytes.HasPrefix(b, []byte("greenware 1")) {
			t.Errorf("std/%s does not start with the edition header", lib)
		}
		if strings.Contains(string(b), "\r") {
			t.Errorf("std/%s has CR bytes: its digest would depend on checkout line endings", lib)
		}
	}
	for _, p := range []string{"std/cloth", "std/lettering", "std/kinds"} {
		if !IsPlanned(p) {
			t.Errorf("%s is reserved", p)
		}
		if _, ok := Source(p); ok {
			t.Errorf("%s is not shipped", p)
		}
	}
	if IsPlanned("std/finish") || IsPlanned("std/hardware") || IsPlanned("x/hardware") {
		t.Error("IsPlanned is too wide")
	}
}
