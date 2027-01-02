package bom

import (
	"strings"
	"testing"

	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
	"github.com/stretchr/testify/require"
)

// An id is never allocated twice, whichever base it was allocated for.
func TestAllocateLicenseID(t *testing.T) {
	used := licenseIDSet{}
	for _, tc := range []struct{ base, want string }{
		{"LicenseRef-local", "LicenseRef-local"},
		{"LicenseRef-local", "LicenseRef-local-1"},
		{"LicenseRef-local-1", "LicenseRef-local-1-1"},
		{"LicenseRef-local-2", "LicenseRef-local-2"},
		{"LicenseRef-local", "LicenseRef-local-3"},
		{"LicenseRef-local", "LicenseRef-local-4"},
	} {
		if got := used.allocate(tc.base); got != tc.want {
			t.Errorf("allocate(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}
}

func TestExpandedSPDXLicense(t *testing.T) {
	mit := &spdx.ListedLicense{ID: "https://spdx.org/licenses/MIT"}
	gpl := &spdx.ListedLicense{ID: "https://spdx.org/licenses/GPL-2.0"}
	terms := &spdx.CustomLicense{ID: "https://example.com/doc#terms"}
	exception := &spdx.CustomLicenseAddition{ID: "SPDXRef:AdditionRef-custom"}
	ids := map[string]string{terms.ID: "LicenseRef-local", exception.ID: "AdditionRef-custom"}
	choice := &spdx.DisjunctiveLicenseSet{ID: "choice", Members: spdx.LicenseInfoList{mit, terms}}
	with := &spdx.WithAdditionOperator{ID: "with", SubjectExtendableLicense: &spdx.OrLaterOperator{ID: "later", SubjectLicense: gpl}, SubjectAddition: exception}
	root := &spdx.ConjunctiveLicenseSet{ID: "root", Members: spdx.LicenseInfoList{choice, with}}
	got, err := spdxExpression(root, ids)
	require.NoError(t, err)
	require.Equal(t, "(MIT OR LicenseRef-local) AND GPL-2.0+ WITH AdditionRef-custom", got)
	choice.Members = append(choice.Members, root)
	got, err = spdxExpression(root, ids)
	require.NoError(t, err)
	require.Empty(t, got, "cyclic license expression")
}

func TestNestedSPDXLicenseExpression(t *testing.T) {
	expression := &spdx.LicenseExpression{ID: "choice", LicenseExpression: "MIT OR Apache-2.0"}
	bsd := &spdx.ListedLicense{ID: "https://spdx.org/licenses/BSD-3-Clause"}
	root := &spdx.ConjunctiveLicenseSet{ID: "both", Members: spdx.LicenseInfoList{expression, bsd}}
	got, err := spdxExpression(root, nil)
	require.NoError(t, err)
	require.Equal(t, "(MIT OR Apache-2.0) AND BSD-3-Clause", got)
	got, err = spdxExpression(expression, nil)
	require.NoError(t, err)
	require.Equal(t, expression.LicenseExpression, got)
}

func TestSPDXExpressionLimit(t *testing.T) {
	expr := &spdx.LicenseExpression{ID: "terms", LicenseExpression: strings.Repeat("x", maxSPDXExpressionBytes+1)}
	_, err := spdxExpression(expr, nil)
	require.ErrorContains(t, err, "SPDX license expression too large")
}
