package bom

import (
	"fmt"
	"regexp"
	"strings"

	supplychain "github.com/bazel-contrib/supply-chain/lib/supplychain-go"
	spdx "github.com/spdx/tools-golang/spdx/v3/v3_0"
)

// A license expression can refer to licenses defined by this SBOM, by a
// package's Bazel metadata or by an inherited document.
type spdxLicenses struct {
	sbom   *spdx.SBOM
	used   licenseIDSet
	uris   map[string]string
	custom map[ExtractedLicense]string
}

func newSPDXLicenses(doc Document, sbom *spdx.SBOM) *spdxLicenses {
	c := &spdxLicenses{sbom: sbom, used: licenseIDSet{}, uris: map[string]string{}, custom: map[ExtractedLicense]string{}}
	for _, ref := range doc.ExternalDocuments {
		if ref.ID != "" && !strings.HasPrefix(ref.ID, "DocumentRef-") {
			c.used[ref.ID] = 1
			c.uris[ref.ID] = ref.URI
		}
	}
	for _, l := range doc.ExtractedLicenses {
		c.define(l)
	}
	return c
}

func (c *spdxLicenses) define(l ExtractedLicense) string {
	if id := c.custom[l]; id != "" {
		return id
	}
	id := c.used.allocate(l.ID)
	c.custom[l] = id
	c.uris[id] = "SPDXRef:" + id
	var element spdx.AnyElement = &spdx.CustomLicense{ID: id, Name: l.Name, Text: l.Text}
	if strings.HasPrefix(id, "AdditionRef-") {
		element = &spdx.CustomLicenseAddition{ID: id, Name: l.Name, AdditionText: l.Text}
	}
	c.sbom.Elements = append(c.sbom.Elements, element)
	return id
}

var nonIDChars = regexp.MustCompile(`[^A-Za-z0-9.\-]+`)

func (c *spdxLicenses) element(l License) (spdx.AnyElement, error) {
	expression := l.Expression
	if l.Attribute != nil {
		root := l.Attribute.Root()
		expression = root.String()
		texts, err := l.Attribute.Texts()
		if err != nil {
			return nil, err
		}
		// Follow the same leaves as String. A custom "or later" leaf
		// has a different reference from the same kind used on its own.
		refs := map[string]string{}
		define := func(kind *supplychain.LicenseKind, id string) {
			name := kind.Name
			if name == "" {
				name = kind.Identifier
			}
			refs[id] = c.define(ExtractedLicense{ID: id, Name: name, Text: texts[kind.Identifier]})
		}
		var walk func(supplychain.LicenseExpression)
		walk = func(node supplychain.LicenseExpression) {
			if node.Kind != nil && node.Kind.IsCustom() {
				define(node.Kind, node.LeafID())
			}
			for _, operand := range node.Operands {
				walk(operand)
			}
			if node.Exception != nil && node.Exception.IsCustom() {
				define(node.Exception, node.Exception.RefID(true))
			}
		}
		walk(root)
		expression = replaceLicenseRefs(expression, refs)
	} else if l.Name != "" {
		name := strings.Trim(nonIDChars.ReplaceAllString(l.Name, "-"), "-")
		if name == "" {
			name = "named"
		}
		expression = c.define(ExtractedLicense{ID: "LicenseRef-" + name, Name: l.Name, Text: l.Text})
	}
	if expression == "" {
		return nil, nil
	}
	e := &spdx.LicenseExpression{ID: fmt.Sprintf("license-%d", len(c.sbom.Elements)), LicenseExpression: expression}
	seen := map[string]bool{}
	for _, id := range licenseRefPattern.FindAllString(expression, -1) {
		if uri := c.uris[id]; uri != "" && !seen[id] {
			seen[id] = true
			e.CustomIdToUris = append(e.CustomIdToUris, &spdx.DictionaryEntry{
				Key:   id,
				Value: uri,
			})
		}
	}
	return e, nil
}

func replaceLicenseRefs(expression string, refs map[string]string) string {
	if len(refs) == 0 {
		return expression
	}
	return licenseRefPattern.ReplaceAllStringFunc(expression, func(id string) string {
		if ref := refs[id]; ref != "" {
			return ref
		}
		return id
	})
}

// A positive value marks an allocated ID and records the next suffix to
// try. Many different license URIs can end in the same name.
type licenseIDSet map[string]int

func (used licenseIDSet) allocate(base string) string {
	if used[base] == 0 {
		used[base] = 1
		return base
	}
	for {
		id := fmt.Sprintf("%s-%d", base, used[base])
		used[base]++
		if used[id] == 0 {
			used[id] = 1
			return id
		}
	}
}
