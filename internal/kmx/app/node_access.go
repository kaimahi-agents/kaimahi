package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/guard"
)

const bridgeSelector = "KMX_CLUSTER_DESCRIPTOR"

var errInvalidGuest = errors.New("Bridge requires an existing verified local k3s host")

type nodeAccess interface {
	nodes(*offlineNodeBundle) ([]string, error)
	inspectImage(node, ref string) ([]byte, error)
	processes(node string) ([]byte, bool, error)
	checkMount(identity string) error
}

type kindNodes struct{ a *App }
type k3sNode struct {
	a    *App
	name string
}

func nodeAccessFor(a *App) nodeAccess {
	if a.bridgeHost != nil {
		return k3sNode{a, a.bridgeHost.NodeName()}
	}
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

func (k k3sNode) nodes(_ *offlineNodeBundle) ([]string, error) {
	return []string{k.name}, nil
}

func (k k3sNode) cri(node string, args ...string) ([]byte, error) {
	if node != k.name {
		return nil, errInvalidGuest
	}
	endpoint := "unix://" + guard.BridgeRuntime
	cmd := append([]string{"crictl", "--runtime-endpoint", endpoint, "--image-endpoint", endpoint}, args...)
	return k.a.offlineCapture("k3s", cmd...)
}

func (k k3sNode) inspectImage(node, ref string) ([]byte, error) {
	return k.cri(node, "inspecti", "-o", "json", ref)
}

func (k k3sNode) processes(node string) ([]byte, bool, error) {
	raw, err := k.cri(node, "ps", "-a", "-o", "json")
	return raw, true, err
}

func bridgeSelected() bool {
	_, present := os.LookupEnv(bridgeSelector)
	return present
}

func bridgeTarget(a *App) (*App, error) {
	host, err := guard.LoadBridgeHost(a.operationContext(), os.Getenv(bridgeSelector), os.Getenv("KUBECONFIG"), a.Cfg.KubeContext, a.Cfg.ContextSource)
	if err != nil {
		return nil, err
	}
	local, cfg, runner := *a, *a.Cfg, *a.Run
	clear := strings.Fields("KIND_CLUSTER KIND_EXPERIMENTAL_PROVIDER DOCKER_HOST DOCKER_CONTEXT CONTAINER_ENGINE KUBECONFIG KUBERC KUBECTL_KUBERC KMX_CLUSTER_DESCRIPTOR K3S_CONFIG_FILE K3S_URL K3S_DATA_DIR CRI_CONFIG_FILE CONTAINER_RUNTIME_ENDPOINT IMAGE_SERVICE_ENDPOINT")
	runner.Env = nil
	for _, entry := range a.Run.Env {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(clear, key) {
			runner.Env = append(runner.Env, entry)
		}
	}
	runner.Unset = append(append([]string(nil), a.Run.Unset...), clear...)
	runner.Env = append(runner.Env, "KUBECONFIG="+guard.BridgeKubeconfig, "KUBERC=off", "KUBECTL_KUBERC=false")
	local.Cfg, local.Run, local.bridgeHost = &cfg, &runner, host
	return &local, nil
}

type bridgeConnectionIdentity interface {
	MatchesConnection(server string, ca []byte) bool
}

func verifyBridgeConnection(host bridgeConnectionIdentity, selected string, cfg *guard.Kubeconfig, c offlineClusterConnection) error {
	if cfg.CurrentContext != selected || len(cfg.Contexts) != 1 || len(cfg.Clusters) != 1 ||
		cfg.Contexts[0].Name != selected || cfg.Contexts[0].Context.Cluster != "default" || cfg.Clusters[0].Name != "default" || cfg.Clusters[0].Cluster.Server != c.Server ||
		c.Insecure || c.ProxyURL != "" || c.TLSServerName != "" || c.CAFile != "" {
		return errInvalidGuest
	}
	ca, err := base64.StdEncoding.DecodeString(c.CAData)
	if err != nil || !host.MatchesConnection(c.Server, ca) {
		return errInvalidGuest
	}
	return nil
}

type bridgeNodeOperation uint8

const (
	bridgeSchedule bridgeNodeOperation = iota
	bridgeDisconnect
)

func verifyBridgeNode(a *App, operation bridgeNodeOperation) (installNodeList, error) {
	var list installNodeList
	raw, err := a.offlineCapture("kubectl", a.kubectl("get", "--raw=/api/v1/nodes?limit=2")...)
	if err != nil {
		return list, err
	}
	if offlineJSON(raw, &list, false) != nil {
		return list, errInvalidGuest
	}
	return list, validateBridgeNode(a.bridgeHost, list, operation)
}

type installNodeList struct {
	APIVersion, Kind string
	Metadata         struct{ Continue string }
	Items            []struct {
		Metadata struct {
			Name, UID         string
			DeletionTimestamp *string
		}
		Spec   struct{ Unschedulable bool }
		Status struct {
			NodeInfo   struct{ MachineID, OperatingSystem, Architecture string }
			Conditions []struct{ Type, Status string }
		}
	}
}

type bridgeNodeIdentity interface {
	MatchesNode(name, machine string) bool
}

func validateBridgeNode(host bridgeNodeIdentity, list installNodeList, operation bridgeNodeOperation) error {
	if list.APIVersion != "v1" || list.Kind != "NodeList" || list.Metadata.Continue != "" || len(list.Items) != 1 {
		return errInvalidGuest
	}
	n := list.Items[0]
	info := n.Status.NodeInfo
	if !host.MatchesNode(n.Metadata.Name, info.MachineID) || n.Metadata.UID == "" || n.Metadata.DeletionTimestamp != nil || info.OperatingSystem != "linux" || info.Architecture != runtime.GOARCH {
		return errInvalidGuest
	}
	if n.Spec.Unschedulable && operation != bridgeDisconnect {
		return errInvalidGuest
	}
	ready := 0
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			if c.Status != "True" {
				return errInvalidGuest
			}
			ready++
		}
	}
	if ready != 1 {
		return errInvalidGuest
	}
	return nil
}

