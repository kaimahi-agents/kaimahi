package app

import (
	"os"
	"testing"
)

func TestOfflinePreboundCatalogBothArchitectures(t *testing.T) {
	raw, err := os.ReadFile("testdata/bridge-prebound.json")
	if err != nil {
		t.Fatal(err)
	}
	var p offlineProfile
	if err := offlineJSON(raw, &p, false); err != nil {
		t.Fatal(err)
	}
	if p.Profile == "" || compiledOfflineProfile(p.Profile) != nil {
		t.Fatal("paired test profile must remain outside the release allowlist")
	}
	if p.Install == nil || len(p.Install.Images) != 5 || len(p.Install.Values) != 2 {
		t.Fatal("incomplete two-platform install profile")
	}
	check := func(role, index string, children map[string]offlineNodePin) {
		t.Helper()
		if !offlineDigest(index) || len(children) != 2 {
			t.Fatalf("%s must have one index and two children", role)
		}
		x, y := children["amd64"], children["arm64"]
		if x.ConfigDigest == y.ConfigDigest || x.ManifestDigest == y.ManifestDigest {
			t.Fatalf("%s repeats a platform identity", role)
		}
		for _, pin := range []offlineNodePin{x, y} {
			if !offlineDigest(pin.ConfigDigest) || !offlineDigest(pin.ManifestDigest) || pin.ManifestDigest == index {
				t.Fatalf("%s has a missing or invalid platform identity", role)
			}
		}
	}
	check("node", p.Node.IndexDigest, p.Node.Platforms)
	for name, image := range p.Install.Images {
		check(name, image.IndexDigest, image.Platforms)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		v, ok := p.Install.Values[arch]
		if !ok || v.SingleNode == nil || !v.SingleNode.Enabled || v.Workers.AI.RBACProfile != "restricted" || v.Controller.AgentHosts.Enabled || v.Controller.ExecutionWorkspace.DispatchEnabled {
			t.Fatalf("%s must retain the restricted single-node settings", arch)
		}
		if err := validateOfflineVolumes(v); err != nil {
			t.Fatalf("%s invalid volumes: %v", arch, err)
		}
		for role, ref := range map[string]offlineValueImage{
			"controller": v.Controller.Image, "publisher": v.Publisher.Image,
			"ai-worker": v.Workers.AI.Image, "general-worker": v.Workers.General.Image,
			"session-loader": v.Workers.SessionLoader.Image,
		} {
			image, ok := p.Install.Images[role]
			if !ok || ref.Tag != "" || ref.Repository != image.Repository || ref.Digest != image.Platforms[arch].ManifestDigest {
				t.Fatalf("%s/%s Helm values must select the platform manifest", arch, role)
			}
		}
	}
}
