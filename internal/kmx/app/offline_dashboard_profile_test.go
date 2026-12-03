package app

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/config"
)

const dashboardProfileID = "orka-3cb1f0df-native-dashboard/v1"
const dashboardProfileSHA = "7f561e464fa59073f708da706e48de5fb3adb74f465ddf0499482d10281effd8"

// The dashboard profile is the Task-cancel profile with only the dashboard
// switched on: every other pin, value and capability is byte-for-byte shared.
func TestOfflineDashboardProfileDiffersOnlyInTheDashboard(t *testing.T) {
	raw, p := offlineSourceProfileFixture(t, "3cb1f0df-dashboard")
	if offlineHash(raw) != dashboardProfileSHA || p.Profile != dashboardProfileID || p.Orka.Identity != cancelSourceSHA || offlineHash(offlineDashboardProfileJSON) != dashboardProfileSHA {
		t.Fatal("wrong dashboard profile pin")
	}
	cancel, _ := offlineSourceProfileFixture(t, "3cb1f0df")
	var got, want map[string]any
	if json.Unmarshal(raw, &got) != nil || json.Unmarshal(cancel, &want) != nil {
		t.Fatal("profile JSON")
	}
	got["profile"] = cancelProfileID
	for _, arch := range []string{"amd64", "arm64"} {
		controller := got["install"].(map[string]any)["values"].(map[string]any)[arch].(map[string]any)["controller"].(map[string]any)
		if controller["dashboard"].(map[string]any)["enabled"] != true {
			t.Fatal("dashboard not enabled", arch)
		}
		controller["dashboard"] = map[string]any{"enabled": false}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("dashboard profile changes more than the dashboard")
	}
}

func offlineDashboardBundle(t *testing.T, key string, dashboard bool) string {
	t.Helper()
	dir, m := offlineRestrictedInstallFixture(t, key)
	m["components"].(map[string]any)["dashboard"] = dashboard
	offlineWriteManifest(t, dir, m)
	return dir
}

// The manifest states the compiled profile's choice; it cannot enable the
// dashboard under another profile or omit it under this one.
func TestOfflineDashboardComponentFollowsTheProfile(t *testing.T) {
	for _, c := range []struct {
		key       string
		dashboard bool
		ok        bool
	}{{"3cb1f0df-dashboard", true, true}, {"3cb1f0df-dashboard", false, false}, {"3cb1f0df", true, false}, {"3cb1f0df", false, true}, {"7916cd1c", true, false}} {
		b, err := loadOfflineInstallBundle(offlineDashboardBundle(t, c.key, c.dashboard), offlineTestIdentity())
		if (err == nil) != c.ok {
			t.Fatal(c.key, c.dashboard, err)
		}
		if err == nil && b.install.dashboard != c.dashboard {
			t.Fatal("bundle dashboard differs from the profile", c.key)
		}
	}
}

// The audit requires exactly the chart's own flag when, and only when, the
// profile serves the dashboard.
func TestOfflineDashboardRenderAudit(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("guest supplied Helm unavailable")
	}
	for _, key := range []string{"3cb1f0df-dashboard", "3cb1f0df"} {
		t.Run(key, func(t *testing.T) {
			b, err := loadOfflineInstallBundle(offlineDashboardBundle(t, key, key != "3cb1f0df"), offlineTestIdentity())
			if err != nil {
				t.Fatal(err)
			}
			a := New(&config.Config{KubeContext: "kind-test"}).offlineHelmTarget()
			chart, cleanup, err := offlineChartFile(b.install.chart)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			raw, err := a.offlineInput(b.install.values, "helm", "template", orkaRelease, chart, "-n", OrkaNamespace, "--kube-context", a.Cfg.KubeContext, "-f", "-")
			if err != nil {
				t.Fatal(err)
			}
			render := string(raw)
			if served := strings.Count(render, "- --dashboard-enabled=true"); served != map[bool]int{true: 1, false: 0}[b.install.dashboard] {
				t.Fatal("chart dashboard flag count", served)
			}
			if _, err = offlineRenderAudit(raw, b.install.images, b.install.dashboard); err != nil {
				t.Fatal(err)
			}
			if _, err = offlineRenderAudit(raw, b.install.images, !b.install.dashboard); err == nil {
				t.Fatal("audit accepted a render that disagrees with the profile")
			}
			if !b.install.dashboard {
				return
			}
			for _, mutate := range []string{"- --dashboard-enabled=false", "- --dashboard-enabled", "- -dashboard-enabled=true", "- --dashboard-enabled=true\n            - --dashboard-enabled=true"} {
				changed := strings.Replace(render, "- --dashboard-enabled=true", mutate, 1)
				if _, err = offlineRenderAudit([]byte(changed), b.install.images, true); err == nil {
					t.Fatal("audit accepted", mutate)
				}
			}
		})
	}
}
