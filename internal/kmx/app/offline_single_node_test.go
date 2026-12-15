package app

import (
	"encoding/json"
	"testing"
)

func TestOfflineSingleNodeValues(t *testing.T) {
	for _, f := range offlineSourceProfiles {
		_, profile := offlineSourceProfileFixture(t, f.key)
		for arch, values := range profile.Install.Values {
			if values.SingleNode != nil {
				t.Fatalf("%s/%s unexpectedly selected single node", f.key, arch)
			}
			legacy, err := json.Marshal(values)
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err = json.Unmarshal(legacy, &raw); err != nil || raw["singleNode"] != nil {
				t.Fatal("legacy release values changed")
			}
			raw["singleNode"] = json.RawMessage(`{"enabled":true}`)
			candidate, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			var got offlineValues
			if err = offlineJSON(candidate, &got, false); err != nil {
				t.Fatal(err)
			}
			if got.SingleNode == nil || !got.SingleNode.Enabled {
				t.Fatal("profile selection was lost")
			}
			rendered, err := json.Marshal(got)
			if err != nil || !offlineSameValues(rendered, candidate) {
				t.Fatal("single node values changed")
			}
			if offlineSameValues(legacy, rendered) {
				t.Fatal("mismatched installed settings accepted")
			}
		}
	}
	for _, s := range []string{`{"singleNode":{"enabled":"true"}}`, `{"singleNode":{"enabled":true,"Enabled":false}}`, `{"singleNode":{},"singleNode":{}}`} {
		var values offlineValues
		if offlineJSON([]byte(s), &values, false) == nil {
			t.Fatal("ambiguous single-node setting accepted")
		}
	}
}

func TestOfflineSingleNodeVolumes(t *testing.T) {
	_, p := offlineSourceProfileFixture(t, "3cb1f0df")
	v := p.Install.Values["arm64"]
	if err := validateOfflineVolumes(v); err != nil {
		t.Fatal(err)
	}
	v.SingleNode = &offlineEnabled{Enabled: true}
	v.Store.Persistence.VolumeName = "orka-store-local"
	v.Publisher.Persistence = &offlineVolume{VolumeName: "orka-publisher-local"}
	if err := validateOfflineVolumes(v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	var got offlineValues
	if err != nil || offlineJSON(b, &got, false) != nil || got.Publisher.Persistence == nil || got.Publisher.Persistence.VolumeName != "orka-publisher-local" || got.Store.Persistence.VolumeName != "orka-store-local" {
		t.Fatal("lost explicit binding")
	}
	for _, edit := range []func(*offlineValues){
		func(x *offlineValues) { x.SingleNode = nil },
		func(x *offlineValues) { x.Store.Persistence.Enabled = false },
		func(x *offlineValues) { x.Publisher.Enabled = false },
		func(x *offlineValues) { x.Publisher.Persistence = nil },
		func(x *offlineValues) { x.Store.Persistence.VolumeName = x.Publisher.Persistence.VolumeName },
		func(x *offlineValues) { x.Store.Persistence.VolumeName = "" },
		func(x *offlineValues) { x.Store.Persistence.VolumeName = "bad/name" },
		func(x *offlineValues) { x.Publisher.Persistence = &offlineVolume{} },
	} {
		x := v
		edit(&x)
		if validateOfflineVolumes(x) == nil {
			t.Fatal("unsafe binding accepted")
		}
	}
}
