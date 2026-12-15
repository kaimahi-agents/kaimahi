package guard

import (
	"crypto/sha256"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/kaimahi-agents/kaimahi/internal/kmx/config"
)

var bridgeID = uuid.UUID{0: 0xaa, 6: 0x40, 8: 0x80, 15: 1}.String()

var bridgeMachine = strings.ReplaceAll(bridgeID, "-", "")
var bridgeName = "bridge-" + bridgeMachine
var bridgeContext = "k3s-" + bridgeName

var bridgeFixture = `{"schemaVersion":"bridge-cluster/v1","installationId":"` + bridgeID + `","backend":"k3s-host","context":"` + bridgeContext + `","nodeName":"` + bridgeName + `","kubeconfig":"/var/lib/bridge/kubeconfig","runtimeSocket":"/run/k3s/containerd/containerd.sock"}`

var bridgeState = `{"schemaVersion":"bridge-state/v1","installationId":"` + bridgeID + `"}`

func TestBridgeDescriptor(t *testing.T) {
	host, err := bridgeIdentity([]byte(bridgeFixture), []byte(bridgeState), bridgeContext)
	if err != nil || host.NodeName() != bridgeName || !host.MatchesNode(bridgeName, bridgeMachine) {
		t.Fatal("refused the installed node")
	}
	if host.MatchesNode(bridgeName, "other") || host.MatchesNode("other", bridgeMachine) {
		t.Fatal("substituted node")
	}
	for name, pair := range map[string][2]string{
		"backend":   {"k3s-host", "kind"},
		"schema":    {"bridge-cluster/v1", "bridge-cluster/v2"},
		"case":      {"installationId", "installationID"},
		"id":        {bridgeID, strings.ToUpper(bridgeID)},
		"node":      {"nodeName", "other"},
		"runtime":   {BridgeRuntime, "/run/containerd/containerd.sock"},
		"config":    {BridgeKubeconfig, "/tmp/config"},
		"unknown":   {"}", `,"up":true}`},
		"duplicate": {"}", `,"backend":"k3s-host"}`},
		"trailing":  {"}", "} {}"},
	} {
		changed := strings.Replace(bridgeFixture, pair[0], pair[1], 1)
		if _, err := bridgeIdentity([]byte(changed), []byte(bridgeState), bridgeContext); err == nil {
			t.Errorf("accepted changed %s", name)
		}
	}
	for _, state := range []string{strings.Replace(bridgeState, bridgeID, "b"+bridgeID[1:], 1), strings.Replace(bridgeState, "v1", "v2", 1), "{}"} {
		if _, err := bridgeIdentity([]byte(bridgeFixture), []byte(state), bridgeContext); err == nil {
			t.Fatal("accepted different state")
		}
	}
	if _, err := bridgeIdentity([]byte(bridgeFixture), []byte(bridgeState), "kind-other"); err == nil {
		t.Fatal("accepted different context")
	}
}

func TestBridgeHostGuard(t *testing.T) {
	host, err := bridgeIdentity([]byte(bridgeFixture), []byte(bridgeState), bridgeContext)
	if err != nil {
		t.Fatal(err)
	}
	expected := []byte("fixture-ca")
	host.ca = sha256.Sum256(expected)
	if !host.MatchesConnection(bridgeServer, expected) || host.MatchesConnection(bridgeServer, []byte("other")) {
		t.Fatal("wrong CA binding")
	}
	for _, u := range []string{"https://localhost:6443", "https://127.0.0.1:6444", "http://127.0.0.1:6443", bridgeServer + "/", "https://remote.invalid:6443"} {
		if host.MatchesConnection(u, expected) {
			t.Fatal("endpoint substitution")
		}
	}
	cfg, err := ParseKubeconfig([]byte(`{"current-context":"` + bridgeContext + `","contexts":[{"name":"` + bridgeContext + `","context":{"cluster":"default"}}],"clusters":[{"name":"default","cluster":{"server":"` + bridgeServer + `"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Action: "local test", Context: bridgeContext, Source: config.SourceFlag, MustBeKnown: true}
	if Check(cfg, req, io.Discard, nil) == nil {
		t.Fatal("prefix granted access")
	}
	req.Bridge = host
	if err = Check(cfg, req, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	req.Confirm = req.Context
	deny := func(r Request, c *Kubeconfig) {
		t.Helper()
		if Check(c, r, io.Discard, nil) == nil {
			t.Fatal("granted an unowned target")
		}
	}
	deny(req, &Kubeconfig{})
	changed := req
	changed.Source = config.SourceDefault
	deny(changed, cfg)
	changed = req
	changed.CreatesContext = true
	deny(changed, cfg)
	changed = req
	changed.Context = "kind-test"
	deny(changed, cfg)
	cfg.Clusters[0].Cluster.Server = "https://remote.invalid:6443"
	deny(req, cfg)
	cfg.Clusters[0].Cluster.Server = bridgeServer
	cfg.Contexts = append(cfg.Contexts, cfg.Contexts[0])
	deny(req, cfg)
}

func TestBridgeHostMissingOrMisplaced(t *testing.T) {
	for _, path := range []string{"", "/tmp/cluster.json", BridgeDescriptor + "/../cluster.json"} {
		if _, err := LoadBridgeHost(t.Context(), path, BridgeKubeconfig, bridgeContext, config.SourceFlag); err == nil {
			t.Fatal("alternate path accepted")
		}
	}
}
