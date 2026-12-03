package cloudsvc

import (
	"encoding/json"
	"testing"

	"github.com/shichao402/Dec/internal/proto"
)

func TestBundleScopeOnlyAdminCanMigrate(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")
	const bundle = "docs"
	resp := h.postTLS(adminRequest(t, proto.MethodWriteAsset, &proto.AssetPayload{Bundle: bundle, Scope: "project",
		Items: []proto.AssetItem{{Path: "style.md", Content: []byte("# style\n")}}}), cert)
	if !resp.OK {
		t.Fatalf("create: %+v", resp)
	}
	in := &proto.BundleScopeRequest{Bundle: bundle, Scope: "user"}
	for _, revision := range []string{"", "example"} {
		in.BaseRevision = revision
		resp := h.postTLS(mcpRequest(t, proto.MethodBundleScope, in), cert)
		if resp.OK || resp.Code != proto.ErrForbidden {
			t.Fatalf("MCP could access a cross-device migration: %+v", resp)
		}
	}
	in.BaseRevision = ""
	resp = h.postTLS(adminRequest(t, proto.MethodBundleScope, in), cert)
	var p proto.BundleScopePreview
	if !resp.OK || json.Unmarshal(resp.Payload, &p) != nil || p.Current != "project" || len(p.Targets) != 1 {
		t.Fatalf("preview: %+v / %+v", resp, p)
	}
	in.BaseRevision, in.Targets = p.BaseRevision, []string{p.Targets[0].ID}
	if resp := h.postTLS(adminRequest(t, proto.MethodBundleScope, in), cert); !resp.OK {
		t.Fatalf("apply: %+v", resp)
	}
	resp = h.postTLS(mcpRequest(t, proto.MethodReadAsset, &proto.ReadAssetRequest{Bundle: bundle}), cert)
	var a proto.ReadAssetResponse
	if !resp.OK || json.Unmarshal(resp.Payload, &a) != nil || a.Scope != "user" {
		t.Fatalf("read: %+v / %+v", resp, a)
	}
}
