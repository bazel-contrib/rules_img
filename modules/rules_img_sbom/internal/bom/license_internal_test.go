package bom

import "testing"

// An id is never allocated twice, whichever base it was allocated for.
func TestAllocateLicenseID(t *testing.T) {
	used := map[string]bool{}
	for _, tc := range []struct{ base, want string }{
		{"LicenseRef-local", "LicenseRef-local"},
		{"LicenseRef-local", "LicenseRef-local-1"},
		{"LicenseRef-local-1", "LicenseRef-local-1-1"},
	} {
		if got := allocateLicenseID(tc.base, used); got != tc.want {
			t.Errorf("allocateLicenseID(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}
}
