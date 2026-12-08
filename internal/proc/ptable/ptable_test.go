package ptable

import "testing"

func TestParentAgrees(t *testing.T) {
	if !ParentAgrees(4, 4) {
		t.Error("equal parents must agree")
	}
	if ParentAgrees(4, 8) {
		t.Error("different parents mean a reused PID")
	}
}
