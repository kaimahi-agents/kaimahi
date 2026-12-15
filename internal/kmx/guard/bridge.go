package guard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/google/uuid"
	"github.com/kaimahi-agents/kaimahi/internal/kmx/config"
)

const (
	BridgeDescriptor = config.BridgeDescriptor
	BridgeKubeconfig = config.BridgeKubeconfig
	BridgeRuntime    = config.BridgeRuntime
	bridgeServer     = "https://127.0.0.1:6443"
)

var errInvalidBridge = errors.New("unverified Bridge k3s host")

type BridgeHost struct {
	context string
	machine string
	ca      [sha256.Size]byte
}

func (h *BridgeHost) NodeName() string { return "bridge-" + h.machine }

func (h *BridgeHost) MatchesNode(name, machine string) bool {
	return h.machine != "" && h.NodeName() == name && h.machine == machine
}

func (h *BridgeHost) MatchesConnection(server string, ca []byte) bool {
	return h.context != "" && server == bridgeServer && len(ca) > 0 && sha256.Sum256(ca) == h.ca
}

func (h *BridgeHost) posture(cfg *Kubeconfig, req Request) (Posture, error) {
	if h.context == "" || h.ca == [sha256.Size]byte{} || req.Context != h.context || req.Source != config.SourceFlag || req.CreatesContext ||
		len(cfg.Contexts) != 1 || len(cfg.Clusters) != 1 || cfg.CurrentContext != h.context ||
		cfg.Contexts[0].Context.Cluster != "default" || cfg.server(h.context) != bridgeServer {
		return Posture{}, errInvalidBridge
	}
	return Posture{Context: h.context, Host: "127.0.0.1", Label: "Bridge k3s host", Local: true}, nil
}

func bridgeFields(data []byte, count int) (map[string]string, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errInvalidBridge
	}
	fields := map[string]string{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != "" || len(fields) >= count {
			return nil, errInvalidBridge
		}
		var value string
		if dec.Decode(&value) != nil || value == "" {
			return nil, errInvalidBridge
		}
		fields[name] = value
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') || len(fields) != count {
		return nil, errInvalidBridge
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errInvalidBridge
	}
	return fields, nil
}

func bridgeIdentity(descriptor, identity []byte, selected string) (*BridgeHost, error) {
	f, err := bridgeFields(descriptor, 7)
	if err != nil || f["schemaVersion"] != "bridge-cluster/v1" || f["backend"] != "k3s-host" ||
		f["runtimeSocket"] != BridgeRuntime || f["kubeconfig"] != BridgeKubeconfig || f["context"] != selected {
		return nil, errInvalidBridge
	}
	id, err := uuid.Parse(f["installationId"])
	if err != nil || id == uuid.Nil || id.String() != f["installationId"] {
		return nil, errInvalidBridge
	}
	owned, err := bridgeFields(identity, 2)
	if err != nil || owned["schemaVersion"] != "bridge-state/v1" || owned["installationId"] != id.String() {
		return nil, errInvalidBridge
	}
	h := &BridgeHost{context: selected, machine: strings.ReplaceAll(id.String(), "-", "")}
	if f["nodeName"] != h.NodeName() || selected != "k3s-"+h.NodeName() {
		return nil, errInvalidBridge
	}
	return h, nil
}

func LoadBridgeHost(ctx context.Context, path, kubeconfig, selected, source string) (*BridgeHost, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if path != BridgeDescriptor || kubeconfig != BridgeKubeconfig || source != config.SourceFlag {
		return nil, errInvalidBridge
	}
	files, err := config.ReadBridgeFiles(ctx)
	if err != nil {
		return nil, err
	}
	host, err := bridgeIdentity(files.Descriptor, files.Identity, selected)
	if err != nil {
		return nil, err
	}
	host.ca = sha256.Sum256(files.CA)
	return host, ctx.Err()
}
