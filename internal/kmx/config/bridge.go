package config

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kaimahi-agents/kaimahi/internal/kmx/fileaccess"
)

const (
	BridgeDescriptor = "/var/lib/bridge/cluster.json"
	BridgeKubeconfig = "/var/lib/bridge/kubeconfig"
	BridgeRuntime    = "/run/k3s/containerd/containerd.sock"
	bridgeCA         = "/var/lib/rancher/k3s/server/tls/server-ca.crt"
)

var errInvalidBridge = errors.New("unverified Bridge guest state")

type BridgeFiles struct{ Descriptor, Identity, CA []byte }

func bridgeDirectory(ctx context.Context, path string) (*fileaccess.Directory, error) {
	dir, err := fileaccess.OpenDirectory(ctx, "/")
	if err != nil {
		return nil, errInvalidBridge
	}
	for _, component := range strings.Split(strings.TrimPrefix(filepath.Dir(path), "/"), "/") {
		next, e := fileaccess.OpenDirectoryAt(ctx, dir, component)
		dir.Close()
		if e != nil {
			return nil, errInvalidBridge
		}
		if fileaccess.CheckSafeDirectory(ctx, next, true) != nil {
			next.Close()
			return nil, errInvalidBridge
		}
		dir = next
	}
	return dir, nil
}

func bridgeFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	dir, err := bridgeDirectory(ctx, path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	file, err := fileaccess.OpenRegularAt(ctx, dir, filepath.Base(path))
	if err != nil {
		return nil, errInvalidBridge
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !bridgeRootOwned(info) || info.Size() == 0 || info.Size() > limit {
		return nil, errInvalidBridge
	}
	if path != bridgeCA && (info.Mode() != 0600 || fileaccess.CheckPrivate(ctx, file, false) != nil) {
		return nil, errInvalidBridge
	}
	if path == bridgeCA && info.Mode()&0022 != 0 {
		return nil, errInvalidBridge
	}
	if count, err := fileaccess.LinkCount(ctx, file); err != nil || count != 1 {
		return nil, errInvalidBridge
	}
	if path == BridgeKubeconfig {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return nil, errInvalidBridge
	}
	return raw, nil
}

func ReadBridgeFiles(ctx context.Context) (*BridgeFiles, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return nil, errInvalidBridge
	}
	descriptor, err := bridgeFile(ctx, BridgeDescriptor, 4096)
	if err != nil {
		return nil, err
	}
	identity, err := bridgeFile(ctx, "/var/lib/bridge/identity.json", 4096)
	if err != nil {
		return nil, err
	}
	if _, err = bridgeFile(ctx, BridgeKubeconfig, 1<<20); err != nil {
		return nil, err
	}
	ca, err := bridgeFile(ctx, bridgeCA, 65536)
	if err != nil {
		return nil, err
	}
	dir, err := bridgeDirectory(ctx, BridgeRuntime)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := os.Lstat(BridgeRuntime)
	if err != nil || !bridgeRootOwned(info) || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0002 != 0 {
		return nil, errInvalidBridge
	}
	return &BridgeFiles{Descriptor: descriptor, Identity: identity, CA: ca}, ctx.Err()
}