const (
	BridgeNodeStep          = "bridge-node"
	BridgeVerificationPhase = "Verify Bridge cluster readiness"
)

func bridgeUp(a *App, opt UpOptions) error {
	prepare := opt.Step == BridgeNodeStep
	if (!prepare && opt.Step != "cluster") || strings.TrimSpace(opt.OfflineBundle) == "" || opt.CredentialMount != "" && opt.CredentialMount != "copilot-v1" {
		return errInvalidGuest
	}
	local, err := bridgeTarget(a)
	if err != nil {
		return err
	}
	resolve := runningOfflineIdentity
	if a.offlineIdentity != nil {
		resolve = a.offlineIdentity
	}
	identity, err := resolve()
	if err != nil {
		return err
	}
	if prepare {
		bundle, err := loadOfflineInstallBundle(opt.OfflineBundle, identity)
		if err != nil {
			return err
		}
		if bundle.install == nil || !bundle.install.singleNode {
			return errInvalidGuest
		}
	} else if _, err = loadOfflineNodeBundle(opt.OfflineBundle, identity); err != nil {
		return err
	}
	if _, err = local.verifyOfflineKubeconfig(true); err != nil {
		return err
	}
	if opt.CredentialMount != "" {
		if err = local.checkModelNodeMounts(); err != nil {
			return err
		}
	}
	if _, err = verifyBridgeNode(local, bridgeSchedule); err != nil {
		return err
	}
	return verifyBridgeServices(local, prepare)
}

func verifyBridgeServices(local *App, prepare bool) error {
	return local.runPhase(phase{current: 1, total: 1, name: BridgeVerificationPhase}, func() error {
		ready, err := local.offlineCapture("kubectl", local.kubectl("get", "--raw=/readyz")...)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(ready)) != "ok" {
			return errInvalidGuest
		}
		if prepare {
			return local.operationContext().Err()
		}
		_, err = local.offlineCapture("kubectl", local.kubectl("-n", "kube-system", "rollout", "status", "deployment/coredns", "--timeout=120s")...)
		return err
	})
}
