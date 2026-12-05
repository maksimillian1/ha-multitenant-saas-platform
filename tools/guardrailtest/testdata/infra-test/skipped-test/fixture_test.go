package infratest

import "testing"

func TestFixtureSkipped(t *testing.T) {
	t.Skip("fixture")
}
