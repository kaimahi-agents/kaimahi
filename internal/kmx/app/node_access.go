package app

import (
	"fmt"
	"slices"
	"strings"
)

type nodeAccess interface {
	nodes(*offlineNodeBundle) ([]string, error)
	inspectImage(node, ref string) ([]byte, error)
	processes(node string) ([]byte, bool, error)
	checkMount(identity string) error
}

type kindNodes struct{ a *App }

func nodeAccessFor(a *App) nodeAccess {
	return kindNodes{a}
}

func (k kindNodes) nodes(b *offlineNodeBundle) ([]string, error) {
	if b == nil {
		raw, err := k.a.offlineCapture("kind", "get", "nodes", "--name", k.a.Cfg.KindCluster)
		if err != nil {
			return nil, err
		}
		return offlineNodeNames(raw)
	}
	raw, err := k.a.offlineCapture("kind", "get", "clusters")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(strings.Fields(string(raw)), k.a.Cfg.KindCluster) {
		return nil, fmt.Errorf("offline install requires the existing selected kind cluster; no cluster created")
	}
	return k.a.verifyOfflineClusterNodes(b)
}

func (k kindNodes) inspectImage(node, ref string) ([]byte, error) {
	return k.a.offlineCapture(k.a.Cfg.ContainerEngine, "exec", node, "crictl", "--runtime-endpoint", "unix:///run/containerd/containerd.sock", "--image-endpoint", "unix:///run/containerd/containerd.sock", "inspecti", "-o", "json", ref)
}

func (k kindNodes) processes(node string) ([]byte, bool, error) {
	raw, err := k.a.offlineCapture("docker", "container", "inspect", node)
	if err != nil {
		return nil, false, err
	}
	var rows []struct{ State struct{ Running *bool } }
	if offlineJSON(raw, &rows, false) != nil || len(rows) != 1 || rows[0].State.Running == nil {
		return nil, false, fmt.Errorf("model node state unavailable")
	}
	if !*rows[0].State.Running {
		return nil, false, nil
	}
	raw, err = k.a.offlineCapture("docker", "exec", node, "crictl", "ps", "-a", "-o", "json")
	return raw, true, err
}
