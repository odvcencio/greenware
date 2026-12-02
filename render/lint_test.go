package render

import (
	"testing"

	"m31labs.dev/greenware/internal/nofusion"
)

func TestNoUnwrappedFloatMultiplies(t *testing.T) {
	nofusion.Check(t)
}
