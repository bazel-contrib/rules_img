package signer

import "testing"

func TestSBOMPredicateType(t *testing.T) {
	for _, tc := range []struct {
		name, mediaType, data string
		want                  string
		wantErr               bool
	}{
		{name: "cyclonedx", mediaType: "application/vnd.cyclonedx+json", data: `{"bomFormat":"CycloneDX","specVersion":"1.6"}`, want: CycloneDXPredicateType},
		{name: "cyclonedx with version parameter", mediaType: "application/vnd.cyclonedx+json; version=1.6", data: `{"bomFormat":"CycloneDX","specVersion":"1.6"}`, want: CycloneDXPredicateType},
		{name: "spdx", mediaType: "application/spdx+json", data: `{"spdxVersion":"SPDX-2.3","SPDXID":"SPDXRef-DOCUMENT"}`, want: "https://spdx.dev/Document/v2.3"},
		{name: "spdx 3", mediaType: "application/spdx+json", data: `{"@graph":[{"type":"SpdxDocument","spdxId":"https://example.com/doc","creationInfo":"_:doc"},{"type":"CreationInfo","@id":"_:doc","specVersion":"3.0.1"},{"type":"CreationInfo","@id":"_:pkg","specVersion":"3.0.0"}]}`, want: "https://spdx.dev/Document/v3.0.1"},
		{name: "spdx 3 object reference", mediaType: "application/spdx+json", data: `{"@graph":[{"type":"SpdxDocument","spdxId":"https://example.com/doc","creationInfo":{"@id":"_:doc"}},{"type":"CreationInfo","@id":"_:pkg","specVersion":"3.0.0"},{"type":"CreationInfo","@id":"_:doc","specVersion":"3.0.1"}]}`, want: "https://spdx.dev/Document/v3.0.1"},
		{name: "spdx 3 inline creation info", mediaType: "application/spdx+json", data: `{"@graph":[{"type":"SpdxDocument","spdxId":"https://example.com/doc","creationInfo":{"type":"CreationInfo","specVersion":"3.0.1"}}]}`, want: "https://spdx.dev/Document/v3.0.1"},
		{name: "spdx 3 top-level document", mediaType: "application/json", data: `{"type":"SpdxDocument","spdxId":"https://example.com/doc","creationInfo":{"type":"CreationInfo","specVersion":"3.0.1"}}`, want: "https://spdx.dev/Document/v3.0.1"},
		{name: "inline info on another element", mediaType: "application/json", data: `{"type":"software_Package","spdxId":"https://example.com/pkg","creationInfo":{"type":"CreationInfo","specVersion":"3.0.1"}}`},
		{name: "spdx 3 missing reference ID", mediaType: "application/json", data: `{"@graph":[{"type":"SpdxDocument","spdxId":"https://example.com/doc","creationInfo":{}},{"type":"CreationInfo","specVersion":"3.0.1"}]}`},
		{name: "unrelated JSON-LD", mediaType: "application/json", data: `{"@graph":[{"type":"CreationInfo","specVersion":"3.0.1"}]}`},
		{name: "sniffed from json", mediaType: "application/json", data: `{"spdxVersion":"SPDX-2.2","SPDXID":"SPDXRef-DOCUMENT"}`, want: "https://spdx.dev/Document/v2.2"},
		{name: "other json", mediaType: "application/json", data: `{"hello":"world"}`},
		{name: "not json", mediaType: "application/json", data: `hello`},
		{name: "signature", mediaType: "application/vnd.dev.sigstore.bundle.v0.3+json", data: `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`},
		{name: "cyclonedx media type, spdx content", mediaType: "application/vnd.cyclonedx+json", data: `{"spdxVersion":"SPDX-2.3","SPDXID":"SPDXRef-DOCUMENT"}`, wantErr: true},
		{name: "broken spdx", mediaType: "application/spdx+json", data: `{`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := SBOMPredicateType(tc.mediaType, []byte(tc.data))
			if (err != nil) != tc.wantErr {
				t.Fatalf("SBOMPredicateType() error = %v, want error: %v", err, tc.wantErr)
			}
			if ok != (tc.want != "") || got != tc.want {
				t.Errorf("SBOMPredicateType() = %q, %v, want %q", got, ok, tc.want)
			}
		})
	}
}
